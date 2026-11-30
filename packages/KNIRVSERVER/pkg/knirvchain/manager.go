package knirvchain

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"KNIRVCHAIN/internal/pidstop"

	"go.uber.org/zap"
)

// chainRecord is the pidstop record name of the KNIRVCHAIN child this manager started.
const chainRecord = "knirvchain"

// killStaleChain stops the KNIRVCHAIN recorded in runDir by an earlier manager that died
// without stopping it. Only that recorded pid is signalled, and only while it is still
// the process the record names. No process is matched by name.
func killStaleChain(runDir string) error {
	if runDir == "" {
		return nil
	}
	// No pid file: nothing was recorded, so there is nothing to refuse (StopRecorded returns NotRecorded on a missing file before its platform gate).
	if _, serr := os.Lstat(filepath.Join(runDir, chainRecord+".pid")); os.IsNotExist(serr) {
		return nil
	}
	outcome, err := pidstop.StopNamed(runDir, chainRecord)
	if outcome == pidstop.Refused {
		return fmt.Errorf("stale KNIRVCHAIN record cannot be stopped; not starting a second instance: %w", err)
	}
	if err != nil {
		log.Printf("KNIRVCHAIN: stale pid record not usable: %v", err)
	}
	return nil
}

func waitForPortFree(port int, deadline time.Duration) bool {
	end := time.Now().Add(deadline)
	for time.Now().Before(end) {
		ln, err := net.Listen("tcp", fmt.Sprintf(":%d", port))
		if err == nil {
			ln.Close()
			return true
		}
		time.Sleep(200 * time.Millisecond)
	}
	return false
}

type Manager struct {
	binaryPath string
	config     *ManagerConfig
	cmd        *exec.Cmd
	logger     *zap.Logger
	client     *http.Client
	mu         sync.RWMutex
	running    bool
	baseURL    string
}

type ManagerConfig struct {
	BinaryPath    string
	SocketPath    string
	P2PSocketPath string
	Port          int
	P2PPort       int
	APIPort       int
	DataPath      string
	Role          string
	ChainID       string
	StartTimeout  time.Duration
	StopTimeout   time.Duration
	Stdout        io.Writer
	Stderr        io.Writer
}

type HealthStatus struct {
	Status    string    `json:"status"`
	Running   bool      `json:"running"`
	Port      int       `json:"port"`
	Timestamp time.Time `json:"timestamp"`
}

func getChainAppDataDir() string {
	if explicit := strings.TrimSpace(os.Getenv("KNIRV_APP_DATA_DIR")); explicit != "" {
		return explicit
	}
	if err := os.MkdirAll("/var/lib/knirvserver", 0755); err == nil {
		return "/var/lib/knirvserver"
	}
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, ".local", "share", "knirvserver")
	}
	if usr, err := user.Current(); err == nil {
		return filepath.Join(usr.HomeDir, ".local", "share", "knirvserver")
	}
	return filepath.Join(os.TempDir(), "knirvserver", "data")
}

func DefaultManagerConfig() *ManagerConfig {
	appDataDir := getChainAppDataDir()
	return &ManagerConfig{
		SocketPath:    filepath.Join(appDataDir, "sockets", "chain.sock"),
		P2PSocketPath: filepath.Join(appDataDir, "sockets", "chain-p2p.sock"),
		Port:          8083,
		P2PPort:       4001,
		APIPort:       9090,
		DataPath:      filepath.Join(appDataDir, "knirvchain"),
		Role:          "client",
		ChainID:       "knirv-testnet-1",
		StartTimeout:  30 * time.Second,
		StopTimeout:   10 * time.Second,
	}
}

func NewManager(cfg *ManagerConfig, logger *zap.Logger) *Manager {
	if cfg == nil {
		cfg = DefaultConfig()
	}

	defaults := DefaultManagerConfig()
	if cfg.SocketPath == "" {
		cfg.SocketPath = defaults.SocketPath
	}
	if cfg.P2PSocketPath == "" {
		cfg.P2PSocketPath = defaults.P2PSocketPath
	}
	if cfg.Port == 0 {
		cfg.Port = defaults.Port
	}
	if cfg.APIPort == 0 {
		cfg.APIPort = cfg.Port
	}
	if cfg.P2PPort == 0 {
		cfg.P2PPort = defaults.P2PPort
	}
	if cfg.Role == "" {
		cfg.Role = defaults.Role
	}
	if cfg.ChainID == "" {
		cfg.ChainID = defaults.ChainID
	}
	if cfg.DataPath == "" {
		cfg.DataPath = defaults.DataPath
	}

	if logger == nil {
		logger, _ = zap.NewProduction()
	}

	var baseURL string
	var client *http.Client
	if cfg.SocketPath != "" {
		baseURL = "http://localhost"
		client = &http.Client{
			Timeout: 10 * time.Second,
			Transport: &http.Transport{
				DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
					return (&net.Dialer{}).DialContext(ctx, "unix", cfg.SocketPath)
				},
			},
		}
	} else {
		baseURL = fmt.Sprintf("http://localhost:%d", cfg.Port)
		client = &http.Client{
			Timeout: 10 * time.Second,
		}
	}

	m := &Manager{
		binaryPath: cfg.BinaryPath,
		config:     cfg,
		logger:     logger,
		baseURL:    baseURL,
		client:     client,
	}

	return m
}

func DefaultConfig() *ManagerConfig {
	cfg := DefaultManagerConfig()
	return cfg
}

func (m *Manager) Start(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.running {
		m.logger.Info("KNIRVCHAIN already running")
		return nil
	}

	if m.config.BinaryPath == "" {
		m.config.BinaryPath = "./knirvchain"
	}

	resolved, err := resolveBinaryPath(m.config.BinaryPath)
	if err != nil {
		return fmt.Errorf("KNIRVCHAIN binary not found (tried %s and fallbacks): %w", m.config.BinaryPath, err)
	}
	m.config.BinaryPath = resolved

	preflightClient := &http.Client{Timeout: 3 * time.Second}
	if m.config.SocketPath != "" {
		preflightClient = m.client
	}
	if resp, err := preflightClient.Get(fmt.Sprintf("%s/health", m.baseURL)); err == nil {
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			m.logger.Info("Adopting existing healthy KNIRVCHAIN process (skipping new spawn)")
			m.running = true
			return nil
		}
	}

	m.logger.Info("Killing any stale KNIRVCHAIN processes", zap.String("binary", m.config.BinaryPath))
	if err := killStaleChain(filepath.Join(getChainAppDataDir(), "run")); err != nil {
		return err
	}

	if m.config.SocketPath == "" && !waitForPortFree(m.config.Port, 5*time.Second) {
		m.logger.Warn("API port still occupied after kill — proceeding anyway",
			zap.Int("port", m.config.Port))
	}

	m.logger.Info("Starting KNIRVCHAIN",
		zap.String("binary", m.config.BinaryPath),
		zap.Int("port", m.config.Port),
		zap.Int("api_port", m.config.APIPort),
		zap.Int("p2p_port", m.config.P2PPort),
		zap.String("socket_path", m.config.SocketPath),
		zap.String("role", m.config.Role))

	env := os.Environ()
	env = append(env,
		fmt.Sprintf("KNIRV_HTTP_PORT=%d", m.config.Port),
		fmt.Sprintf("KNIRV_P2P_PORT=%d", m.config.P2PPort),
		fmt.Sprintf("KNIRV_CHAIN_ID=%s", m.config.ChainID),
		fmt.Sprintf("KNIRV_DATA_DIR=%s", m.config.DataPath),
		fmt.Sprintf("KNIRV_SOCKET_PATH=%s", m.config.SocketPath),
		"KNIRV_MANAGED_BY_SERVER=true",
		// GATEWAY_SOCKET_PATH is no longer needed — KNIRVCHAIN now calls the
		// gateway directly via http://localhost:8080.
	)

	// The role arrives canonical ("Root", "Bootnode", "Peer", "Client") from
	// noderole.Resolve via the caller. An unknown value is a configuration
	// mistake: warn and start as Client rather than passing it to the binary.
	role := m.config.Role
	if !isKnownRole(role) {
		m.logger.Warn("Unrecognised KNIRVCHAIN role; starting as Client",
			zap.String("configured_role", m.config.Role),
			zap.String("valid_roles", "root, bootnode, peer, client"))
		role = "Client"
	}
	args := []string{
		"-role", role,
		"-p2p.port", fmt.Sprintf("%d", m.config.P2PPort),
		"-skip-install",
		"-non-interactive",
		"-gui=false",
	}
	if m.config.SocketPath != "" {
		args = append(args, "-socket", m.config.SocketPath)
	} else {
		args = append(args, "-port", fmt.Sprintf("%d", m.config.Port))
	}

	m.cmd = exec.Command(m.config.BinaryPath, args...)
	m.cmd.Env = env
	if m.config.Stdout != nil {
		m.cmd.Stdout = m.config.Stdout
	} else {
		m.cmd.Stdout = os.Stdout
	}
	if m.config.Stderr != nil {
		m.cmd.Stderr = m.config.Stderr
	} else {
		m.cmd.Stderr = os.Stderr
	}
	m.cmd.SysProcAttr = newProcessGroupAttr()

	if err := m.cmd.Start(); err != nil {
		return fmt.Errorf("failed to start KNIRVCHAIN: %w", err)
	}

	if err := pidstop.RecordCmd(filepath.Join(getChainAppDataDir(), "run"), chainRecord, m.cmd); err != nil {
		m.logger.Warn("could not record the KNIRVCHAIN pid", zap.Error(err))
	}
	m.logger.Info("KNIRVCHAIN subprocess started",
		zap.Int("pid", m.cmd.Process.Pid))

	m.running = true
	m.logger.Info("KNIRVCHAIN started successfully",
		zap.String("url", m.baseURL))

	go func(parentCtx context.Context) {
		if err := m.waitForHealth(parentCtx); err != nil {
			m.logger.Warn("KNIRVCHAIN health check did not pass during startup window", zap.Error(err))
			return
		}
		m.logger.Info("KNIRVCHAIN health check passed", zap.String("url", m.baseURL))
	}(ctx)

	return nil
}

func isKnownRole(role string) bool {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "root", "bootnode", "peer", "client":
		return true
	}
	return false
}

func resolveBinaryPath(configured string) (string, error) {
	var candidates []string

	if envPath := os.Getenv("KNIRV_CHAIN_BINARY_PATH"); envPath != "" {
		candidates = append(candidates, envPath)
	}

	if extractedPath, err := ExtractEmbeddedBinary(""); err == nil {
		candidates = append(candidates, extractedPath)
	}

	if exe, err := os.Executable(); err == nil {
		exeDir := filepath.Dir(exe)
		candidates = append(candidates,
			filepath.Join(exeDir, "knirvchain"),
			filepath.Join(exeDir, "bin", "knirvchain"),
			filepath.Join(exeDir, "..", "bin", "knirvchain"),
		)
	}

	embeddedDir := filepath.Join(getChainAppDataDir(), "bin")
	candidates = append(candidates,
		filepath.Join(embeddedDir, "knirvchain"),
		filepath.Join(embeddedDir, "..", "bin", "knirvchain"),
	)

	candidates = append(candidates, configured)

	dir, _ := os.Getwd()
	candidates = append(candidates,
		filepath.Join(dir, "bin", "knirvchain"),
		filepath.Join(dir, "..", "bin", "knirvchain"),
		filepath.Join(filepath.Dir(configured), "bin", "knirvchain"),
	)

	for _, p := range candidates {
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}

	return "", fmt.Errorf("binary not found in any candidate location")
}

func (m *Manager) waitForHealth(ctx context.Context) error {
	deadline, cancel := context.WithTimeout(ctx, m.config.StartTimeout)
	defer cancel()

	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()

	healthURL := fmt.Sprintf("%s/health", m.baseURL)

	for {
		select {
		case <-deadline.Done():
			return fmt.Errorf("timeout waiting for KNIRVCHAIN health check")
		case <-ticker.C:
			resp, err := m.client.Get(healthURL)
			if err == nil {
				resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					m.logger.Debug("KNIRVCHAIN health check passed")
					return nil
				}
			}
		}
	}
}

func (m *Manager) Stop(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if !m.running || m.cmd == nil || m.cmd.Process == nil {
		return nil
	}

	m.logger.Info("Stopping KNIRVCHAIN")

	if err := m.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		m.logger.Warn("Failed to send SIGTERM, forcing kill",
			zap.Error(err))
		killProcessGroup(m.cmd.Process.Pid)
	}

	done := make(chan error, 1)
	go func() {
		done <- m.cmd.Wait()
	}()

	select {
	case err := <-done:
		m.running = false
		if err != nil {
			m.logger.Info("KNIRVCHAIN stopped", zap.Error(err))
		} else {
			m.logger.Info("KNIRVCHAIN stopped gracefully")
		}
		return nil
	case <-time.After(m.config.StopTimeout):
		m.logger.Warn("Timeout waiting for graceful shutdown, forcing kill")
		killProcessGroup(m.cmd.Process.Pid)
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			m.logger.Warn("Wait() did not complete after Kill() — zombie possible")
		}
		m.running = false
		return fmt.Errorf("forced shutdown after timeout")
	}
}

func (m *Manager) IsRunning() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.running
}

func (m *Manager) GetBaseURL() string {
	return m.baseURL
}

func (m *Manager) GetConfig() *ManagerConfig {
	return m.config
}

func (m *Manager) HealthCheck(ctx context.Context) error {
	resp, err := m.client.Get(fmt.Sprintf("%s/health", m.baseURL))
	if err != nil {
		return fmt.Errorf("health check failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("health check returned status %d", resp.StatusCode)
	}

	return nil
}

func (m *Manager) GetHealthStatus(ctx context.Context) (*HealthStatus, error) {
	url := fmt.Sprintf("%s/health", m.baseURL)
	resp, err := m.client.Get(url)
	if err != nil {
		return nil, fmt.Errorf("failed to get health status: %w", err)
	}
	defer resp.Body.Close()

	var status HealthStatus
	if err := json.NewDecoder(resp.Body).Decode(&status); err != nil {
		return nil, fmt.Errorf("failed to decode health status: %w", err)
	}

	return &status, nil
}

func (m *Manager) GetPID() int {
	if m.cmd != nil && m.cmd.Process != nil {
		return m.cmd.Process.Pid
	}
	return 0
}
