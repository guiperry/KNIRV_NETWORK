package knirvoracle

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/KNIRV/KNIRV_NETWORK/KNIRVORACLE/internal/pidstop"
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

	"go.uber.org/zap"
)

// oracleRecord is the pidstop record name of the KNIRVORACLE child this manager started.
const oracleRecord = "knirvoracle"

// killStaleOracle stops the KNIRVORACLE recorded in runDir by an earlier manager that
// died without stopping it. Only that recorded pid is signalled, and only while it is
// still the process the record names. No process is matched by name.
func killStaleOracle(runDir string) error {
	if runDir == "" {
		return nil
	}
	// No pid file: nothing was recorded, so there is nothing to refuse (StopRecorded returns NotRecorded on a missing file before its platform gate).
	if _, serr := os.Lstat(filepath.Join(runDir, oracleRecord+".pid")); os.IsNotExist(serr) {
		return nil
	}
	outcome, err := pidstop.StopNamed(runDir, oracleRecord)
	if outcome == pidstop.Refused {
		return fmt.Errorf("stale KNIRVORACLE record cannot be stopped; not starting a second instance: %w", err)
	}
	if err != nil {
		log.Printf("KNIRVORACLE: stale pid record not usable: %v", err)
	}
	return nil
}

func waitForSocketFree(socketPath string, deadline time.Duration) bool {
	end := time.Now().Add(deadline)
	for time.Now().Before(end) {
		if _, err := net.Dial("unix", socketPath); err != nil {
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
	// activator performs the 8.6 promotion/demotion AppRole swap. It is wired by
	// NewManager from ManagerConfig; tests may override it via SetActivator.
	activator *OracleActivator
	// restart restarts the Oracle child in a new mode. It is a seam so tests can
	// observe the target mode without spawning a real binary.
	restart func(ctx context.Context, mode string) error
}

// Oracle activation modes, mirroring noderole.OracleMode. They are duplicated
// as plain strings because this package must stay importable without the SDK
// module; noderole.Resolve is the only place that decides which one a node gets.
const (
	ModeActive  = "active"
	ModeStandby = "standby"
	ModeOff     = "off"
)

type ManagerConfig struct {
	BinaryPath  string
	SocketPath  string
	DataPath    string
	RootKeyPath string
	// Mode is "active", "standby" or "off" from noderole.Resolve. Empty keeps
	// the historical behaviour (activate when a valid root.key is present).
	Mode string
	// Validator is rendered to the Oracle child as ORACLE_VALIDATOR_MODE. It is
	// never exported to any other child.
	Validator    bool
	StartTimeout time.Duration
	StopTimeout  time.Duration
	Stdout       io.Writer
	Stderr       io.Writer
	EnvOverrides map[string]string
	// BaoSocketPath is the OpenBao plugin unix socket used by the promotion
	// AppRole swap (8.6). Empty disables the swap (Promote/Demote will surface a
	// Degraded error rather than silently changing the Oracle's signing identity).
	BaoSocketPath string
}

type HealthStatus struct {
	Status    string    `json:"status"`
	Running   bool      `json:"running"`
	Socket    string    `json:"socket"`
	Timestamp time.Time `json:"timestamp"`
}

func getOracleAppDataDir() string {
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
	appDataDir := getOracleAppDataDir()
	return &ManagerConfig{
		SocketPath:   filepath.Join(appDataDir, "sockets", "oracle.sock"),
		DataPath:     filepath.Join(appDataDir, "oracle"),
		StartTimeout: 30 * time.Second,
		StopTimeout:  10 * time.Second,
	}
}

func NewManager(cfg *ManagerConfig, logger *zap.Logger) *Manager {
	if cfg == nil {
		cfg = DefaultManagerConfig()
	}

	defaults := DefaultManagerConfig()
	if cfg.SocketPath == "" {
		cfg.SocketPath = defaults.SocketPath
	}
	if cfg.StartTimeout == 0 {
		cfg.StartTimeout = defaults.StartTimeout
	}
	if cfg.StopTimeout == 0 {
		cfg.StopTimeout = defaults.StopTimeout
	}

	if logger == nil {
		logger, _ = zap.NewProduction()
	}

	m := &Manager{
		binaryPath: cfg.BinaryPath,
		config:     cfg,
		logger:     logger,
		baseURL:    "http://unix",
		client: &http.Client{
			Timeout: 10 * time.Second,
			Transport: &http.Transport{
				DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
					return (&net.Dialer{}).DialContext(ctx, "unix", cfg.SocketPath)
				},
			},
		},
	}

	m.restart = m.restartInMode
	// The 8.6 promotion/demotion AppRole swap is injected by the production
	// constructor (launcher.NewOracleManager) via SetActivator, which wires the
	// real launcher.AppRolePromoter (it talks to OpenBao over the plugin socket).
	// A bare NewManager therefore leaves a nil activator on purpose, so Promote/
	// Demote fail loudly instead of silently running with no AppRole promoter.
	// Direct use of NewManager on a production path is unreachable as a working
	// failover path; always go through launcher.NewOracleManager.
	m.activator = nil

	return m
}

// SetActivator overrides the promotion/demotion activator (used by tests and by
// the backend_server when it constructs a custom AppRolePromoter).
func (m *Manager) SetActivator(a *OracleActivator) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.activator = a
}

// SetRestartFunc overrides the restart seam used by Promote/Demote. It exists so
// callers (and tests) can observe the target mode without spawning a real Oracle
// binary; the default restart restarts the Oracle child in the new mode.
func (m *Manager) SetRestartFunc(fn func(ctx context.Context, mode string) error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.restart = fn
}

// Promoter exposes the configured AppRolePromoter (nil until the activator is
// constructed). It exists so the backend_server can inspect the wiring.
func (m *Manager) Promoter() AppRolePromoter {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.activator == nil {
		return nil
	}
	return m.activator.promoter
}

// Promote is the 8.6 promotion transition: swap the Oracle's OpenBao AppRole from
// oracle-standby to oracle-active and restart the Oracle child in active mode. It
// is invoked only by the failover service once this node is the elected acting
// root (CONFIRMED). A swap failure is returned to the caller so the failover phase
// is left unchanged (surfaced as a metric + WARN), never silently applied.
func (m *Manager) Promote(ctx context.Context, t PromotionTransition) error {
	m.mu.RLock()
	a := m.activator
	m.mu.RUnlock()
	if a == nil {
		return fmt.Errorf("oracle activator not configured")
	}
	mode, err := a.Activate(ctx, t)
	if err != nil {
		m.logger.Warn("oracle promotion AppRole swap failed; failover phase unchanged", zap.Error(err))
		return err
	}
	return m.restart(ctx, mode)
}

// Demote is the 8.6 demotion transition (RECLAIMED by the original root): swap the
// Oracle back to oracle-standby and restart in standby mode, resuming following.
func (m *Manager) Demote(ctx context.Context, t PromotionTransition) error {
	m.mu.RLock()
	a := m.activator
	m.mu.RUnlock()
	if a == nil {
		return fmt.Errorf("oracle activator not configured")
	}
	mode, err := a.Deactivate(ctx, t)
	if err != nil {
		m.logger.Warn("oracle demotion AppRole swap failed; failover phase unchanged", zap.Error(err))
		return err
	}
	return m.restart(ctx, mode)
}

// restartInMode restarts the Oracle child in the given mode (active/standby/off),
// preserving the in-memory snapshot (the child archives its own previous data dir
// when it restarts in a new mode).
func (m *Manager) restartInMode(ctx context.Context, mode string) error {
	m.mu.Lock()
	m.config.Mode = mode
	m.mu.Unlock()
	if m.running {
		if err := m.Stop(ctx); err != nil {
			m.logger.Warn("failed to stop oracle before promotion restart", zap.Error(err))
		}
	}
	return m.Start(ctx)
}

func (m *Manager) Start(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.running {
		m.logger.Info("KNIRVORACLE already running")
		return nil
	}

	// The mode is decided by noderole.Resolve; this manager only enforces it.
	mode := strings.TrimSpace(m.config.Mode)
	if mode == "" {
		// Callers that predate role resolution keep the old behaviour.
		mode = ModeActive
	}
	switch mode {
	case ModeOff:
		m.logger.Info("Oracle mode is off for this node's role — not starting")
		return nil
	case ModeStandby:
		// A standby activates from boot.key (or an in-memory identity when it
		// is locked); it needs no root.key and starts no signing engine.
		m.logger.Info("Oracle starting in standby mode (read-only failover ledger)")
	case ModeActive:
		rootKeyPath, err := m.resolveActiveRootKey()
		if err != nil {
			m.logger.Info("No valid root.key found — Oracle will not activate", zap.Error(err))
			return nil
		}
		m.config.RootKeyPath = rootKeyPath
	default:
		m.logger.Warn("Unknown Oracle mode — not starting", zap.String("mode", mode))
		return nil
	}

	resolved, err := m.resolveBinaryPath()
	if err != nil {
		return fmt.Errorf("KNIRVORACLE binary not found: %w", err)
	}
	m.binaryPath = resolved

	preflightClient := &http.Client{Timeout: 3 * time.Second}
	if m.config.SocketPath != "" {
		preflightClient = m.client
	}
	if resp, err := preflightClient.Get(fmt.Sprintf("%s/health", m.baseURL)); err == nil {
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			m.logger.Info("Adopting existing healthy KNIRVORACLE process")
			m.running = true
			return nil
		}
	}

	m.logger.Info("Killing any stale KNIRVORACLE processes", zap.String("binary", m.binaryPath))
	if err := killStaleOracle(filepath.Join(getOracleAppDataDir(), "run")); err != nil {
		return err
	}

	if m.config.SocketPath != "" {
		if !waitForSocketFree(m.config.SocketPath, 5*time.Second) {
			m.logger.Warn("Socket still in use after kill — proceeding anyway")
		}
	}

	m.logger.Info("Starting KNIRVORACLE",
		zap.String("binary", m.binaryPath),
		zap.String("socket", m.config.SocketPath),
		zap.String("data_dir", m.config.DataPath))

	env := os.Environ()
	env = append(env,
		fmt.Sprintf("ORACLE_SOCKET_PATH=%s", m.config.SocketPath),
		fmt.Sprintf("ORACLE_DATA_DIR=%s", m.config.DataPath),
		fmt.Sprintf("ORACLE_ROOT_KEY_PATH=%s", m.config.RootKeyPath),
	)
	// Validator mode and activation mode are set on this child alone, from the
	// role resolution: no other process reads them and no key material is
	// involved.
	env = setEnvValue(env, "ORACLE_VALIDATOR_MODE", fmt.Sprintf("%t", m.config.Validator))
	env = setEnvValue(env, "ORACLE_MODE", mode)

	for k, v := range m.config.EnvOverrides {
		env = append(env, fmt.Sprintf("%s=%s", k, v))
	}

	m.cmd = exec.Command(m.binaryPath)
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
		return fmt.Errorf("failed to start KNIRVORACLE: %w", err)
	}

	if err := pidstop.RecordCmd(filepath.Join(getOracleAppDataDir(), "run"), oracleRecord, m.cmd); err != nil {
		m.logger.Warn("could not record the KNIRVORACLE pid", zap.Error(err))
	}
	m.logger.Info("KNIRVORACLE subprocess started", zap.Int("pid", m.cmd.Process.Pid))
	m.running = true
	m.logger.Info("KNIRVORACLE started successfully", zap.String("url", m.baseURL))

	go func(parentCtx context.Context) {
		if err := m.waitForHealth(parentCtx); err != nil {
			m.logger.Warn("KNIRVORACLE health check did not pass during startup window", zap.Error(err))
			return
		}
		m.logger.Info("KNIRVORACLE health check passed", zap.String("url", m.baseURL))
	}(ctx)

	return nil
}

func (m *Manager) resolveActiveRootKey() (string, error) {
	rootKeyPath, err := ResolveAndValidateRootKey(m.config.RootKeyPath)
	if err != nil {
		return "", err
	}

	m.logger.Info("Found valid root.key — Oracle will activate", zap.String("path", rootKeyPath))
	return rootKeyPath, nil
}

// setEnvValue replaces any inherited value for key so execve sees exactly one.
func setEnvValue(env []string, key, value string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env)+1)
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			continue
		}
		out = append(out, entry)
	}
	return append(out, prefix+value)
}

func (m *Manager) resolveBinaryPath() (string, error) {
	var candidates []string

	if envPath := os.Getenv("KNIRV_ORACLE_BINARY_PATH"); envPath != "" {
		candidates = append(candidates, envPath)
	}

	if extractedPath, err := ExtractEmbeddedBinary(""); err == nil {
		candidates = append(candidates, extractedPath)
	} else {
		m.logger.Debug("Failed to extract embedded KNIRVORACLE binary", zap.Error(err))
	}

	if exe, err := os.Executable(); err == nil {
		exeDir := filepath.Dir(exe)
		candidates = append(candidates,
			filepath.Join(exeDir, "knirvoracle"),
			filepath.Join(exeDir, "bin", "knirvoracle"),
			filepath.Join(exeDir, "..", "bin", "knirvoracle"),
		)
	}

	embeddedDir := filepath.Join(getOracleAppDataDir(), "bin")
	candidates = append(candidates,
		filepath.Join(embeddedDir, "knirvoracle"),
		filepath.Join(embeddedDir, "..", "bin", "knirvoracle"),
	)

	candidates = append(candidates, m.binaryPath)

	dir, _ := os.Getwd()
	candidates = append(candidates,
		filepath.Join(dir, "bin", "knirvoracle"),
		filepath.Join(dir, "..", "bin", "knirvoracle"),
		filepath.Join(filepath.Dir(m.binaryPath), "bin", "knirvoracle"),
	)

	for _, p := range candidates {
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}

	return "", fmt.Errorf("knirvoracle binary not found in any candidate location")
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
			return fmt.Errorf("timeout waiting for KNIRVORACLE health check")
		case <-ticker.C:
			resp, err := m.client.Get(healthURL)
			if err == nil {
				resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					m.logger.Debug("KNIRVORACLE health check passed")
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
		m.running = false
		return nil
	}

	m.logger.Info("Stopping KNIRVORACLE")

	if err := m.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		m.logger.Warn("Failed to send SIGTERM, forcing kill", zap.Error(err))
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
			m.logger.Info("KNIRVORACLE stopped", zap.Error(err))
		} else {
			m.logger.Info("KNIRVORACLE stopped gracefully")
		}
		return nil
	case <-time.After(m.config.StopTimeout):
		m.logger.Warn("Timeout waiting for graceful shutdown, forcing kill")
		killProcessGroup(m.cmd.Process.Pid)
		// Wait for the reap goroutine to finish so the zombie does not
		// linger.  After SIGKILL the child should die nearly instantly.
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

func (m *Manager) GetClient() *Client {
	return &Client{
		baseURL: m.baseURL,
		client:  m.client,
	}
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
