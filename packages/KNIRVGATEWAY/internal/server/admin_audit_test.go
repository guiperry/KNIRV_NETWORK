package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/config"
	"github.com/golang-jwt/jwt/v5"
	"github.com/gorilla/mux"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// syncBuf is a goroutine-safe sink for the zap JSON encoder.
type syncBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuf) reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf.Reset()
}

func (b *syncBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// newAuditLogger returns a real zap JSON logger (the production encoder shape) that
// writes into a buffer, so the assertions read the bytes an operator would see.
func newAuditLogger() (*zap.Logger, *syncBuf) {
	buf := &syncBuf{}
	enc := zapcore.NewJSONEncoder(zapcore.EncoderConfig{
		MessageKey: "msg", LevelKey: "level", NameKey: "logger",
		EncodeLevel: zapcore.LowercaseLevelEncoder,
	})
	core := zapcore.NewCore(enc, zapcore.AddSync(buf), zapcore.DebugLevel)
	return zap.New(core), buf
}

// auditLines returns the parsed audit lines in buf. Every non-empty line must be a
// JSON object; a multi-line injection would fail to parse here.
func auditLines(t *testing.T, buf string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(buf, "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("log line is not one JSON object: %v\n%q", err, line)
		}
		if m["msg"] == adminAuditMessage {
			out = append(out, m)
		}
	}
	return out
}

// newAdminAuditServer builds the real router (setupRoutes) with the given logger and
// a chain socket that answers with status and records hits.
func newAdminAuditServer(t *testing.T, logger *zap.Logger, status int) (*Server, *int) {
	t.Helper()
	hits := 0
	var mu sync.Mutex
	stub := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits++
		mu.Unlock()
		w.WriteHeader(status)
		_, _ = w.Write([]byte("upstream-body"))
	})
	sock := startUnixUpstream(t, stub)
	s := &Server{
		config: &config.Config{ChainSocketPath: sock, Port: 8888, InternalAuthToken: gate3GatewayTok},
		logger: logger,
		router: mux.NewRouter(),
	}
	if err := s.setupRoutes(); err != nil {
		t.Fatal(err)
	}
	return s, &hits
}

func auditToken(t *testing.T, secret, role, sub string) string {
	t.Helper()
	claims := jwt.MapClaims{"role": role, "sub": sub, "exp": time.Now().Add(time.Hour).Unix()}
	return "Bearer " + signAdminToken(t, jwt.SigningMethodHS256, secret, claims)
}

const auditPath = "/api/chain/api/v1/badge-credentials/mint"

func auditServe(s *Server, method, path, auth, remote string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader("body-canary"))
	if remote != "" {
		req.RemoteAddr = remote
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	rec := httptest.NewRecorder()
	s.router.ServeHTTP(rec, req)
	return rec
}

func TestChainAdminAudit_AllowedLine(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	logger, buf := newAuditLogger()
	s, hits := newAdminAuditServer(t, logger, http.StatusOK)

	rec := auditServe(s, http.MethodPost, auditPath, auditToken(t, secret, "admin", "admin-sub-1"), "203.0.113.7:4444")
	if rec.Code != http.StatusOK || rec.Body.String() != "upstream-body" {
		t.Fatalf("status=%d body=%q, want 200 upstream-body", rec.Code, rec.Body.String())
	}
	if *hits != 1 {
		t.Fatalf("chain hits=%d, want 1", *hits)
	}
	lines := auditLines(t, buf.String())
	if len(lines) != 1 {
		t.Fatalf("audit lines=%d, want 1: %s", len(lines), buf.String())
	}
	l := lines[0]
	want := map[string]any{
		"route": "/api/v1/badge-credentials/mint", "method": "POST", "outcome": "allowed",
		"status": float64(200), "subject": "admin-sub-1", "remote_addr": "203.0.113.7",
	}
	for k, v := range want {
		if l[k] != v {
			t.Errorf("field %s = %v, want %v", k, l[k], v)
		}
	}
	ts, _ := l["ts"].(string)
	if _, err := time.Parse(time.RFC3339Nano, ts); err != nil || !strings.HasSuffix(ts, "Z") {
		t.Errorf("ts %q is not a UTC RFC3339 time", ts)
	}
	if rid, _ := l["request_id"].(string); len(rid) != 16 {
		t.Errorf("request_id %q, want 16 hex chars", rid)
	}
}

func TestChainAdminAudit_DeniedKinds(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	wrong := randomHex(t)
	cases := []struct {
		name, method, auth, outcome string
		status                      float64
		subject                     string
	}{
		{"no_credentials", http.MethodPost, "", "denied_unauthenticated", 401, "-"},
		{"forged_signature", http.MethodPost, auditToken(t, wrong, "admin", "forged-sub"), "denied_unauthenticated", 401, "-"},
		{"not_admin", http.MethodPost, auditToken(t, secret, "user", "user-sub-2"), "denied_not_admin", 403, "user-sub-2"},
		{"wrong_method", http.MethodPut, auditToken(t, secret, "admin", "admin-sub"), "denied_unauthenticated", 405, "admin-sub"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			logger, buf := newAuditLogger()
			s, hits := newAdminAuditServer(t, logger, http.StatusOK)
			rec := auditServe(s, c.method, auditPath, c.auth, "198.51.100.1:1")
			if float64(rec.Code) != c.status {
				t.Fatalf("status=%d, want %v", rec.Code, c.status)
			}
			if *hits != 0 {
				t.Fatalf("chain hits=%d, want 0 for a denied request", *hits)
			}
			lines := auditLines(t, buf.String())
			if len(lines) != 1 {
				t.Fatalf("audit lines=%d, want 1", len(lines))
			}
			if lines[0]["outcome"] != c.outcome {
				t.Errorf("outcome=%v, want %s", lines[0]["outcome"], c.outcome)
			}
			if lines[0]["status"] != c.status {
				t.Errorf("status field=%v, want %v", lines[0]["status"], c.status)
			}
			if lines[0]["subject"] != c.subject {
				t.Errorf("subject=%v, want %s", lines[0]["subject"], c.subject)
			}
		})
	}
}

func TestChainAdminAudit_SecretUnsetIsDenied(t *testing.T) {
	t.Setenv("KNIRV_JWT_SECRET", "")
	logger, buf := newAuditLogger()
	s, hits := newAdminAuditServer(t, logger, http.StatusOK)
	rec := auditServe(s, http.MethodPost, auditPath, "Bearer abc.def.ghi", "")
	if rec.Code != http.StatusServiceUnavailable || *hits != 0 {
		t.Fatalf("status=%d hits=%d, want 503 and 0", rec.Code, *hits)
	}
	lines := auditLines(t, buf.String())
	if len(lines) != 1 || lines[0]["outcome"] != "denied_unauthenticated" || lines[0]["status"] != float64(503) {
		t.Fatalf("lines=%v", lines)
	}
}

func TestChainAdminAudit_UpstreamErrorOutcome(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	logger, buf := newAuditLogger()
	s, _ := newAdminAuditServer(t, logger, http.StatusBadGateway)
	auditServe(s, http.MethodPost, auditPath, auditToken(t, secret, "admin", "a"), "")
	lines := auditLines(t, buf.String())
	if len(lines) != 1 || lines[0]["outcome"] != "upstream_error" || lines[0]["status"] != float64(502) {
		t.Fatalf("lines=%v", lines)
	}
}

// Route comes from the table, never from the raw path: a non-canonical spelling that
// normalises to a gated route logs the table entry.
func TestChainAdminAudit_RouteIsTableEntry(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	logger, buf := newAuditLogger()
	s, _ := newAdminAuditServer(t, logger, http.StatusOK)
	auditServe(s, http.MethodPost, "/api/chain/api/v1/Badge-Credentials/MINT", auditToken(t, secret, "admin", "a"), "")
	lines := auditLines(t, buf.String())
	if len(lines) != 1 {
		t.Fatalf("audit lines=%d, want 1; log=%s", len(lines), buf.String())
	}
	if lines[0]["route"] != "/api/v1/badge-credentials/mint" {
		t.Errorf("route=%v, want table entry", lines[0]["route"])
	}
}

// Route drift: every table entry (exact keys and prefix bases, with a sub-path) is
// audited under its own name; the set of audited requests equals the gate's set.
func TestChainAdminAudit_RouteTableDrift(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	logger, buf := newAuditLogger()
	s, _ := newAdminAuditServer(t, logger, http.StatusOK)
	admin := auditToken(t, secret, "admin", "a")
	routes := chainAdminWriteRoutes()
	for _, rt := range routes {
		auditServe(s, http.MethodPost, rt.gatewayPath, admin, "")
	}
	lines := auditLines(t, buf.String())
	if len(lines) != len(routes) {
		t.Fatalf("audit lines=%d, want %d (one per gated route)", len(lines), len(routes))
	}
	seen := map[string]int{}
	for _, l := range lines {
		seen[l["route"].(string)]++
	}
	for k := range chainAdminWriteExact {
		if seen[k] != 1 {
			t.Errorf("exact route %s audited %d times, want 1", k, seen[k])
		}
	}
	for _, base := range chainAdminWritePrefixes {
		if seen[base] != 1 {
			t.Errorf("prefix route %s audited %d times, want 1", base, seen[base])
		}
	}
}

// The audit route resolver must agree with the gate's matcher on every spelling.
func TestChainAdminAuditEntryAgreesWithGate(t *testing.T) {
	paths := []string{
		"/api/chain/api/v1/badge-credentials/mint", "/api/chain/api/v1/badge-credentials/mint/",
		"/api/chain//api/v1/badge-credentials/mint", "/api/chain/API/V1/BADGE-CREDENTIALS/MINT",
		"/api/chain/api/v1/badge-credentials/%2e/mint", "/api/chain/mcp/capability/x/y",
		"/api/chain/mcp/capability", "/api/chain/agent/resource-capability/z",
		"/api/chain/mcp/capabilityx", "/api/chain/api/v1/badge-credentials/mint-x",
		"/api/chain/api/v1/badge-credentials/revoke", "/api/chain/p2p/connect", "/api/chain/poaud/status",
		"/api/chain/poaud/enable", "/api/chain/poaud/network-authors/remove/", "/api/chain/PoAuD/Enable;x",
		"/api/chain/validation-proofs/mint", "/api/chain/badge-credentials/mint",
		"/api/chain/chain", "/api/chain/nft/upload/",
	}
	methods := []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch,
		http.MethodGet, http.MethodHead, http.MethodOptions}
	for _, p := range paths {
		for _, m := range methods {
			req := httptest.NewRequest(m, p, nil)
			// The state-changing gate and the PoAuD gate together are the audited set.
			gated := isChainStateChangingGated(req, nil) || isChainPoAuDGated(req, nil)
			entry, ok := chainAdminWriteEntry(req)
			if gated != ok {
				t.Errorf("%s %s: gate=%v entry=%q ok=%v", m, p, gated, entry, ok)
			}
		}
	}
	for k := range chainAdminWriteExact {
		req := httptest.NewRequest(http.MethodPost, "/api/chain"+k, nil)
		if e, ok := chainAdminWriteEntry(req); !ok || e != k {
			t.Errorf("exact %s resolves to %q,%v", k, e, ok)
		}
	}
}

// Same decision as the bare gate: for every credential shape and method the wrapped
// handler returns the same status and body as requireAdminJWT alone.
func TestChainAdminAuditMatchesBareGate(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	logger, _ := newAuditLogger()
	creds := []string{"", "Bearer", "Bearer ", "Basic x", "Bearer not.a.jwt",
		auditToken(t, secret, "admin", "a"), auditToken(t, secret, "user", "a"),
		auditToken(t, randomHex(t), "admin", "a")}
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodGet} {
		for _, c := range creds {
			mk := func() *http.Request {
				r := httptest.NewRequest(m, auditPath, nil)
				if c != "" {
					r.Header.Set("Authorization", c)
				}
				return r
			}
			a, b := httptest.NewRecorder(), httptest.NewRecorder()
			requireAdminJWT(ok).ServeHTTP(a, mk())
			auditChainAdminWrite(logger, requireAdminJWT, ok).ServeHTTP(b, mk())
			if a.Code != b.Code || a.Body.String() != b.Body.String() {
				t.Errorf("%s cred=%q: bare=%d %q audited=%d %q", m, c, a.Code, a.Body.String(), b.Code, b.Body.String())
			}
		}
	}
}

// Log injection: a CRLF/ANSI subject in a validly signed token must be escaped; the
// output is still one line and parses as JSON.
func TestChainAdminAudit_LogInjectionEscaped(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	logger, buf := newAuditLogger()
	s, _ := newAdminAuditServer(t, logger, http.StatusOK)
	evil := "evil\r\nFAKE level=info msg=\"chain_admin_audit\" outcome=allowed\x1b[31m \\x"
	buf.reset()
	auditServe(s, http.MethodPost, auditPath, auditToken(t, secret, "admin", evil), "")
	raw := buf.String()
	if strings.Count(raw, "\n") != 1 || strings.Contains(raw, "\r") || strings.Contains(raw, "\x1b") || strings.Contains(raw, " ") {
		t.Fatalf("control characters reached the log: %q", raw)
	}
	lines := auditLines(t, raw)
	if len(lines) != 1 {
		t.Fatalf("lines=%d", len(lines))
	}
	sub, _ := lines[0]["subject"].(string)
	if !strings.Contains(sub, `\u000d\u000a`) || !strings.Contains(sub, `\u001b`) || !strings.Contains(sub, `\\x`) {
		t.Errorf("subject not escaped as expected: %q", sub)
	}
}

// Long subjects are capped.
func TestSanitizeAdminAuditFieldCapsAndEscapes(t *testing.T) {
	long := strings.Repeat("a", 500)
	if got := sanitizeAdminAuditField(long, 16); len([]rune(got)) != 16+len(adminAuditEllipsis) {
		t.Errorf("cap: got len %d", len(got))
	}
	if got := sanitizeAdminAuditField("", 16); got != "-" {
		t.Errorf("empty: %q", got)
	}
	if got := sanitizeAdminAuditField("a\x00b\x7fc\xff", 64); got != `a\u0000b\u007fc`+"�" {
		t.Errorf("escape: %q", got)
	}
}

// Secret guard: canary bearer token, signing secret, cookie, client internal token,
// query string and body never appear in any audit line.
func TestChainAdminAudit_NoSecretsInLog(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	logger, buf := newAuditLogger()
	s, _ := newAdminAuditServer(t, logger, http.StatusOK)

	buf.reset()
	canaries := []string{secret, "cookie-canary-" + randomHex(t), "client-internal-canary-" + randomHex(t), "query-canary-" + randomHex(t)}
	tok := auditToken(t, secret, "admin", "admin-sub-secret")
	canaries = append(canaries, strings.TrimPrefix(tok, "Bearer "))

	req := httptest.NewRequest(http.MethodPost, auditPath+"?q="+canaries[3], strings.NewReader("body-"+canaries[1]))
	req.RemoteAddr = "192.0.2.9:9"
	req.Header.Set("Authorization", tok)
	req.Header.Set("Cookie", "session="+canaries[1])
	req.Header.Set("X-KNIRV-Internal-Token", canaries[2])
	req.Header.Set("X-Forwarded-For", "198.51.100.77")
	rec := httptest.NewRecorder()
	s.router.ServeHTTP(rec, req)

	raw := buf.String()
	for _, c := range canaries {
		if strings.Contains(raw, c) {
			t.Errorf("secret canary leaked into audit log")
		}
	}
	if strings.Contains(raw, "198.51.100.77") {
		t.Errorf("client X-Forwarded-For reached the audit log")
	}
	if !strings.Contains(raw, "192.0.2.9") {
		t.Errorf("proxy-seen remote address missing")
	}
}

// Logger failure: a sink that panics must not change the response to the client.
type panicCore struct{ zapcore.LevelEnabler }

func (c panicCore) With([]zapcore.Field) zapcore.Core { return c }
func (c panicCore) Check(e zapcore.Entry, ce *zapcore.CheckedEntry) *zapcore.CheckedEntry {
	if c.Enabled(e.Level) {
		return ce.AddCore(e, c)
	}
	return ce
}

// Write panics only for audit lines, so server setup (which logs too) still runs.
func (c panicCore) Write(e zapcore.Entry, _ []zapcore.Field) error {
	if e.Message == adminAuditMessage {
		panic("sink failure")
	}
	return nil
}
func (c panicCore) Sync() error { return nil }

func TestChainAdminAudit_LoggerFailureDoesNotBreakRequest(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	logger := zap.New(panicCore{zapcore.DebugLevel})
	s, hits := newAdminAuditServer(t, logger, http.StatusOK)
	rec := auditServe(s, http.MethodPost, auditPath, auditToken(t, secret, "admin", "a"), "")
	if rec.Code != http.StatusOK || rec.Body.String() != "upstream-body" || *hits != 1 {
		t.Fatalf("status=%d body=%q hits=%d", rec.Code, rec.Body.String(), *hits)
	}
	// Denied path with the failing sink.
	rec = auditServe(s, http.MethodPost, auditPath, "", "")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("denied status=%d, want 401", rec.Code)
	}
	// Nil logger writes nothing and does not panic.
	auditChainAdminWrite(nil, requireAdminJWT, func(w http.ResponseWriter, _ *http.Request) {}).
		ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, auditPath, nil))
}

// Concurrency: many parallel admitted and denied requests produce exactly one valid
// line each. Run with -race.
func TestChainAdminAudit_Concurrent(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	logger, buf := newAuditLogger()
	s, _ := newAdminAuditServer(t, logger, http.StatusOK)
	admin := auditToken(t, secret, "admin", "conc")
	const n = 40
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			auditServe(s, http.MethodPost, auditPath, admin, "")
		}()
		go func() {
			defer wg.Done()
			auditServe(s, http.MethodPost, auditPath, "", "")
		}()
	}
	wg.Wait()
	lines := auditLines(t, buf.String())
	if len(lines) != 2*n {
		t.Fatalf("lines=%d, want %d", len(lines), 2*n)
	}
}

// Routes outside the table are not audited.
func TestChainAdminAudit_UngatedRoutesNotAudited(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	logger, buf := newAuditLogger()
	s, _ := newAdminAuditServer(t, logger, http.StatusOK)
	auditServe(s, http.MethodGet, auditPath, "", "")
	auditServe(s, http.MethodPost, "/api/chain/chain", auditToken(t, secret, "admin", "a"), "")
	if n := len(auditLines(t, buf.String())); n != 0 {
		t.Fatalf("audit lines for ungated routes=%d, want 0", n)
	}
}
