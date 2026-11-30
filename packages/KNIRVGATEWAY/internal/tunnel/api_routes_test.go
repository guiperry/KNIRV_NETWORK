package tunnel

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/mux"
	"go.uber.org/zap"
)

type stubTunnelSessionAuthorizer struct {
	userID        string
	token         string
	rotatedToken  string
	exchangeCalls int
	exchangeErr   error
}

func (a *stubTunnelSessionAuthorizer) Authorize(_ context.Context, authorization string) (string, error) {
	credential, err := tunnelBearerCredential(authorization)
	if err != nil {
		return "", err
	}
	if credential != a.token && credential != a.rotatedToken {
		return "", errors.New("invalid session")
	}
	return a.userID, nil
}

func (a *stubTunnelSessionAuthorizer) Exchange(_ context.Context, authorization string) (string, time.Time, error) {
	a.exchangeCalls++
	if a.exchangeErr != nil {
		return "", time.Time{}, a.exchangeErr
	}
	if _, err := tunnelBearerCredential(authorization); err != nil {
		return "", time.Time{}, err
	}
	return a.rotatedToken, time.Now().Add(time.Hour), nil
}

func newTunnelAPITestServer(t *testing.T, authorizer TunnelSessionAuthorizer, isAdmin func(*http.Request) bool) (*httptest.Server, *RegistryManager) {
	t.Helper()
	logger := zap.NewNop()
	registry := NewRegistryManager(logger)
	handler := NewHandler(registry, nil, &Config{
		HTTPAPIPort:         13000,
		ControlListenerPort: 13003,
		PublicRelayPort:     13004,
		STUNPort:            13005,
		ServerPublicHost:    "gw.test",
		BackendSocketPath:   "",
	}, logger)
	router := mux.NewRouter()
	handler.RegisterAPIRoutes(router, APIDeps{
		SessionAuthorizer: authorizer,
		IsAdmin:           isAdmin,
		Now:               func() time.Time { return time.Unix(1700000000, 0) },
	})
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)
	return server, registry
}

func tunnelAPIRequest(t *testing.T, method, url, authorization, body string) (int, []byte) {
	t.Helper()
	request, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	if authorization != "" {
		request.Header.Set("Authorization", authorization)
	}
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	defer response.Body.Close()
	bodyBytes, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	return response.StatusCode, bodyBytes
}

func tunnelAdminOnly(r *http.Request) bool {
	return strings.TrimSpace(r.Header.Get("Authorization")) == "Bearer admin"
}

func TestTunnelAPIRegisterRequiresEnrolledSession(t *testing.T) {
	authorizer := &stubTunnelSessionAuthorizer{userID: "dev-1", token: "session-token", rotatedToken: "rotated-token"}
	server, registry := newTunnelAPITestServer(t, authorizer, tunnelAdminOnly)

	status, body := tunnelAPIRequest(t, http.MethodPost, server.URL+"/api/tunnel/register", "", `{"devId":"dev-1"}`)
	if status != http.StatusUnauthorized {
		t.Fatalf("anonymous register status = %d, want 401; body=%s", status, body)
	}

	status, body = tunnelAPIRequest(t, http.MethodPost, server.URL+"/api/tunnel/register", "Bearer session-token", `{"devId":"dev-1","peerId":"dev-1","chainId":"chain-1","nodeType":"dev","internalIP":"10.0.0.7","internalP2PPort":30303}`)
	if status != http.StatusOK {
		t.Fatalf("enrolled register status = %d, want 200; body=%s", status, body)
	}
	var response map[string]any
	if err := json.Unmarshal(body, &response); err != nil {
		t.Fatalf("decode register response: %v", err)
	}
	if response["session_id"] != "dev-1" {
		t.Errorf("session_id = %v, want dev-1", response["session_id"])
	}
	if response["control_hint"] != "tcp://gw.test:13003" {
		t.Errorf("control_hint = %v, want tcp://gw.test:13003", response["control_hint"])
	}
	if response["relay_token"] != "" {
		t.Errorf("relay_token = %v, want empty", response["relay_token"])
	}

	node := registry.GetNodeByPeerId("dev-1")
	if node == nil {
		t.Fatal("registered node is missing")
	}
	if !node.IsTunneled {
		t.Error("registered node IsTunneled = false, want true")
	}

	status, body = tunnelAPIRequest(t, http.MethodGet, server.URL+"/api/tunnel/nodes", "Bearer admin", "")
	if status != http.StatusOK {
		t.Fatalf("admin nodes status = %d, want 200; body=%s", status, body)
	}
	var nodes []map[string]any
	if err := json.Unmarshal(body, &nodes); err != nil {
		t.Fatalf("decode nodes response: %v", err)
	}
	if len(nodes) != 1 || nodes[0]["devId"] != "dev-1" {
		t.Errorf("nodes = %v, want one dev-1 node", nodes)
	}
}

func TestTunnelAPIRejectsSessionSubjectMismatch(t *testing.T) {
	authorizer := &stubTunnelSessionAuthorizer{userID: "dev-1", token: "session-token", rotatedToken: "rotated-token"}
	server, _ := newTunnelAPITestServer(t, authorizer, tunnelAdminOnly)

	status, body := tunnelAPIRequest(t, http.MethodPost, server.URL+"/api/tunnel/register", "Bearer session-token", `{"devId":"dev-2","internalIP":"10.0.0.8","internalP2PPort":30303}`)
	if status != http.StatusForbidden {
		t.Fatalf("mismatched register status = %d, want 403; body=%s", status, body)
	}

	status, body = tunnelAPIRequest(t, http.MethodPost, server.URL+"/api/tunnel/register", "Bearer wrong-token", `{"devId":"dev-1","internalIP":"10.0.0.7","internalP2PPort":30303}`)
	if status != http.StatusUnauthorized {
		t.Fatalf("invalid session register status = %d, want 401; body=%s", status, body)
	}

	status, body = tunnelAPIRequest(t, http.MethodPost, server.URL+"/api/tunnel/token/exchange", "Bearer session-token", `{"devId":"dev-2","token":"session-token"}`)
	if status != http.StatusForbidden {
		t.Fatalf("mismatched exchange status = %d, want 403; body=%s", status, body)
	}
}

func TestTunnelAPIRateLimitsRegisterPerSubject(t *testing.T) {
	authorizer := &stubTunnelSessionAuthorizer{userID: "dev-rate", token: "session-token", rotatedToken: "rotated-token"}
	server, _ := newTunnelAPITestServer(t, authorizer, tunnelAdminOnly)

	for i := 0; i < 5; i++ {
		status, body := tunnelAPIRequest(t, http.MethodPost, server.URL+"/api/tunnel/register", "Bearer session-token", `{"devId":"dev-rate","internalIP":"10.0.0.9","internalP2PPort":30303}`)
		if status != http.StatusOK {
			t.Fatalf("request %d status = %d, want 200; body=%s", i+1, status, body)
		}
	}
	status, body := tunnelAPIRequest(t, http.MethodPost, server.URL+"/api/tunnel/register", "Bearer session-token", `{"devId":"dev-rate","internalIP":"10.0.0.9","internalP2PPort":30303}`)
	if status != http.StatusTooManyRequests {
		t.Fatalf("rate-limited register status = %d, want 429; body=%s", status, body)
	}
}

func TestTunnelAPITokenExchangeReturnsRotatedControlToken(t *testing.T) {
	authorizer := &stubTunnelSessionAuthorizer{userID: "dev-1", token: "session-token", rotatedToken: "rotated-token"}
	server, _ := newTunnelAPITestServer(t, authorizer, tunnelAdminOnly)

	status, body := tunnelAPIRequest(t, http.MethodPost, server.URL+"/api/tunnel/token/exchange", "Bearer session-token", `{"devId":"dev-1","token":"session-token"}`)
	if status != http.StatusOK {
		t.Fatalf("exchange status = %d, want 200; body=%s", status, body)
	}
	var response map[string]any
	if err := json.Unmarshal(body, &response); err != nil {
		t.Fatalf("decode exchange response: %v", err)
	}
	if response["session_id"] != "dev-1" {
		t.Errorf("session_id = %v, want dev-1", response["session_id"])
	}
	if response["control_token"] != "rotated-token" {
		t.Errorf("control_token = %v, want rotated-token", response["control_token"])
	}
	if response["expires_at"] == "" {
		t.Error("expires_at missing")
	}
	if authorizer.exchangeCalls != 1 {
		t.Errorf("exchangeCalls = %d, want 1", authorizer.exchangeCalls)
	}
}

func TestTunnelAPIAdminRoutesAndCatchAll(t *testing.T) {
	authorizer := &stubTunnelSessionAuthorizer{userID: "dev-1", token: "session-token", rotatedToken: "rotated-token"}
	server, _ := newTunnelAPITestServer(t, authorizer, tunnelAdminOnly)

	status, body := tunnelAPIRequest(t, http.MethodGet, server.URL+"/api/tunnel/status", "", "")
	if status != http.StatusUnauthorized {
		t.Fatalf("anonymous status route = %d, want 401; body=%s", status, body)
	}

	status, body = tunnelAPIRequest(t, http.MethodGet, server.URL+"/api/tunnel/status", "Bearer admin", "")
	if status != http.StatusOK {
		t.Fatalf("admin status route = %d, want 200; body=%s", status, body)
	}
	var statusResponse map[string]any
	if err := json.Unmarshal(body, &statusResponse); err != nil {
		t.Fatalf("decode status response: %v", err)
	}
	if statusResponse["status"] != "online" || statusResponse["connections"] == nil || statusResponse["uptime"] == nil || statusResponse["memoryStats"] == nil {
		t.Errorf("status response missing semantic fields: %v", statusResponse)
	}

	status, body = tunnelAPIRequest(t, http.MethodPost, server.URL+"/api/tunnel/status", "Bearer admin", "")
	if status != http.StatusMethodNotAllowed {
		t.Fatalf("wrong method status = %d, want 405; body=%s", status, body)
	}

	status, body = tunnelAPIRequest(t, http.MethodGet, server.URL+"/api/tunnel/unknown", "Bearer admin", "")
	if status != http.StatusNotFound {
		t.Fatalf("unknown route status = %d, want 404; body=%s", status, body)
	}
}

func TestBackendSessionAuthorizerReadsBackendResponses(t *testing.T) {
	socketPath := filepath.Join(t.TempDir(), "backend.sock")
	listener, err := net.Listen("unix", socketPath)
	if err != nil {
		t.Fatalf("listen unix socket: %v", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/auth/me", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer session-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"user_id":"dev-1"}`))
	})
	mux.HandleFunc("/api/auth/refresh", func(w http.ResponseWriter, r *http.Request) {
		var request map[string]string
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request["token"] != "session-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"token":"rotated-token","expires_at":"2026-01-01T00:00:00Z"}`))
	})
	server := &http.Server{Handler: mux}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })

	authorizer := &BackendSessionAuthorizer{client: &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socketPath)
		},
	}}}

	userID, err := authorizer.Authorize(context.Background(), "Bearer session-token")
	if err != nil {
		t.Fatalf("Authorize: %v", err)
	}
	if userID != "dev-1" {
		t.Errorf("Authorize userID = %q, want dev-1", userID)
	}

	token, expiresAt, err := authorizer.Exchange(context.Background(), "Bearer session-token")
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	if token != "rotated-token" {
		t.Errorf("Exchange token = %q, want rotated-token", token)
	}
	if expiresAt.IsZero() {
		t.Error("Exchange expiresAt is zero")
	}
}

func TestTunnelAPIFailsClosedWithoutSessionAuthorizer(t *testing.T) {
	server, _ := newTunnelAPITestServer(t, nil, tunnelAdminOnly)
	status, body := tunnelAPIRequest(t, http.MethodPost, server.URL+"/api/tunnel/register", "Bearer session-token", `{"devId":"dev-1","internalIP":"10.0.0.7","internalP2PPort":30303}`)
	if status != http.StatusUnauthorized && status != http.StatusServiceUnavailable {
		t.Fatalf("unconfigured authorizer status = %d, want 401 or 503; body=%s", status, body)
	}
}
