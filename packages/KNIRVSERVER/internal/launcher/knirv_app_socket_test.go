package launcher

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
)

// newAppSocketTestApp builds the real router (setupRoutes) inside a temp dir. HOME, XDG
// and KNIRV_APP_DATA_DIR point there, the validator key is a fixed dummy supplied through
// the env var, and the embedded SPA is an in-memory FS. No real key, .env or secret is
// read or written.
func newAppSocketTestApp(t *testing.T) (*ServerApp, string) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("XDG_DATA_HOME", filepath.Join(tmp, "xdg"))
	t.Setenv("KNIRV_APP_DATA_DIR", filepath.Join(tmp, "appdata"))
	dummyKey := make([]byte, 32)
	for i := range dummyKey {
		dummyKey[i] = 1
	}
	t.Setenv("KNIRV_PROOF_VALIDATOR_X25519_PRIVATE_KEY", base64.StdEncoding.EncodeToString(dummyKey))

	prevFiles := embeddedFiles
	embeddedFiles = fstest.MapFS{"frontend/out/index.html": {Data: []byte("<html>spa</html>")}}
	t.Cleanup(func() { embeddedFiles = prevFiles })

	// Unused TCP port for the gateway: any proxy to the gateway fails fast with 502.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gatewayPort := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	app := &ServerApp{
		config: &Config{
			BackendSocket:    filepath.Join(tmp, "sockets", "backend.sock"),
			GatewaySocket:    filepath.Join(tmp, "sockets", "gateway.sock"),
			GatewayPort:      gatewayPort,
			ProofStoreDir:    filepath.Join(tmp, "proof-protocol"),
			ProofLedgerDir:   filepath.Join(tmp, "proof-ledger"),
			ProofChainSocket: filepath.Join(tmp, "chain.sock"),
			NetworkMode:      "development",
		},
		router:            gin.New(),
		internalAuthToken: "test-internal-token",
	}
	if err := app.setupRoutes(); err != nil {
		t.Fatalf("setupRoutes: %v", err)
	}
	return app, tmp
}

// TestPublicTCPListenerAnswersOnlyHealthAndVersion runs the real router behind the public
// TCP handler. /health and /version answer, and every moved path answers 404.
func TestPublicTCPListenerAnswersOnlyHealthAndVersion(t *testing.T) {
	app, _ := newAppSocketTestApp(t)
	tcp := publicTCPHandler(app.router)

	for _, path := range []string{"/health", "/version"} {
		w := httptest.NewRecorder()
		tcp.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("TCP GET %s = %d, want 200", path, w.Code)
		}
	}

	moved := []string{
		"/", "/login", "/menu", "/_next/static/x.js", "/api/v1/system/info", "/api/v1/system/update",
		"/api/dve/projects", "/api/v1/knirv/validator-key", "/arena/", "/tunnel", "/tunnel/status",
		"/ws", "/ws/dve/d1/inner", "/git/proj.git/info/refs", "/explorer", "/network",
	}
	for _, path := range moved {
		w := httptest.NewRecorder()
		tcp.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusNotFound {
			t.Fatalf("TCP GET %s = %d, want 404", path, w.Code)
		}
		if strings.Contains(w.Body.String(), "spa") {
			t.Fatalf("TCP GET %s served the SPA", path)
		}
	}
	w := httptest.NewRecorder()
	tcp.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/health", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("TCP POST /health = %d, want 404", w.Code)
	}
}

// TestAppSocketServesMovedPaths checks that the internal app socket serves the full
// router (so KNIRVGATEWAY can forward to it) with mode 0600 and no TCP bind.
func TestAppSocketServesMovedPaths(t *testing.T) {
	app, tmp := newAppSocketTestApp(t)
	// Configure the launcher admin gate secret (read per request by jwtSigningSecret).
	gateSecret := testSecret(t)
	t.Setenv("KNIRV_JWT_SECRET", gateSecret)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	app.startKnirvRouteSockets(ctx)

	sock := app.knirvServerAppSocketPath()
	if sock != filepath.Join(tmp, "sockets", "knirvserver-app.sock") {
		t.Fatalf("app socket path = %q", sock)
	}
	waitForSocket(t, sock)

	fi, err := os.Stat(sock)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("app socket mode = %o, want 600", fi.Mode().Perm())
	}

	client := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", sock)
		}},
	}
	get := func(path string, headers map[string]string) (int, string) {
		req, _ := http.NewRequest(http.MethodGet, "http://knirvserver-app"+path, nil)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("GET %s over app socket: %v", path, err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}

	// /api/v1/system/info sits behind the launcher admin gate (Q276): it is 401 without
	// a valid admin token and 200 with one minted from the configured gate secret.
	if code, _ := get("/api/v1/system/info", nil); code != http.StatusUnauthorized {
		t.Fatalf("app socket /api/v1/system/info without token = %d, want 401", code)
	}
	adminTok := signGateToken(t, jwt.SigningMethodHS256, []byte(gateSecret), gateClaims("admin"))
	if code, _ := get("/api/v1/system/info", map[string]string{"Authorization": "Bearer " + adminTok}); code != http.StatusOK {
		t.Fatalf("app socket /api/v1/system/info with admin token = %d, want 200", code)
	}
	if code, body := get("/", nil); code != http.StatusOK || !strings.Contains(body, "spa") {
		t.Fatalf("app socket / = %d %q, want the SPA", code, body)
	}
	if code, _ := get("/git/proj.git/info/refs", nil); code != http.StatusNotFound {
		t.Fatalf("app socket /git/* = %d, want 404 (git lives on git.sock)", code)
	}
}

// TestForwardedRequestNeverLoopsBackToGateway checks the loop guard. A gateway-forwarded
// request with a gateway Referer is answered locally by the embedded SPA, while the same
// request without the forward marker is proxied to the gateway (502 with it down).
func TestForwardedRequestNeverLoopsBackToGateway(t *testing.T) {
	app, _ := newAppSocketTestApp(t)
	// A real server: the proxy to the gateway needs CloseNotify, which a recorder lacks.
	srv := httptest.NewServer(app.router)
	t.Cleanup(srv.Close)

	get := func(marker bool) (int, string) {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/_next/static/missing.js", nil)
		req.Header.Set("Referer", "http://gateway/gateway/page")
		if marker {
			req.Header.Set(knirvServerAppForwardHeader, "1")
		}
		resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, body := get(true); code != http.StatusOK || !strings.Contains(body, "spa") {
		t.Fatalf("forwarded asset = %d %q, want the local embedded SPA", code, body)
	}
	if code, _ := get(false); code != http.StatusBadGateway {
		t.Fatalf("direct asset with gateway referer = %d, want proxy to gateway (502 with it down)", code)
	}
}

// TestAppSocketPathEmptyWithoutBackendSocket checks that no app socket path is derived from
// an empty backend socket, so nothing is created in the working directory.
func TestAppSocketPathEmptyWithoutBackendSocket(t *testing.T) {
	app := &ServerApp{config: &Config{}}
	if got := app.knirvServerAppSocketPath(); got != "" {
		t.Fatalf("knirvServerAppSocketPath() = %q, want empty", got)
	}
}

func waitForSocket(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if fi, err := os.Stat(path); err == nil && fi.Mode()&os.ModeSocket != 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("socket %s never appeared", path)
}

// TestRealRouteBodiesMinimalUnauthenticated drives the real router (setupRoutes) behind the public
// TCP handler. An unauthenticated caller gets the minimal /health body and an empty /version body;
// the privileged bodies appear only with the internal token. Reverting either route is caught here.
func TestRealRouteBodiesMinimalUnauthenticated(t *testing.T) {
	app, _ := newAppSocketTestApp(t)
	app.internalAuthToken = healthRedactTestToken
	tcp := publicTCPHandler(app.router)

	get := func(method, target string, hdr map[string]string) (int, string) {
		t.Helper()
		req := httptest.NewRequest(method, target, nil)
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		tcp.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	keys := func(body string) map[string]any {
		t.Helper()
		var m map[string]any
		if err := json.Unmarshal([]byte(body), &m); err != nil {
			t.Fatalf("decode %q: %v", body, err)
		}
		return m
	}
	token := map[string]string{"X-KNIRV-Internal-Token": healthRedactTestToken}

	code, body := get(http.MethodGet, "/version", nil)
	if code != 200 || len(keys(body)) != 0 {
		t.Fatalf("real route unauth /version = %d %q, want 200 {}", code, body)
	}
	code, body = get(http.MethodGet, "/version", token)
	if code != 200 || keys(body)["git_commit"] == nil {
		t.Fatalf("real route privileged /version = %d %q, want build ids", code, body)
	}
	code, body = get(http.MethodGet, "/health", nil)
	if m := keys(body); code != 200 || len(m) != 1 || m["status"] == nil {
		t.Fatalf("real route unauth /health = %d %q, want status only", code, body)
	}
	code, body = get(http.MethodGet, "/health", token)
	if code != 200 || keys(body)["deep_checks"] == nil {
		t.Fatalf("real route privileged /health = %d %q, want full body", code, body)
	}
	for _, p := range []string{"/health/", "/healthz", "/version/", "/version.json", "/Version", "//version", "/health/..", "/api/v1/system/info"} {
		code, body := get(http.MethodGet, p, nil)
		if code == 200 || strings.Contains(body, "status") || strings.Contains(body, "version") || strings.Contains(body, "git_commit") {
			t.Fatalf("public TCP %q = %d %q, must not answer with a health/version body", p, code, body)
		}
	}
}
