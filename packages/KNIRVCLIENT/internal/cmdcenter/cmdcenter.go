// Package cmdcenter runs the Command Center backend as a client-managed
// service (spec C3.3). It writes the backend's ports.config, builds the
// service definition for internal/services, and waits for health.
//
// The backend is never started with --clean-db.
package cmdcenter

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"knirv-installer/internal/services"
)

// ServiceName is the name the client registers the backend under.
const ServiceName = "command-center"

// HealthPath is the backend health route (api/simple_server.go registers
// /health under the /api/v1 subrouter).
const HealthPath = "/api/v1/health"

// TokenEnv is the environment variable that carries the client token into the
// backend. The backend requires it on every request except the health route.
const TokenEnv = "KNIRV_CLIENT_TOKEN"

// ErrNoClientToken is returned when Service is asked to build a backend
// definition without a client token. The backend would otherwise start with
// no token gate, so the client refuses to start it (T-659 rev3).
var ErrNoClientToken = errors.New("command center: client token is empty; refusing to start backend")

// ErrNotEmbedded is returned when the client was built without the cmdembed
// tag, so there is no backend binary to extract.
var ErrNotEmbedded = errors.New("command center backend not embedded in this build")

// Args are the backend flags. --clean-db is deliberately absent.
func Args() []string {
	return []string{
		"--production",
		"--gui-port", fmt.Sprint(services.PortCommandBackendGUI),
	}
}

// PortsConfig returns the ports.config body the backend reads from its working
// directory. API_PORT and GUI_PORT are the fixed client ports; PLUGIN_PORT moves
// the plugin server off the hard-coded 8082 (KNIRVSERVER uses that port).
func PortsConfig() string {
	return fmt.Sprintf(
		"# Written by the KNIRV client. Do not edit by hand.\n"+
			"API_PORT=%d\n"+
			"GUI_PORT=%d\n"+
			"PLUGIN_PORT=%d\n",
		services.PortCommandBackendAPI,
		services.PortCommandBackendGUI,
		services.PortCommandPlugin,
	)
}

// WritePortsConfig writes ports.config into dir.
func WritePortsConfig(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("cmdcenter: create dir: %w", err)
	}
	path := filepath.Join(dir, "ports.config")
	if err := os.WriteFile(path, []byte(PortsConfig()), 0o644); err != nil {
		return fmt.Errorf("cmdcenter: write ports.config: %w", err)
	}
	return nil
}

// ExtractBinary writes the embedded backend bytes to dir/name with exec mode.
// The caller passes the bytes from the platform embed file.
func ExtractBinary(dir, name string, data []byte) (string, error) {
	if len(data) == 0 {
		return "", ErrNotEmbedded
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("cmdcenter: create dir: %w", err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, data, 0o755); err != nil {
		return "", fmt.Errorf("cmdcenter: extract backend: %w", err)
	}
	return path, nil
}

// NewToken returns a 32-byte random hex client token for one client run.
func NewToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("cmdcenter: token: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// Service builds the service definition. dataDir is the backend's working
// directory (holds ports.config and the database). token is the client token;
// an empty or whitespace-only token returns ErrNoClientToken, so the client
// never starts the backend without the token gate.
func Service(binPath, dataDir, token string) (services.Service, error) {
	if strings.TrimSpace(token) == "" {
		return services.Service{}, ErrNoClientToken
	}
	return services.Service{
		Name:    ServiceName,
		Command: binPath,
		Args:    Args(),
		Env:     []string{TokenEnv + "=" + token},
		Ports:   []int{services.PortCommandBackendAPI, services.PortCommandBackendGUI, services.PortCommandPlugin},
		DataDir: dataDir,
		Health: services.HealthCheck{
			URL:      fmt.Sprintf("http://127.0.0.1:%d%s", services.PortCommandBackendAPI, HealthPath),
			Interval: 500 * time.Millisecond,
			Timeout:  2 * time.Second,
		},
		Restart: services.RestartPolicy{
			MaxRestarts: 3,
			BackoffMin:  time.Second,
			BackoffMax:  10 * time.Second,
		},
	}, nil
}

// WaitHealthy polls url until it returns 200 or ctx ends. The token is sent as
// a bearer header so the probe works whether or not the route is exempt.
func WaitHealthy(ctx context.Context, url, token string, every time.Duration) error {
	if every <= 0 {
		every = 500 * time.Millisecond
	}
	client := &http.Client{Timeout: 2 * time.Second}
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return fmt.Errorf("cmdcenter: health request: %w", err)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if resp, err := client.Do(req); err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("cmdcenter: backend not healthy at %s: %w", url, ctx.Err())
		case <-ticker.C:
		}
	}
}

// OpenURL is the Command Center address on the front door (C3.5: served from /).
func OpenURL() string {
	return fmt.Sprintf("http://127.0.0.1:%d/", services.PortCommandCenter)
}
