package main

// Reads and writes go through a running models daemon. The daemon holds its own evidence
// index handle (pkg/models indexHolder) and is the index's writer for its lifetime. While a
// daemon is reachable on its socket, the CLI sends its reads and writes to the daemon's
// routes instead of opening the index itself. Without a daemon, the CLI opens the directory:
// writes take the directory's writer lock, reads open read-only when another process writes.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"syscall"
	"time"

	"knirvmodels/pkg/evidence"
	"knirvmodels/pkg/models"
)

const (
	defaultDaemonSocket = "/var/run/knirvmodels.sock"
	daemonHasherPrefix  = "/models/hasher"
	// daemonPrivilege is sent as the X-KNIRV-Privilege header the daemon's write routes
	// require (models.PrivilegeHeader). The daemon's socket permissions are the boundary
	// for this header, as they are for every route on that socket.
	daemonPrivilege = "operator"
	// maxDaemonResponse bounds one response read from the daemon.
	maxDaemonResponse = 64 << 20
)

// daemonSocket is the socket the CLI talks to: -socket, else KNIRV_MODELS_SOCKET, else
// the daemon's default socket.
func daemonSocket(flagValue string) string {
	if v := strings.TrimSpace(flagValue); v != "" {
		return v
	}
	if v := strings.TrimSpace(os.Getenv("KNIRV_MODELS_SOCKET")); v != "" {
		return v
	}
	return defaultDaemonSocket
}

// daemonRunning reports whether a models daemon accepts connections on sock.
// No socket file (ENOENT) or a socket file with no listener (ECONNREFUSED) means no
// daemon, and the caller may open the index directly. Any other failure means a daemon
// may be there but cannot be reached, so the caller must refuse: opening the index
// directly could go behind a running daemon's back.
func daemonRunning(sock string) (bool, error) {
	c, err := net.DialTimeout("unix", sock, 2*time.Second)
	if err == nil {
		c.Close()
		return true, nil
	}
	if errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED) {
		return false, nil
	}
	return false, fmt.Errorf("a models daemon may be running at %s but cannot be reached (%v): refusing to open the index directly", sock, err)
}

// daemonClient calls the daemon over its unix socket.
type daemonClient struct {
	hc *http.Client
}

func newDaemonClient(sock string) *daemonClient {
	return &daemonClient{hc: &http.Client{
		Timeout: 10 * time.Minute,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sock)
			},
		},
	}}
}

// call sends one request and returns the response body.
func (c *daemonClient) call(method, path string, body any) ([]byte, error) {
	return c.do(method, path, body, nil)
}

// do sends one request with optional extra headers and returns the response body. Non-2xx
// responses become errors carrying the daemon's {"error": ...} text.
func (c *daemonClient) do(method, path string, body any, headers map[string]string) ([]byte, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, "http://models"+path, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set(models.PrivilegeHeader, daemonPrivilege)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		if v != "" {
			req.Header.Set(k, v)
		}
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("models daemon %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxDaemonResponse))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		var e struct {
			Error string `json:"error"`
		}
		msg := strings.TrimSpace(string(data))
		if json.Unmarshal(data, &e) == nil && e.Error != "" {
			msg = e.Error
		}
		return nil, fmt.Errorf("models daemon %s %s: %s: %s", method, path, resp.Status, msg)
	}
	return data, nil
}

// ingestThroughDaemon sends one batch to POST /index/ingest.
func ingestThroughDaemon(c *daemonClient, b evidence.Batch) (evidence.BatchResult, error) {
	var res evidence.BatchResult
	data, err := c.call(http.MethodPost, daemonHasherPrefix+"/index/ingest", models.IngestRequest{Tier: b.Tier, Tenant: b.Tenant, Docs: b.Docs})
	if err != nil {
		return res, err
	}
	return res, json.Unmarshal(data, &res)
}

// indexVersionFromDaemon reads the daemon's current index version.
func indexVersionFromDaemon(c *daemonClient) (string, error) {
	data, err := c.call(http.MethodGet, daemonHasherPrefix+"/index/status", nil)
	if err != nil {
		return "", err
	}
	var st evidence.Status
	if err := json.Unmarshal(data, &st); err != nil {
		return "", err
	}
	return st.Version, nil
}

// statusThroughDaemon returns GET /index/status as the daemon wrote it.
func statusThroughDaemon(c *daemonClient) ([]byte, error) {
	return c.call(http.MethodGet, daemonHasherPrefix+"/index/status", nil)
}

// searchThroughDaemon sends one claim to POST /index/search and returns the result JSON.
// The tenant goes in the tenant header, as the daemon reads it.
func searchThroughDaemon(c *daemonClient, claim evidence.Claim, k int, tenant string) ([]byte, error) {
	body := struct {
		evidence.Claim
		K int `json:"k"`
	}{Claim: claim, K: k}
	return c.do(http.MethodPost, daemonHasherPrefix+"/index/search", body, map[string]string{models.TenantHeader: tenant})
}

// verifyThroughDaemon runs GET /index/verify: the snapshots checked and the corrupt ones.
func verifyThroughDaemon(c *daemonClient) (int, []string, error) {
	data, err := c.call(http.MethodGet, daemonHasherPrefix+"/index/verify", nil)
	if err != nil {
		return 0, nil, err
	}
	var v struct {
		Checked int      `json:"checked"`
		Corrupt []string `json:"corrupt"`
	}
	if err := json.Unmarshal(data, &v); err != nil {
		return 0, nil, err
	}
	return v.Checked, v.Corrupt, nil
}

// flagSet reports whether the user passed -name on the command line.
func flagSet(fs *flag.FlagSet, name string) bool {
	set := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == name {
			set = true
		}
	})
	return set
}

// refuseIndexFlagWithDaemon is the error for -index given while a daemon serves its own index.
func refuseIndexFlagWithDaemon(sock string) error {
	return fmt.Errorf("a models daemon is running at %s and serves its own index: drop -index so the request goes through it, or stop the daemon first", sock)
}
