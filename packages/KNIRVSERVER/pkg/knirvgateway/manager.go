package knirvgateway

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/pidstop"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"go.uber.org/zap"
)

// gatewaySystemAppDataDir is the system data dir used when KNIRV_APP_DATA_DIR is unset.
// It is a variable so tests can point it at a temp dir instead of the real system path.
var gatewaySystemAppDataDir = "/var/lib/knirvserver"

// gatewayAppDataDirNoCreate resolves the app data dir without touching the filesystem.
// NewManager uses it so that constructing a Manager never creates directories; Start,
// which runs the processes, is where the directory is created (getGatewayAppDataDir).
func gatewayAppDataDirNoCreate() string {
	if explicit := os.Getenv("KNIRV_APP_DATA_DIR"); explicit != "" {
		return explicit
	}
	return gatewaySystemAppDataDir
}

func getGatewayAppDataDir() string {
	if explicit := os.Getenv("KNIRV_APP_DATA_DIR"); explicit != "" {
		return explicit
	}
	if err := os.MkdirAll(gatewaySystemAppDataDir, 0755); err == nil {
		return gatewaySystemAppDataDir
	}
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, ".local", "share", "knirvserver")
	}
	return filepath.Join(os.TempDir(), "knirvserver", "data")
}

// killStaleGateway sends SIGTERM (then SIGKILL after 2 s) to any running
// processes whose executable matches the given binary name. This prevents
// port-conflict crashes when the parent process was previously killed
// without triggering the normal Stop() path.
// gatewayRecord is the pidstop record name of the KNIRVGATEWAY child this manager started.
const gatewayRecord = "knirvgateway"

// killStaleGateway stops the KNIRVGATEWAY recorded in runDir by an earlier supervisor
// that died without stopping it. Only that recorded pid is signalled, and only while it
// is still the process the record names. No process is matched by name.
func killStaleGateway(runDir string) error {
	if runDir == "" {
		return nil
	}
	// No pid file: nothing was recorded, so there is nothing to refuse (StopRecorded returns NotRecorded on a missing file before its platform gate).
	if _, serr := os.Lstat(filepath.Join(runDir, gatewayRecord+".pid")); os.IsNotExist(serr) {
		return nil
	}
	outcome, err := pidstop.StopNamed(runDir, gatewayRecord)
	if outcome == pidstop.Refused {
		return fmt.Errorf("stale KNIRVGATEWAY record cannot be stopped; not starting a second instance: %w", err)
	}
	if err != nil {
		log.Printf("KNIRVGATEWAY: stale pid record not usable: %v", err)
	}
	return nil
}

// waitForPortFree blocks until the given TCP port is no longer occupied or
// the deadline is reached. Returns true if the port is free.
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

// releaseTCPPort terminates any listener currently owning port. KNIRVGATEWAY is
// the public ingress for the node, so the supervisor must make the configured
// port available before spawning the child instead of accepting a different one.
func releaseTCPPort(port int, logger *zap.Logger) {
	if port <= 0 || waitForPortFree(port, 200*time.Millisecond) {
		return
	}
	// A listener on this port is not a child this supervisor started, so it is never
	// signalled (the former fuser/lsof kill by port is removed). The start continues,
	// and the child's bind failure is reported by the health check.
	logger.Warn("KNIRVGATEWAY port is held by a process this supervisor did not start; not signalled",
		zap.Int("port", port))
}

// withEnvOverrides returns a child environment with each override replacing
// the inherited value. execve permits duplicate environment keys, but lookup
// order for duplicates is platform/runtime-dependent. That matters here:
// backend_server supplies the key-derived CHAIN_NODE_ROLE and Cloudflare
// credentials as overrides, while KNIRVSERVER may already have values for
// those names in its own environment. Leaving both entries can make the
// gateway see the stale value and reject tunnel ownership during startup.
func withEnvOverrides(env []string, overrides map[string]string) []string {
	if len(overrides) == 0 {
		return env
	}

	keys := make(map[string]struct{}, len(overrides))
	for key := range overrides {
		keys[key] = struct{}{}
	}

	filtered := make([]string, 0, len(env)+len(overrides))
	for _, entry := range env {
		key, _, ok := strings.Cut(entry, "=")
		if ok {
			if _, replaced := keys[key]; replaced {
				continue
			}
		}
		filtered = append(filtered, entry)
	}
	for key, value := range overrides {
		filtered = append(filtered, key+"="+value)
	}
	return filtered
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
	// modelsSocketDefaulted is true when NewManager filled in ModelsSocketPath, so Start can
	// re-derive it from the app data dir it actually creates.
	modelsSocketDefaulted bool
}

type ManagerConfig struct {
	BinaryPath             string
	Port                   int
	BackendAPIPort         int
	Ports                  *PortConfig
	DBPath                 string
	AuthSecret             string
	MinerAddress           string
	BackendSocketPath      string
	MonitorSocketPath      string
	AgentControlSocketPath string
	ChainSocketPath        string
	GraphSocketPath        string
	OracleSocketPath       string
	// EnrollSocketPath is the DEC-2 enrollment server's Unix socket; the gateway
	// proxies POST /enroll/{step} to it. Empty disables the enrollment route.
	EnrollSocketPath string
	// KnirvProofSocketPath serves KNIRVSERVER's native proof API (/api/v1/knirv/*)
	// and GitSocketPath its proof ledger (/git/*). The gateway proxies both public
	// routes to these sockets. Empty means the gateway answers 404 for that prefix.
	KnirvProofSocketPath string
	GitSocketPath        string
	// KnirvServerAppSocketPath serves KNIRVSERVER's full HTTP router on an internal
	// socket (its web app, /api/v1/system/*, /api/dve/, /tunnel, /ws). The gateway
	// forwards those public paths to it. Empty means they are not forwarded.
	KnirvServerAppSocketPath string
	ModelsSocketPath         string // KNIRVMODELS socket the gateway proxies; NewManager defaults it to <app>/sockets/knirvmodels.sock; empty adds no env entry
	StartTimeout             time.Duration
	StopTimeout              time.Duration
	ChainID                  string
	Stdout                   io.Writer
	Stderr                   io.Writer
	EnvOverrides             map[string]string // extra env vars (e.g. Cloudflare creds from root.key)
	// TunnelTokens are the Cloudflare tunnel tokens for the gateway. They are never placed in
	// the gateway's environment: the selected one is handed over in a 0600 file named by
	// TUNNEL_TOKEN_FILE (see tunnel_token_file.go).
	TunnelTokens TunnelTokenCandidates
}

type PortConfig struct {
	TurnUDP     int
	TurnTCP     int
	TurnAPI     int // unused: the TURN HTTP API is not a listener any more; /api/turn/* is served on the gateway port (port audit row 22)
	TunnelHTTP  int
	TunnelCtrl  int
	TunnelRelay int
	TunnelSTUN  int
}

type TurnServerStatus struct {
	Status       string    `json:"status"`
	Running      bool      `json:"running"`
	UDPPort      int       `json:"udp_port"`
	TCPPort      int       `json:"tcp_port"`
	Realm        string    `json:"realm"`
	SessionCount int64     `json:"session_count"`
	ActiveRelays int64     `json:"active_relays"`
	Uptime       string    `json:"uptime"`
	Timestamp    time.Time `json:"timestamp"`
}

type HealthStatus struct {
	Status     string                 `json:"status"`
	TurnServer bool                   `json:"turn_server"`
	Services   map[string]interface{} `json:"services"`
	Timestamp  time.Time              `json:"timestamp"`
}

func DefaultManagerConfig() *ManagerConfig {
	return &ManagerConfig{
		Port: 8080,
		Ports: &PortConfig{
			TurnUDP:     3478,
			TurnTCP:     3479,
			TurnAPI:     3476,
			TunnelHTTP:  13002,
			TunnelCtrl:  13003,
			TunnelRelay: 13004,
			TunnelSTUN:  13005,
		},
		StartTimeout: 30 * time.Second,
		StopTimeout:  10 * time.Second,
		ChainID:      "testnet",
	}
}

func NewManager(cfg *ManagerConfig, logger *zap.Logger) *Manager {
	if cfg.StartTimeout == 0 {
		cfg.StartTimeout = 30 * time.Second
	}
	if cfg.StopTimeout == 0 {
		cfg.StopTimeout = 10 * time.Second
	}
	modelsSocketDefaulted := false
	if cfg.ModelsSocketPath == "" {
		// Same resolution as knirvmodels.DefaultManagerConfig (KNIRV_APP_DATA_DIR, else
		// /var/lib/knirvserver), so the gateway proxies the socket the daemon listens on.
		// Resolved without creating the dir; Start re-resolves it when it creates the dir.
		cfg.ModelsSocketPath = filepath.Join(gatewayAppDataDirNoCreate(), "sockets", "knirvmodels.sock")
		modelsSocketDefaulted = true
	}

	port := cfg.Port
	if port == 0 {
		port = 8080
	}
	baseURL := fmt.Sprintf("http://localhost:%d", port)

	m := &Manager{
		config:                cfg,
		logger:                logger,
		baseURL:               baseURL,
		modelsSocketDefaulted: modelsSocketDefaulted,
		client: &http.Client{
			Timeout: 10 * time.Second,
		},
	}

	return m
}

// socketPathEnv returns the environment entries that point the gateway at each of its
// Unix sockets. Empty paths add no entry, so the gateway registers no route for them.
func socketPathEnv(c *ManagerConfig) []string {
	var env []string
	if c.BackendSocketPath != "" {
		env = append(env, fmt.Sprintf("BACKEND_SOCKET_PATH=%s", c.BackendSocketPath))
	}
	if c.MonitorSocketPath != "" {
		env = append(env, fmt.Sprintf("MONITOR_SOCKET_PATH=%s", c.MonitorSocketPath))
	}
	if c.AgentControlSocketPath != "" {
		env = append(env, fmt.Sprintf("AGENT_CONTROL_SOCKET_PATH=%s", c.AgentControlSocketPath))
	}
	if c.ChainSocketPath != "" {
		env = append(env, fmt.Sprintf("CHAIN_SOCKET_PATH=%s", c.ChainSocketPath))
	}
	if c.GraphSocketPath != "" {
		env = append(env, fmt.Sprintf("GRAPH_SOCKET_PATH=%s", c.GraphSocketPath))
	}
	if c.OracleSocketPath != "" {
		env = append(env, fmt.Sprintf("ORACLE_SOCKET_PATH=%s", c.OracleSocketPath))
	}
	if c.EnrollSocketPath != "" {
		env = append(env, fmt.Sprintf("ENROLL_SOCKET_PATH=%s", c.EnrollSocketPath))
	}
	if c.KnirvProofSocketPath != "" {
		env = append(env, fmt.Sprintf("KNIRVPROOF_SOCKET_PATH=%s", c.KnirvProofSocketPath))
	}
	if c.GitSocketPath != "" {
		env = append(env, fmt.Sprintf("GIT_SOCKET_PATH=%s", c.GitSocketPath))
	}
	if c.KnirvServerAppSocketPath != "" {
		env = append(env, fmt.Sprintf("KNIRVSERVER_APP_SOCKET_PATH=%s", c.KnirvServerAppSocketPath))
	}
	if c.ModelsSocketPath != "" {
		env = append(env, fmt.Sprintf("KNIRV_MODELS_SOCKET_PATH=%s", c.ModelsSocketPath))
	}
	return env
}

func (m *Manager) Start(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.running {
		m.logger.Info("KNIRVGATEWAY already running")
		return nil
	}

	if m.config.BinaryPath == "" {
		m.config.BinaryPath = "./knirvgateway"
	}

	// Resolve the binary path, trying several candidate locations.
	resolved, err := resolveBinaryPath(m.config.BinaryPath)
	if err != nil {
		return fmt.Errorf("KNIRVGATEWAY binary not found (tried %s and fallbacks): %w", m.config.BinaryPath, err)
	}
	m.config.BinaryPath = resolved

	// Start creates the app data dir (getGatewayAppDataDir), so a defaulted models socket is
	// re-derived here from that directory rather than from the non-creating NewManager default.
	if m.modelsSocketDefaulted {
		m.config.ModelsSocketPath = filepath.Join(getGatewayAppDataDir(), "sockets", "knirvmodels.sock")
	}

	// A healthy process already listening on this port is never adopted: it may
	// be a stale instance from a previous run (e.g. a prior -prod launch) that
	// was started with different CHAIN_NODE_ROLE / KNIRV_NETWORK_MODE / Cloudflare
	// credential env vars. Adopting it would silently keep that old configuration
	// active — including skipping Cloudflare Tunnel setup — regardless of what
	// the current run intends. It would also become unmanaged: Stop() below only
	// signals m.cmd, which is never set on the adopt path, so an adopted process
	// survives every future stop/restart cycle.
	//
	// Always kill any stale instance and spawn fresh so the new process reflects
	// this run's environment exactly.
	m.logger.Info("Killing any stale KNIRVGATEWAY processes", zap.String("binary", m.config.BinaryPath))
	if err := killStaleGateway(filepath.Join(getGatewayAppDataDir(), "run")); err != nil {
		return err
	}

	gatewayPort := m.config.Port
	if gatewayPort <= 0 {
		gatewayPort = 8080
	}
	releaseTCPPort(gatewayPort, m.logger)
	if !waitForPortFree(gatewayPort, 5*time.Second) {
		m.logger.Warn("KNIRVGATEWAY port still occupied after release attempt",
			zap.Int("port", gatewayPort))
	}

	// Wait for the tunnel control port to be released before spawning the new
	// binary. This closes the race window between kill and exec.
	ctrlPort := 13003
	if m.config.Ports != nil && m.config.Ports.TunnelCtrl != 0 {
		ctrlPort = m.config.Ports.TunnelCtrl
	}
	if !waitForPortFree(ctrlPort, 5*time.Second) {
		m.logger.Warn("Tunnel control port still occupied after kill — proceeding anyway",
			zap.Int("port", ctrlPort))
	}

	m.logger.Info("Starting KNIRVGATEWAY",
		zap.String("binary", m.config.BinaryPath),
		zap.Int("port", m.config.Port))

	env := os.Environ()
	// KNIRV_BACKEND_API_URL is no longer injected: nothing in KNIRVGATEWAY reads it, and
	// the stale 127.0.0.1:9081 default matched no backend listener (the backend API is cfg.API.Port).
	env = append(env,
		fmt.Sprintf("KNIRV_CHAIN_ID=%s", m.config.ChainID),
		"AUTO_OPEN_BROWSER=false",
		"TURN_SERVER_ENABLED=true",
		fmt.Sprintf("TURN_SERVER_UDP_PORT=%d", m.config.Ports.TurnUDP),
		fmt.Sprintf("TURN_SERVER_TCP_PORT=%d", m.config.Ports.TurnTCP),
		fmt.Sprintf("TURN_SERVER_AUTH_SECRET=%s", m.config.AuthSecret),
		"TURN_SERVER_REALM=knirvgateway.local",
		fmt.Sprintf("TURN_SERVER_MINER_ADDRESS=%s", m.config.MinerAddress),
		"TUNNEL_REGISTRY_ENABLED=true",
		fmt.Sprintf("TUNNEL_REGISTRY_HTTP_PORT=%d", m.config.Ports.TunnelHTTP),
		fmt.Sprintf("TUNNEL_REGISTRY_CONTROL_PORT=%d", m.config.Ports.TunnelCtrl),
		fmt.Sprintf("TUNNEL_REGISTRY_PUBLIC_RELAY_PORT=%d", m.config.Ports.TunnelRelay),
		fmt.Sprintf("TUNNEL_REGISTRY_STUN_PORT=%d", m.config.Ports.TunnelSTUN),
		fmt.Sprintf("DATABASE_PATH=%s", m.config.DBPath),
	)

	env = append(env, socketPathEnv(m.config)...)

	// Apply env overrides (e.g. Cloudflare credentials from root.key).
	// Replace inherited entries so the child cannot observe a stale role or
	// credential before the authoritative override.
	env = withEnvOverrides(env, m.config.EnvOverrides)

	// Tunnel tokens reach the gateway only as a 0600 file named by TUNNEL_TOKEN_FILE.
	// Remove a token file left by an earlier run first. There is no environment fallback:
	// when the file cannot be written the gateway starts without a tunnel token. The error
	// names paths and error kinds only, never a token.
	gatewayRunDir := filepath.Join(getGatewayAppDataDir(), "run")
	if err := removeTunnelTokenFiles(gatewayRunDir); err != nil {
		m.logger.Warn("could not remove a stale KNIRVGATEWAY tunnel token file", zap.Error(err))
	}
	// The decision is made by gatewayTokenEnv: fail closed when KNIRV_NETWORK_MODE is not set
	// and the gateway's working directory has .env files that may set the mode (dotEnvModeGate).
	// No token file is written then. Otherwise the mode is resolved as KNIRVGATEWAY resolves it
	// (gatewayNetworkMode).
	workDir, _ := os.Getwd()
	env, tokenNotice, dotEnvFound, tokenErr := gatewayTokenEnv(env, os.Getenv, workDir, m.config.TunnelTokens, gatewayRunDir)
	if len(dotEnvFound) > 0 {
		m.logger.Error("KNIRVGATEWAY starts without a tunnel token: the network mode is not set in this environment (KNIRV_NETWORK_MODE) and the gateway working directory has .env files that may set it; set KNIRV_NETWORK_MODE for the backend",
			zap.Strings("files", dotEnvFound))
	}
	if tokenNotice != "" {
		m.logger.Warn(tokenNotice)
	}
	if tokenErr != nil {
		m.logger.Error("KNIRVGATEWAY starts without a tunnel token: the token file could not be written; there is no environment fallback",
			zap.Error(tokenErr))
	}

	env = append(env, fmt.Sprintf("PORT=%d", gatewayPort))

	args := []string{}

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
		return fmt.Errorf("failed to start KNIRVGATEWAY: %w", err)
	}

	if err := pidstop.RecordCmd(filepath.Join(getGatewayAppDataDir(), "run"), gatewayRecord, m.cmd); err != nil {
		m.logger.Warn("could not record the KNIRVGATEWAY pid", zap.Error(err))
	}
	m.logger.Info("KNIRVGATEWAY subprocess started",
		zap.Int("pid", m.cmd.Process.Pid))

	if err := m.waitForHealth(ctx); err != nil {
		m.cmd.Process.Kill()
		return fmt.Errorf("health check failed: %w", err)
	}

	m.running = true
	m.logger.Info("KNIRVGATEWAY started successfully",
		zap.String("url", m.baseURL))

	return nil
}

// resolveBinaryPath returns the first path where the knirvgateway binary exists.
// Priority: KNIRV_GATEWAY_BINARY_PATH env var → configured path → standard fallbacks.
func resolveBinaryPath(configured string) (string, error) {
	var candidates []string

	// Highest priority: explicit env var set by the launcher (main.go).
	if envPath := os.Getenv("KNIRV_GATEWAY_BINARY_PATH"); envPath != "" {
		candidates = append(candidates, envPath)
	}

	if extractedPath, err := ExtractEmbeddedBinary(""); err == nil {
		candidates = append(candidates, extractedPath)
	}

	// Try executable directory first for embedded binaries
	if exe, err := os.Executable(); err == nil {
		exeDir := filepath.Dir(exe)
		candidates = append(candidates,
			filepath.Join(exeDir, "knirvgateway"),
			filepath.Join(exeDir, "bin", "knirvgateway"),
		)
	}

	// Embedded directory (extracted binaries)
	embeddedDir := filepath.Join(getGatewayAppDataDir(), "bin")
	candidates = append(candidates,
		filepath.Join(embeddedDir, "knirvgateway"),
		filepath.Join(embeddedDir, "..", "bin", "knirvgateway"),
	)

	candidates = append(candidates, configured)

	// Common fallback locations relative to the working directory.
	dir, _ := os.Getwd()
	candidates = append(candidates,
		filepath.Join(dir, "bin", "knirvgateway"),
		filepath.Join(dir, "..", "bin", "knirvgateway"),
		filepath.Join(filepath.Dir(configured), "bin", "knirvgateway"),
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
			return fmt.Errorf("timeout waiting for KNIRVGATEWAY health check")
		case <-ticker.C:
			resp, err := m.client.Get(healthURL)
			if err == nil {
				resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					m.logger.Debug("KNIRVGATEWAY health check passed")
					return nil
				}
			}
		}
	}
}

func (m *Manager) Stop(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	// The gateway reads its token file once at start, so the file is removed on every stop path.
	defer func() {
		if err := removeTunnelTokenFiles(filepath.Join(getGatewayAppDataDir(), "run")); err != nil {
			m.logger.Warn("could not remove the KNIRVGATEWAY tunnel token file", zap.Error(err))
		}
	}()

	if !m.running || m.cmd == nil || m.cmd.Process == nil {
		return nil
	}

	m.logger.Info("Stopping KNIRVGATEWAY")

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
			m.logger.Info("KNIRVGATEWAY stopped", zap.Error(err))
		} else {
			m.logger.Info("KNIRVGATEWAY stopped gracefully")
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

func (m *Manager) GetTurnStatus(ctx context.Context) (*TurnServerStatus, error) {
	url := fmt.Sprintf("%s/api/turn/status", m.baseURL)
	resp, err := m.client.Get(url)
	if err != nil {
		return nil, fmt.Errorf("failed to get TURN status: %w", err)
	}
	defer resp.Body.Close()

	var status TurnServerStatus
	if err := json.NewDecoder(resp.Body).Decode(&status); err != nil {
		return nil, fmt.Errorf("failed to decode TURN status: %w", err)
	}

	return &status, nil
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

func (m *Manager) GetPorts() *PortConfig {
	return m.config.Ports
}
