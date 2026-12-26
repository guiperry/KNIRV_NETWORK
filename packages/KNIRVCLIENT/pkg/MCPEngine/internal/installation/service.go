package installation

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"mcp_engine/internal/paths"
	"mcp_engine/internal/registry"
	"mcp_engine/internal/state"
	"mcp_engine/internal/terminal"

	"github.com/gorilla/mux"
)

type MCPInstallationStatus struct {
	ServerID    string    `json:"server_id"`
	Status      string    `json:"status"`
	Progress    int       `json:"progress"`
	Message     string    `json:"message"`
	Error       string    `json:"error,omitempty"`
	StartedAt   time.Time `json:"started_at"`
	CompletedAt time.Time `json:"completed_at,omitempty"`
	LogOutput   []string  `json:"log_output"`
}

// ProgressSink receives install progress and log lines for a server, so the
// terminal WebSocket can stream them (E17). Nil means no streaming.
type ProgressSink interface {
	Publish(serverID string, msg terminal.TerminalMessage)
}

// installKeyPrefix namespaces install records in the state store (E11).
const installKeyPrefix = "install:"

type MCPInstallationService struct {
	registryService *registry.MCPRegistryService
	installations   map[string]*MCPInstallationStatus
	mutex           sync.RWMutex
	installDir      string
	lifetime        context.Context
	store           state.Store
	sink            ProgressSink
}

// SetProgressSink streams progress and log lines to sink (E17).
func (s *MCPInstallationService) SetProgressSink(sink ProgressSink) {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	s.sink = sink
}

// SetStateStore loads persisted install records and persists every change from
// now on (E11). A record that was still installing when the last process exited
// cannot resume, so it is reconciled to failed.
func (s *MCPInstallationService) SetStateStore(store state.Store) error {
	records, err := store.ListState(installKeyPrefix)
	if err != nil {
		return fmt.Errorf("load install state: %w", err)
	}

	s.mutex.Lock()
	defer s.mutex.Unlock()
	s.store = store
	for _, raw := range records {
		var st MCPInstallationStatus
		if err := json.Unmarshal([]byte(raw), &st); err != nil {
			continue
		}
		if st.Status == "installing" || st.Status == "pending" {
			st.Status = "failed"
			st.Progress = 0
			st.Error = "installation interrupted by restart"
			st.CompletedAt = time.Now()
		}
		stCopy := st
		s.installations[st.ServerID] = &stCopy
		s.persistLocked(&stCopy)
	}
	return nil
}

// persistLocked writes one install record to the store. Callers hold s.mutex.
func (s *MCPInstallationService) persistLocked(status *MCPInstallationStatus) {
	if s.store == nil {
		return
	}
	raw, err := json.Marshal(status)
	if err != nil {
		return
	}
	s.store.SetState(installKeyPrefix+status.ServerID, string(raw))
}

func NewMCPInstallationService(registryService *registry.MCPRegistryService) *MCPInstallationService {
	installDir, err := paths.GetMCPServersDir()
	if err != nil {
		installDir = filepath.Join(".", "mcp_servers")
	}
	paths.EnsureDir(installDir)

	return &MCPInstallationService{
		registryService: registryService,
		installations:   make(map[string]*MCPInstallationStatus),
		installDir:      installDir,
	}
}

// SetLifetime sets the service-lifetime context that install work runs under (E9).
func (s *MCPInstallationService) SetLifetime(ctx context.Context) {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	s.lifetime = ctx
}

// operationCtx is the context install work runs under. It is the service lifetime,
// not the HTTP request, so an install survives its response and stops at shutdown (E9).
func (s *MCPInstallationService) operationCtx() context.Context {
	s.mutex.RLock()
	defer s.mutex.RUnlock()
	if s.lifetime == nil {
		return context.Background()
	}
	return s.lifetime
}

func (s *MCPInstallationService) InstallServer(ctx context.Context, serverID string) error {
	server, err := s.registryService.GetServerByID(serverID)
	if err != nil {
		return fmt.Errorf("server not found: %w", err)
	}

	s.mutex.Lock()
	if status, exists := s.installations[serverID]; exists && status.Status == "installing" {
		s.mutex.Unlock()
		return fmt.Errorf("server is already being installed")
	}

	status := &MCPInstallationStatus{
		ServerID:  serverID,
		Status:    "pending",
		Progress:  0,
		Message:   "Installation queued",
		StartedAt: time.Now(),
		LogOutput: make([]string, 0),
	}
	s.installations[serverID] = status
	s.persistLocked(status)
	s.mutex.Unlock()

	go s.performInstallation(ctx, server, status)
	return nil
}

func (s *MCPInstallationService) performInstallation(ctx context.Context, server *registry.MCPServer, status *MCPInstallationStatus) {
	s.updateStatus(status, "installing", 10, "Starting installation...")

	serverDir := filepath.Join(s.installDir, server.ID)
	if err := os.MkdirAll(serverDir, 0755); err != nil {
		s.updateStatusError(status, fmt.Sprintf("Failed to create directory: %v", err))
		return
	}

	s.updateStatus(status, "installing", 20, "Created installation directory")

	var err error
	switch server.Type {
	case "python":
		err = s.installPythonServer(ctx, server, status, serverDir)
	case "typescript":
		err = s.installTypescriptServer(ctx, server, status, serverDir)
	default:
		err = s.installTypescriptServer(ctx, server, status, serverDir)
	}

	if err != nil {
		s.updateStatusError(status, fmt.Sprintf("Installation failed: %v", err))
		return
	}

	s.registryService.UpdateServerStatus(server.ID, "installed")
	s.updateStatus(status, "installed", 100, "Installation completed successfully")
	s.mutex.Lock()
	status.CompletedAt = time.Now()
	s.persistLocked(status)
	s.mutex.Unlock()
}

func (s *MCPInstallationService) installPythonServer(ctx context.Context, server *registry.MCPServer, status *MCPInstallationStatus, serverDir string) error {
	s.updateStatus(status, "installing", 30, "Installing Python dependencies...")
	if err := s.checkCommand("uvx"); err != nil {
		return fmt.Errorf("uvx not found: %w", err)
	}

	s.updateStatus(status, "installing", 40, "uvx found, proceeding...")
	packageName := s.extractPackageName(server.InstallCommand, "uvx")
	if packageName == "" {
		packageName = strings.ToLower(strings.ReplaceAll(server.Name, " ", ""))
	}

	s.updateStatus(status, "installing", 50, fmt.Sprintf("Installing package: %s", packageName))
	cmd := exec.CommandContext(ctx, "uvx", "install", packageName)
	cmd.Dir = serverDir

	output, err := s.runCommandWithOutput(cmd, status)
	if err != nil {
		return fmt.Errorf("uvx install failed: %w", err)
	}

	s.updateStatus(status, "installing", 80, "Python package installed successfully")
	s.addLogOutput(status, fmt.Sprintf("Installation output: %s", output))

	s.updateStatus(status, "installing", 90, "Verifying installation...")
	verifyCmd := exec.CommandContext(ctx, "uvx", "run", packageName, "--help")
	if _, err := verifyCmd.Output(); err != nil {
		s.addLogOutput(status, fmt.Sprintf("Verification warning: %v", err))
	} else {
		s.addLogOutput(status, "Installation verified successfully")
	}

	return nil
}

func (s *MCPInstallationService) installTypescriptServer(ctx context.Context, server *registry.MCPServer, status *MCPInstallationStatus, serverDir string) error {
	s.updateStatus(status, "installing", 30, "Installing Node.js dependencies...")
	if err := s.checkCommand("npx"); err != nil {
		return fmt.Errorf("npx not found: %w", err)
	}

	s.updateStatus(status, "installing", 40, "npx found, proceeding...")
	packageName := s.extractPackageName(server.InstallCommand, "npx")
	if packageName == "" {
		packageName = "@modelcontextprotocol/server-" + strings.ToLower(strings.ReplaceAll(server.Name, " ", ""))
	}

	s.updateStatus(status, "installing", 50, fmt.Sprintf("Installing package: %s", packageName))

	cmd := exec.CommandContext(ctx, "npx", "-y", packageName, "--help")
	cmd.Dir = serverDir

	output, err := s.runCommandWithOutput(cmd, status)
	if err != nil {
		cmd = exec.CommandContext(ctx, "npx", "-y", packageName, "--version")
		output, err = s.runCommandWithOutput(cmd, status)
		if err != nil {
			// E13: the check failed, so the install failed. Report it with the
			// output instead of reporting the package as installed.
			return fmt.Errorf("npx check failed for %s: %w; output: %s", packageName, err, strings.TrimSpace(output))
		}
	}
	s.updateStatus(status, "installing", 80, "TypeScript package verified successfully")
	s.addLogOutput(status, fmt.Sprintf("Verification output: %s", output))

	s.updateStatus(status, "installing", 90, "Installation completed")
	return nil
}

func (s *MCPInstallationService) GetInstallationStatus(serverID string) (*MCPInstallationStatus, error) {
	s.mutex.RLock()
	defer s.mutex.RUnlock()

	status, exists := s.installations[serverID]
	if !exists {
		return nil, fmt.Errorf("no installation status found for server: %s", serverID)
	}
	return status, nil
}

func (s *MCPInstallationService) checkCommand(command string) error {
	_, err := exec.LookPath(command)
	return err
}

func (s *MCPInstallationService) extractPackageName(installCommand, tool string) string {
	parts := strings.Fields(installCommand)
	for i, part := range parts {
		if part == tool && i+1 < len(parts) {
			for j := i + 1; j < len(parts); j++ {
				if !strings.HasPrefix(parts[j], "-") {
					return parts[j]
				}
			}
		}
	}
	return ""
}

func (s *MCPInstallationService) runCommandWithOutput(cmd *exec.Cmd, status *MCPInstallationStatus) (string, error) {
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return "", err
	}

	if err := cmd.Start(); err != nil {
		return "", err
	}

	var output strings.Builder

	go func() {
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			line := scanner.Text()
			output.WriteString(line + "\n")
			s.addLogOutput(status, line)
		}
	}()

	go func() {
		scanner := bufio.NewScanner(stderr)
		for scanner.Scan() {
			line := scanner.Text()
			output.WriteString(line + "\n")
			s.addLogOutput(status, line)
		}
	}()

	err = cmd.Wait()
	return output.String(), err
}

func (s *MCPInstallationService) updateStatus(status *MCPInstallationStatus, newStatus string, progress int, message string) {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	status.Status = newStatus
	status.Progress = progress
	status.Message = message
	if s.sink != nil {
		s.sink.Publish(status.ServerID, terminal.TerminalMessage{
			Type: "progress", Step: progress, Total: 100, Description: message,
		})
	}
}

func (s *MCPInstallationService) updateStatusError(status *MCPInstallationStatus, errorMsg string) {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	status.Status = "failed"
	status.Progress = 0
	status.Error = errorMsg
	status.CompletedAt = time.Now()
	s.registryService.UpdateServerStatus(status.ServerID, "available")
	s.persistLocked(status)
	if s.sink != nil {
		s.sink.Publish(status.ServerID, terminal.TerminalMessage{Type: "error", Message: errorMsg})
	}
}

func (s *MCPInstallationService) addLogOutput(status *MCPInstallationStatus, line string) {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	status.LogOutput = append(status.LogOutput, fmt.Sprintf("[%s] %s", time.Now().Format("15:04:05"), line))
	if len(status.LogOutput) > 100 {
		status.LogOutput = status.LogOutput[len(status.LogOutput)-100:]
	}
	if s.sink != nil {
		s.sink.Publish(status.ServerID, terminal.TerminalMessage{Type: "output", Data: line})
	}
}

func (s *MCPInstallationService) InstallServerHandler(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	serverID := vars["id"]

	if err := s.InstallServer(s.operationCtx(), serverID); err != nil {
		http.Error(w, fmt.Sprintf(`{"error":"%s"}`, err.Error()), http.StatusBadRequest)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	// Install jobs are keyed by server ID, so the job ID is the server ID.
	json.NewEncoder(w).Encode(map[string]interface{}{"message": "Installation started", "job_id": serverID})
}

func (s *MCPInstallationService) GetInstallationStatusHandler(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	serverID := vars["id"]

	status, err := s.GetInstallationStatus(serverID)
	if err != nil {
		http.Error(w, `{"error":"installation status not found"}`, http.StatusNotFound)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{"status": status})
}

func (s *MCPInstallationService) RegisterHandlers(router *mux.Router) {
	mcpRouter := router.PathPrefix("/api/v1/mcp").Subrouter()
	mcpRouter.HandleFunc("/servers/{id}/install", s.InstallServerHandler).Methods("POST")
	mcpRouter.HandleFunc("/servers/{id}/install", s.UninstallServerHandler).Methods("DELETE")
	mcpRouter.HandleFunc("/servers/{id}/status", s.GetInstallationStatusHandler).Methods("GET")
	mcpRouter.HandleFunc("/jobs/{id}", s.GetJobHandler).Methods("GET")
}

// GetJobHandler reports state and output of an install job (C5.3: GET /jobs/{id}).
// Install job IDs are the server ID, so this reads the installation record.
func (s *MCPInstallationService) GetJobHandler(w http.ResponseWriter, r *http.Request) {
	jobID := mux.Vars(r)["id"]

	status, err := s.GetInstallationStatus(jobID)
	if err != nil {
		http.Error(w, `{"error":"job not found"}`, http.StatusNotFound)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"job": map[string]interface{}{
			"id":         jobID,
			"kind":       "install",
			"state":      status.Status,
			"progress":   status.Progress,
			"message":    status.Message,
			"error":      status.Error,
			"log_output": status.LogOutput,
		},
	})
}
