package knirvchain

// T-813 item 3 (T-656 launcher wiring): KNIRVCLIENT starts KNIRVCHAIN as a
// managed, non-interactive, loopback-only child with a per-launch internal token,
// and reads its sync state (chain_id, height, peer_count) from /health.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// ChainServiceName is the name the service manager registers KNIRVCHAIN under.
const ChainServiceName = "knirvchain"

// internalTokenEnv is the env var KNIRVCHAIN's Client-role write routes check
// (route_peer_auth.go). Without it they fail closed.
const internalTokenEnv = "KNIRV_INTERNAL_AUTH_TOKEN"

// LaunchConfig describes one KNIRVCHAIN launch.
type LaunchConfig struct {
	// Binary is the path to the knirvchain executable.
	Binary string
	// DataDir is the chain's data directory (created by the manager).
	DataDir string
	// Port is the loopback HTTP port the chain binds.
	Port int
	// ChainID is the chain id to run. Empty lets KNIRVCHAIN use its config.
	ChainID string
	// Token is the per-launch internal token. Empty means a new one is generated.
	Token string
}

// NewLaunchToken returns a fresh 256-bit random token, hex encoded. The launcher
// makes one per launch; it is never written to disk.
func NewLaunchToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("knirvchain: launch token: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// ChainLaunchSpec is the plain spec the service manager (knirv-installer
// internal/services) turns into its Service. It is kept free of that import
// because this package is a separate Go module (Agentic_Engine).
type ChainLaunchSpec struct {
	Name           string
	Command        string
	Args           []string
	Env            []string
	Ports          []int
	DataDir        string
	HealthURL      string
	HealthInterval time.Duration
	HealthTimeout  time.Duration
	MaxRestarts    int
}

// Validate reports the first problem that would make the launch spec unrunnable.
// It mirrors services.Service.Validate in the service manager.
func (s ChainLaunchSpec) Validate() error {
	if s.Name == "" {
		return errors.New("knirvchain: launch spec name is empty")
	}
	if s.Command == "" {
		return fmt.Errorf("knirvchain: service %q: command is empty", s.Name)
	}
	for _, p := range s.Ports {
		if p <= 0 || p > 65535 {
			return fmt.Errorf("knirvchain: service %q: invalid port %d", s.Name, p)
		}
	}
	if s.MaxRestarts < 0 {
		return fmt.Errorf("knirvchain: service %q: negative MaxRestarts", s.Name)
	}
	return nil
}

// BuildChainService turns a LaunchConfig into the launch spec the manager runs.
// It binds loopback only (KNIRV_CHAIN_BIND=127.0.0.1, no non-loopback override),
// runs non-interactively as a client-only node, and sets the per-launch internal
// token. Health is probed on /health.
func BuildChainService(cfg LaunchConfig) (ChainLaunchSpec, error) {
	if strings.TrimSpace(cfg.Binary) == "" {
		return ChainLaunchSpec{}, errors.New("knirvchain: binary path is empty")
	}
	if cfg.Port < 1 || cfg.Port > 65535 {
		return ChainLaunchSpec{}, fmt.Errorf("knirvchain: port %d out of range 1-65535", cfg.Port)
	}
	if strings.TrimSpace(cfg.DataDir) == "" {
		return ChainLaunchSpec{}, errors.New("knirvchain: data dir is empty")
	}
	token := cfg.Token
	if token == "" {
		t, err := NewLaunchToken()
		if err != nil {
			return ChainLaunchSpec{}, err
		}
		token = t
	}
	port := strconv.Itoa(cfg.Port)
	env := []string{
		"KNIRV_CHAIN_BIND=127.0.0.1",
		"KNIRV_HTTP_PORT=" + port,
		"KNIRV_DATA_DIR=" + cfg.DataDir,
		internalTokenEnv + "=" + token,
	}
	if cfg.ChainID != "" {
		env = append(env, "KNIRV_CHAIN_ID="+cfg.ChainID)
	}
	return ChainLaunchSpec{
		Name:           ChainServiceName,
		Command:        cfg.Binary,
		Args:           []string{"--client-only", "--non-interactive", "--port", port},
		Env:            env,
		Ports:          []int{cfg.Port},
		DataDir:        filepath.Clean(cfg.DataDir),
		HealthURL:      "http://127.0.0.1:" + port + "/health",
		HealthInterval: 2 * time.Second,
		HealthTimeout:  2 * time.Second,
		MaxRestarts:    5,
	}, nil
}

// ChainStatus is the sync state shown in the launcher.
type ChainStatus struct {
	Status    string `json:"status"`
	ChainID   string `json:"chain_id"`
	Height    uint64 `json:"height"`
	PeerCount int    `json:"peer_count"`
}

// FetchChainStatus reads /health from a running KNIRVCHAIN on the loopback
// address and returns its sync state. baseURL is e.g. http://127.0.0.1:8080.
func FetchChainStatus(ctx context.Context, client *http.Client, baseURL string) (ChainStatus, error) {
	if client == nil {
		client = &http.Client{Timeout: 3 * time.Second}
	}
	u := strings.TrimRight(baseURL, "/") + "/health"
	if err := requireLoopbackURL(u); err != nil {
		return ChainStatus{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return ChainStatus{}, fmt.Errorf("knirvchain: health request: %w", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return ChainStatus{}, fmt.Errorf("knirvchain: health: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return ChainStatus{}, fmt.Errorf("knirvchain: health status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var st ChainStatus
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&st); err != nil {
		return ChainStatus{}, fmt.Errorf("knirvchain: health decode: %w", err)
	}
	return st, nil
}

// requireLoopbackURL refuses any health target that is not a loopback host, so
// the launcher never reads chain state from a remote address.
func requireLoopbackURL(raw string) error {
	host := raw
	if i := strings.Index(host, "://"); i >= 0 {
		host = host[i+3:]
	}
	if i := strings.IndexAny(host, "/?#"); i >= 0 {
		host = host[:i]
	}
	h, _, err := net.SplitHostPort(host)
	if err != nil {
		h = host
	}
	if h == "localhost" {
		return nil
	}
	if ip := net.ParseIP(h); ip != nil && ip.IsLoopback() {
		return nil
	}
	return fmt.Errorf("knirvchain: health target %q is not loopback", h)
}
