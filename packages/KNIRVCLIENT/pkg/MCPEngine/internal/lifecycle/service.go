package lifecycle

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"mcp_engine/internal/installation"
	"mcp_engine/internal/paths"
	"mcp_engine/internal/registry"
	"mcp_engine/internal/state"

	"github.com/gorilla/mux"
)

// runKeyPrefix namespaces run records in the state store (E11).
const runKeyPrefix = "run:"

type MCPServerProcess struct {
	ServerID     string            `json:"server_id"`
	PID          int               `json:"pid"`
	Port         int               `json:"port"`
	Status       string            `json:"status"`
	StartedAt    time.Time         `json:"started_at"`
	StoppedAt    time.Time         `json:"stopped_at,omitempty"`
	Command      string            `json:"command"`
	Arguments    []string          `json:"arguments"`
	Environment  map[string]string `json:"environment"`
	LogFile      string            `json:"log_file"`
	ErrorMsg     string            `json:"error_msg,omitempty"`
	HealthCheck  time.Time         `json:"last_health_check"`
	RestartCount int               `json:"restart_count"`

	// stdin is the write end of the server's stdin pipe (E10). It stays open
	// while the process runs so a stdio server does not see EOF and exit.
	stdin io.WriteCloser
}

type MCPLifecycleService struct {
	registryService     *registry.MCPRegistryService
	installationService *installation.MCPInstallationService
	processes           map[string]*MCPServerProcess
	mutex               sync.RWMutex
	portRange           struct {
		start int
		end   int
	}
	logDir   string
	lifetime context.Context
	store    state.Store
}

// SetStateStore loads persisted run records and persists run state from now on
// (E11). A server recorded as running cannot still be running in a new process,
// so it is reconciled to stopped and its registry status is set back to installed.
func (s *MCPLifecycleService) SetStateStore(store state.Store) error {
	records, err := store.ListState(runKeyPrefix)
	if err != nil {
		return fmt.Errorf("load run state: %w", err)
	}

	s.mutex.Lock()
	defer s.mutex.Unlock()
	s.store = store
	for _, raw := range records {
		var p MCPServerProcess
		if err := json.Unmarshal([]byte(raw), &p); err != nil {
			continue
		}
		if p.Status == "running" || p.Status == "starting" || p.Status == "stopping" {
			p.Status = "stopped"
			p.PID = 0
			p.StoppedAt = time.Now()
			p.ErrorMsg = "not running after restart"
			s.registryService.UpdateServerStatus(p.ServerID, "installed")
		}
		if _, exists := s.processes[p.ServerID]; !exists {
			s.processes[p.ServerID] = &p
		}
		s.persistLocked(&p)
	}
	return nil
}

// persistLocked writes one run record to the store. Callers hold s.mutex.
func (s *MCPLifecycleService) persistLocked(p *MCPServerProcess) {
	if s.store == nil {
		return
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return
	}
	s.store.SetState(runKeyPrefix+p.ServerID, string(raw))
}

// SendStdin writes data to a running stdio server's stdin pipe (E10).
func (s *MCPLifecycleService) SendStdin(serverID string, data []byte) error {
	s.mutex.RLock()
	process, exists := s.processes[serverID]
	var pipe io.WriteCloser
	if exists && process.Status == "running" {
		pipe = process.stdin
	}
	s.mutex.RUnlock()

	if pipe == nil {
		return fmt.Errorf("server %s has no stdin pipe", serverID)
	}
	_, err := pipe.Write(data)
	return err
}

func NewMCPLifecycleService(registryService *registry.MCPRegistryService, installationService *installation.MCPInstallationService) *MCPLifecycleService {
	logDir := "./mcp_logs"
	if appLogDir, err := paths.GetMCPLogsDir(); err == nil {
		logDir = appLogDir
	}
	os.MkdirAll(logDir, 0755)

	service := &MCPLifecycleService{
		registryService:     registryService,
		installationService: installationService,
		processes:           make(map[string]*MCPServerProcess),
		logDir:              logDir,
	}
	service.portRange.start = 8100
	service.portRange.end = 8200

	return service
}

// SetLifetime sets the service-lifetime context that server processes run under (E9).
func (s *MCPLifecycleService) SetLifetime(ctx context.Context) {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	s.lifetime = ctx
}

// operationCtx is the context start and restart run under. It is the service
// lifetime, not the HTTP request, so a server does not die with the response (E9).
func (s *MCPLifecycleService) operationCtx() context.Context {
	s.mutex.RLock()
	defer s.mutex.RUnlock()
	if s.lifetime == nil {
		return context.Background()
	}
	return s.lifetime
}

func (s *MCPLifecycleService) Start(ctx context.Context) error {
	go s.healthMonitor(ctx)
	return nil
}

func (s *MCPLifecycleService) StartServer(ctx context.Context, serverID string, config map[string]string) error {
	server, err := s.registryService.GetServerByID(serverID)
	if err != nil {
		return fmt.Errorf("server not found: %w", err)
	}

	if server.Status != "installed" && server.Status != "running" {
		return fmt.Errorf("server is not installed")
	}

	s.mutex.Lock()
	if process, exists := s.processes[serverID]; exists && process.Status == "running" {
		s.mutex.Unlock()
		return fmt.Errorf("server is already running")
	}

	process := &MCPServerProcess{
		ServerID:    serverID,
		Status:      "starting",
		StartedAt:   time.Now(),
		Environment: make(map[string]string),
		LogFile:     filepath.Join(s.logDir, fmt.Sprintf("%s.log", serverID)),
	}

	for key, value := range config {
		process.Environment[key] = value
	}

	s.processes[serverID] = process
	s.mutex.Unlock()

	go s.startServerProcess(ctx, server, process)

	return nil
}

func (s *MCPLifecycleService) startServerProcess(ctx context.Context, server *registry.MCPServer, process *MCPServerProcess) {
	command, args := s.prepareCommand(server)
	process.Command = command
	process.Arguments = args

	logFile, err := os.Create(process.LogFile)
	if err != nil {
		s.updateProcessError(process, fmt.Sprintf("Failed to create log file: %v", err))
		return
	}
	defer logFile.Close()

	cmd := exec.CommandContext(ctx, command, args...)
	cmd.Env = os.Environ()
	for key, value := range process.Environment {
		cmd.Env = append(cmd.Env, fmt.Sprintf("%s=%s", key, value))
	}

	installDir, _ := paths.GetMCPServersDir()
	serverDir := filepath.Join(installDir, server.ID)
	cmd.Dir = serverDir

	cmd.Stdout = logFile
	cmd.Stderr = logFile

	// E10: keep a stdin pipe so the stdio server can speak MCP over it. The
	// pipe is closed by exec once the process exits.
	stdin, err := cmd.StdinPipe()
	if err != nil {
		s.updateProcessError(process, fmt.Sprintf("Failed to open stdin pipe: %v", err))
		return
	}

	if err := cmd.Start(); err != nil {
		s.updateProcessError(process, fmt.Sprintf("Failed to start process: %v", err))
		return
	}

	s.mutex.Lock()
	process.PID = cmd.Process.Pid
	process.Status = "running"
	process.stdin = stdin
	s.persistLocked(process)
	s.mutex.Unlock()

	s.registryService.UpdateServerStatus(server.ID, "running")

	err = cmd.Wait()

	s.mutex.Lock()
	process.Status = "stopped"
	process.StoppedAt = time.Now()
	process.stdin = nil
	if err != nil {
		process.ErrorMsg = err.Error()
	}
	s.persistLocked(process)
	s.mutex.Unlock()

	s.registryService.UpdateServerStatus(server.ID, "installed")
}

func (s *MCPLifecycleService) StopServer(serverID string) error {
	s.mutex.Lock()
	process, exists := s.processes[serverID]
	if !exists || process.Status != "running" {
		s.mutex.Unlock()
		return fmt.Errorf("server is not running")
	}

	process.Status = "stopping"
	s.mutex.Unlock()

	if process.PID > 0 {
		if err := terminateProcess(process.PID, false); err != nil {
			return fmt.Errorf("failed to stop process: %w", err)
		}
	}

	timeout := time.After(10 * time.Second)
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-timeout:
			if process.PID > 0 {
				terminateProcess(process.PID, true)
			}
			s.mutex.Lock()
			process.Status = "stopped"
			process.StoppedAt = time.Now()
			s.persistLocked(process)
			s.mutex.Unlock()
			return nil
		case <-ticker.C:
			s.mutex.RLock()
			if process.Status == "stopped" {
				s.mutex.RUnlock()
				return nil
			}
			s.mutex.RUnlock()
		}
	}
}

func (s *MCPLifecycleService) RestartServer(ctx context.Context, serverID string) error {
	if err := s.StopServer(serverID); err != nil {
		return err
	}
	time.Sleep(500 * time.Millisecond)
	return s.StartServer(ctx, serverID, nil)
}

func (s *MCPLifecycleService) GetServerProcess(serverID string) (*MCPServerProcess, error) {
	s.mutex.RLock()
	defer s.mutex.RUnlock()

	process, exists := s.processes[serverID]
	if !exists {
		return nil, fmt.Errorf("no process found for server: %s", serverID)
	}
	return process, nil
}

func (s *MCPLifecycleService) GetRunningServers() []*MCPServerProcess {
	s.mutex.RLock()
	defer s.mutex.RUnlock()

	var running []*MCPServerProcess
	for _, process := range s.processes {
		if process.Status == "running" {
			running = append(running, process)
		}
	}
	return running
}

// CommandFor returns the command and arguments the lifecycle runs for server.
// The capability probe starts the same command.
func (s *MCPLifecycleService) CommandFor(server *registry.MCPServer) (string, []string) {
	return s.prepareCommand(server)
}

func (s *MCPLifecycleService) prepareCommand(server *registry.MCPServer) (string, []string) {
	parts := strings.Fields(server.RunCommand)
	if len(parts) == 0 {
		return "", nil
	}

	command := parts[0]
	args := parts[1:]

	if server.Type == "typescript" || server.Type == "python" {
		args = append(args, "--transport", "stdio")
	}

	return command, args
}

func (s *MCPLifecycleService) updateProcessError(process *MCPServerProcess, errorMsg string) {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	process.Status = "error"
	process.ErrorMsg = errorMsg
	process.StoppedAt = time.Now()
	s.persistLocked(process)
}

func (s *MCPLifecycleService) healthMonitor(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.performHealthChecks()
		}
	}
}

func (s *MCPLifecycleService) performHealthChecks() {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	for serverID, process := range s.processes {
		if process.Status == "running" {
			if process.PID > 0 {
				if !isProcessAlive(process.PID) {
					process.Status = "stopped"
					process.StoppedAt = time.Now()
					process.ErrorMsg = "Process died unexpectedly"
					s.persistLocked(process)
					s.registryService.UpdateServerStatus(serverID, "installed")
				} else {
					process.HealthCheck = time.Now()
				}
			}
		}
	}
}

func (s *MCPLifecycleService) StartServerHandler(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	serverID := vars["id"]

	var config map[string]string
	if err := json.NewDecoder(r.Body).Decode(&config); err != nil {
		config = make(map[string]string)
	}

	if err := s.StartServer(s.operationCtx(), serverID, config); err != nil {
		http.Error(w, fmt.Sprintf(`{"error":"%s"}`, err.Error()), http.StatusBadRequest)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{"message": "Server start initiated"})
}

func (s *MCPLifecycleService) StopServerHandler(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	serverID := vars["id"]

	if err := s.StopServer(serverID); err != nil {
		http.Error(w, fmt.Sprintf(`{"error":"%s"}`, err.Error()), http.StatusBadRequest)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{"message": "Server stop initiated"})
}

func (s *MCPLifecycleService) RestartServerHandler(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	serverID := vars["id"]

	if err := s.RestartServer(s.operationCtx(), serverID); err != nil {
		http.Error(w, fmt.Sprintf(`{"error":"%s"}`, err.Error()), http.StatusBadRequest)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{"message": "Server restart initiated"})
}

func (s *MCPLifecycleService) GetRunningServersHandler(w http.ResponseWriter, r *http.Request) {
	running := s.GetRunningServers()
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"servers": running,
		"count":   len(running),
	})
}

func (s *MCPLifecycleService) RegisterHandlers(router *mux.Router) {
	mcpRouter := router.PathPrefix("/api/v1/mcp").Subrouter()
	mcpRouter.HandleFunc("/servers/{id}/start", s.StartServerHandler).Methods("POST")
	mcpRouter.HandleFunc("/servers/{id}/stop", s.StopServerHandler).Methods("POST")
	mcpRouter.HandleFunc("/servers/{id}/restart", s.RestartServerHandler).Methods("POST")
	mcpRouter.HandleFunc("/servers/running", s.GetRunningServersHandler).Methods("GET")
}
