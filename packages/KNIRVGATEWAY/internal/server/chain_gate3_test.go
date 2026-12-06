package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/config"
	"github.com/gorilla/mux"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

// hdrStub records the method, path and internal-token header of every request
// the gateway forwards to the chain socket.
type hdrStub struct {
	mu     sync.Mutex
	hits   []string // "METHOD /path"
	tokens []string // X-KNIRV-Internal-Token values seen, one entry per hit
}

func (c *hdrStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	c.hits = append(c.hits, r.Method+" "+r.URL.Path)
	c.tokens = append(c.tokens, strings.Join(r.Header.Values("X-KNIRV-Internal-Token"), ","))
	c.mu.Unlock()
	w.WriteHeader(http.StatusOK)
}

func (c *hdrStub) reset() {
	c.mu.Lock()
	c.hits = nil
	c.tokens = nil
	c.mu.Unlock()
}

func (c *hdrStub) snapshot() ([]string, []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.hits...), append([]string(nil), c.tokens...)
}

// newGate3Server wires the real gateway routes to a header-recording chain stub,
// with the gateway's own internal token set to internalTok ("" = unset).
func newGate3Server(t *testing.T, internalTok string) (*httptest.Server, *hdrStub) {
	t.Helper()
	stub := &hdrStub{}
	sock := startUnixUpstream(t, stub)
	s := testServer(&config.Config{ChainSocketPath: sock, Port: 8888, InternalAuthToken: internalTok})
	ts := httptest.NewServer(s.router)
	t.Cleanup(ts.Close)
	return ts, stub
}

// doGate3Request sends a request with optional Authorization and a client-supplied
// X-KNIRV-Internal-Token (which the gateway must strip and never trust).
func doGate3Request(t *testing.T, ts *httptest.Server, method, path, auth, clientTok string) int {
	t.Helper()
	req, err := http.NewRequest(method, ts.URL+path, strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	if clientTok != "" {
		req.Header.Set("X-KNIRV-Internal-Token", clientTok)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

const gate3GatewayTok = "gw-internal-token-7f3a"

// Token injection: admin requests reach the chain with exactly one internal token,
// the gateway's own; a client-supplied token is replaced, not forwarded.
func TestChainGate3_TokenInjectedOnlyAfterAdmin(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	ts, stub := newGate3Server(t, gate3GatewayTok)

	for _, p := range gatedPoAuDPaths {
		t.Run("admin_"+p, func(t *testing.T) {
			stub.reset()
			auth := chainGateToken(t, secret, "admin")
			if code := doGate3Request(t, ts, http.MethodPost, p, auth, "client-evil-token"); code != http.StatusOK {
				t.Fatalf("status = %d, want 200", code)
			}
			hits, toks := stub.snapshot()
			if len(hits) != 1 {
				t.Fatalf("chain hits = %v, want exactly one", hits)
			}
			if toks[0] != gate3GatewayTok {
				t.Fatalf("chain saw internal token %q, want gateway token only", toks[0])
			}
		})
	}
}

// No credential or wrong role: refused before injection, so the chain never sees a token.
func TestChainGate3_NoTokenInjectedForRejected(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	ts, stub := newGate3Server(t, gate3GatewayTok)

	for _, p := range gatedPoAuDPaths {
		stub.reset()
		if code := doGate3Request(t, ts, http.MethodPost, p, "", gate3GatewayTok); code != http.StatusUnauthorized {
			t.Errorf("%s no token: status = %d, want 401", p, code)
		}
		if code := doGate3Request(t, ts, http.MethodPost, p, chainGateToken(t, secret, "user"), ""); code != http.StatusForbidden {
			t.Errorf("%s non-admin: status = %d, want 403", p, code)
		}
		if hits, _ := stub.snapshot(); len(hits) != 0 {
			t.Errorf("%s: chain reached without admin: %v", p, hits)
		}
	}
}

// A client-supplied internal token is stripped on open routes too.
func TestChainGate3_ClientTokenStrippedOnOpenRoutes(t *testing.T) {
	t.Setenv("KNIRV_JWT_SECRET", randomHex(t))
	ts, stub := newGate3Server(t, gate3GatewayTok)

	for _, c := range []struct{ method, path string }{
		{http.MethodGet, "/api/chain/poaud/status"},
		{http.MethodGet, "/api/chain/poaud/network-authors"},
		{http.MethodPost, "/api/chain/transaction"},
	} {
		stub.reset()
		if code := doGate3Request(t, ts, c.method, c.path, "", "client-evil-token"); code != http.StatusOK {
			t.Fatalf("%s %s: status = %d, want 200", c.method, c.path, code)
		}
		hits, toks := stub.snapshot()
		if len(hits) != 1 || toks[0] != "" {
			t.Fatalf("%s %s: chain saw token %q (hits %v), want no token", c.method, c.path, toks, hits)
		}
	}
}

// Unset gateway token: admin requests are still proxied, but no token header is added.
func TestChainGate3_UnsetGatewayTokenForwardsWithoutHeader(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	ts, stub := newGate3Server(t, "")

	stub.reset()
	auth := chainGateToken(t, secret, "admin")
	if code := doGate3Request(t, ts, http.MethodPost, "/api/chain/poaud/enable", auth, "client-evil-token"); code != http.StatusOK {
		t.Fatalf("status = %d, want 200", code)
	}
	hits, toks := stub.snapshot()
	if len(hits) != 1 || hits[0] != "POST /poaud/enable" || toks[0] != "" {
		t.Fatalf("chain saw hits %v tokens %q, want POST /poaud/enable with no token", hits, toks)
	}
}

// Event-bundle mint and the faucet are never proxied through /api/chain/, in any spelling.
var chainBlockedSpellings = []string{
	"/api/chain/api/v1/event-bundles/mint",
	"/api/chain/api/v1/event-bundles/mint/",
	"/api/chain/api/v1/event-bundles/%6Dint",
	"/api/chain/api/v1/event-bundles%2Fmint",
	"/api/chain//api/v1/event-bundles/mint",
	"/api/chain/./api/v1/event-bundles/mint",
	"/api/chain/x/../api/v1/event-bundles/mint",
	"/api/chain/API/V1/EVENT-BUNDLES/MINT",
	"/api/chain/test/faucet",
	"/api/chain/test/faucet/",
	"/api/chain/test/faucet%2F",
	"/api/chain/TEST/Faucet",
	"/api/chain/%74est/faucet",
	"/api/chain/./test/faucet",
}

func TestChainGate3_BlockedRoutes404NeverProxied(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	ts, stub := newGate3Server(t, gate3GatewayTok)
	admin := chainGateToken(t, secret, "admin")

	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodDelete} {
		for _, p := range chainBlockedSpellings {
			for _, auth := range []string{"", admin} {
				stub.reset()
				if code := doGate3Request(t, ts, method, p, auth, ""); code != http.StatusNotFound {
					t.Errorf("%s %s auth=%t: status = %d, want 404", method, p, auth != "", code)
				}
				if hits, _ := stub.snapshot(); len(hits) != 0 {
					t.Errorf("%s %s: chain reached: %v", method, p, hits)
				}
			}
		}
	}
}

// The dedicated session-authorised event-bundle route is unchanged: it is not
// a /api/chain/ path, so it is not 404-blocked and it still demands a session.
func TestChainGate3_DedicatedEventBundleRouteUnchanged(t *testing.T) {
	t.Setenv("KNIRV_JWT_SECRET", randomHex(t))
	ts, stub := newGate3Server(t, gate3GatewayTok)

	stub.reset()
	code := doGate3Request(t, ts, http.MethodPost, "/api/v1/event-bundles/mint", "", "")
	if code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401 (session required)", code)
	}
	if hits, _ := stub.snapshot(); len(hits) != 0 {
		t.Fatalf("chain reached without session: %v", hits)
	}
}

// Caller table: state-changing routes with no gateway caller are admin-gated.
// Each must answer 401 without a token, 403 for a non-admin, and reach the chain
// for an admin, with the prefix stripped.
var chainAdminWriteCases = []struct {
	method, path, want string
}{
	{http.MethodPost, "/api/chain/api/v1/validation-proofs/mint", "POST /api/v1/validation-proofs/mint"},
	{http.MethodPost, "/api/chain/api/v1/ulora-bundles/mint", "POST /api/v1/ulora-bundles/mint"},
	{http.MethodPost, "/api/chain/api/v1/badge-credentials/mint", "POST /api/v1/badge-credentials/mint"},
	{http.MethodPost, "/api/chain/api/v1/badge-credentials/revoke", "POST /api/v1/badge-credentials/revoke"},
	{http.MethodPost, "/api/chain/p2p/connect", "POST /p2p/connect"},
	{http.MethodPost, "/api/chain/mcp/capability/invoke", "POST /mcp/capability/invoke"},
	{http.MethodPost, "/api/chain/mcp/capability/prepare_registration", "POST /mcp/capability/prepare_registration"},
	{http.MethodPost, "/api/chain/nft/upload", "POST /nft/upload"},
	{http.MethodPost, "/api/chain/nft/attach-capability", "POST /nft/attach-capability"},
	{http.MethodPost, "/api/chain/agent/resource-capability/add", "POST /agent/resource-capability/add"},
	{http.MethodPost, "/api/chain/agent/capability/invoke", "POST /agent/capability/invoke"},
}

func TestChainGate3_StateChangingRoutesAdminGated(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	ts, stub := newGate3Server(t, gate3GatewayTok)

	for _, c := range chainAdminWriteCases {
		t.Run(c.want, func(t *testing.T) {
			stub.reset()
			if code := doGate3Request(t, ts, c.method, c.path, "", ""); code != http.StatusUnauthorized {
				t.Fatalf("no token: status = %d, want 401", code)
			}
			if code := doGate3Request(t, ts, c.method, c.path, chainGateToken(t, secret, "user"), ""); code != http.StatusForbidden {
				t.Fatalf("non-admin: status = %d, want 403", code)
			}
			if hits, _ := stub.snapshot(); len(hits) != 0 {
				t.Fatalf("chain reached without admin: %v", hits)
			}
			if code := doGate3Request(t, ts, c.method, c.path, chainGateToken(t, secret, "admin"), ""); code != http.StatusOK {
				t.Fatalf("admin: status = %d, want 200", code)
			}
			hits, toks := stub.snapshot()
			if len(hits) != 1 || hits[0] != c.want {
				t.Fatalf("chain saw %v, want [%s]", hits, c.want)
			}
			// Admin gate, then the gateway's own internal token: the chain's mint and
			// revoke routes require it, and the client's token is never forwarded.
			if toks[0] != gate3GatewayTok {
				t.Fatalf("chain saw internal token %q on admin route, want gateway token", toks[0])
			}
		})
	}
}

// doGate3RequestNoFollow is doGate3Request without following redirects, so a
// mux path-clean redirect is seen as the gateway's answer, not replayed as a GET.
func doGate3RequestNoFollow(t *testing.T, ts *httptest.Server, method, path string) int {
	t.Helper()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequest(method, ts.URL+path, strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// Spelling variants that normalise to a gated write route are gated too. Paths the
// mux cleans (// ./ ../) are answered with a redirect, which must not reach the chain.
func TestChainGate3_StateChangingSpellingsGated(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	ts, stub := newGate3Server(t, gate3GatewayTok)

	spellings := []string{
		"/api/chain/api/v1/validation-proofs/mint/",
		"/api/chain/api/v1/validation-proofs%2Fmint",
		"/api/chain//api/v1/validation-proofs/mint",
		"/api/chain/./api/v1/validation-proofs/mint",
		"/api/chain/x/../api/v1/validation-proofs/mint",
		"/api/chain/API/V1/VALIDATION-PROOFS/MINT",
		"/api/chain/api/v1/%76alidation-proofs/mint",
		"/api/chain/api/v1/validation-proofs/mint;x",
		"/api/chain/mcp/capability/invoke/",
		"/api/chain/MCP/Capability/Invoke",
		"/api/chain/mcp%2Fcapability%2Finvoke",
		"/api/chain/mcp/capability",
		"/api/chain/agent/resource-capability/x/../add",
	}
	for _, p := range spellings {
		for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
			stub.reset()
			code := doGate3RequestNoFollow(t, ts, method, p)
			switch code {
			case http.StatusUnauthorized, http.StatusMethodNotAllowed, http.StatusMovedPermanently, http.StatusPermanentRedirect:
			default:
				t.Errorf("%s %s no token: status = %d, want 401, 405 or a path-clean redirect", method, p, code)
			}
			if hits, _ := stub.snapshot(); len(hits) != 0 {
				t.Errorf("%s %s: chain reached without admin: %v", method, p, hits)
			}
		}
	}
}

// Reads on the same families stay open: the arena reads capabilities through the gateway.
func TestChainGate3_ReadsOpen(t *testing.T) {
	t.Setenv("KNIRV_JWT_SECRET", randomHex(t))
	ts, stub := newGate3Server(t, gate3GatewayTok)

	cases := []struct{ path, want string }{
		{"/api/chain/mcp/capability/list", "GET /mcp/capability/list"},
		{"/api/chain/mcp/capability/get", "GET /mcp/capability/get"},
		{"/api/chain/poaud/network-authors/", "GET /poaud/network-authors/"},
	}
	for _, c := range cases {
		stub.reset()
		if code := doGate3Request(t, ts, http.MethodGet, c.path, "", ""); code != http.StatusOK {
			t.Fatalf("GET %s: status = %d, want 200", c.path, code)
		}
		if hits, _ := stub.snapshot(); len(hits) != 1 || hits[0] != c.want {
			t.Fatalf("GET %s: chain saw %v, want [%s]", c.path, hits, c.want)
		}
	}
}

// Peer and other chain routes stay proxied without credentials.
func TestChainGate3_PeerAndOtherRoutesUnchanged(t *testing.T) {
	t.Setenv("KNIRV_JWT_SECRET", randomHex(t))
	ts, stub := newGate3Server(t, gate3GatewayTok)

	cases := []struct{ method, path, want string }{
		{http.MethodPost, "/api/chain/transaction", "POST /transaction"},
		{http.MethodPost, "/api/chain/block", "POST /block"},
		{http.MethodGet, "/api/chain/txn_pool", "GET /txn_pool"},
	}
	for _, c := range cases {
		stub.reset()
		if code := doGate3Request(t, ts, c.method, c.path, "", ""); code != http.StatusOK {
			t.Fatalf("%s %s: status = %d, want 200", c.method, c.path, code)
		}
		if hits, _ := stub.snapshot(); len(hits) != 1 || hits[0] != c.want {
			t.Fatalf("%s %s: chain saw %v, want [%s]", c.method, c.path, hits, c.want)
		}
	}
}

// gate3PresenceStub records, per forwarded request, whether the X-KNIRV-Internal-Token
// header is present at all (not just whether its value is non-empty).
type gate3PresenceStub struct {
	mu      sync.Mutex
	hits    []string // "METHOD /path"
	present []bool
}

func (c *gate3PresenceStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	_, ok := r.Header[http.CanonicalHeaderKey("X-KNIRV-Internal-Token")]
	c.hits = append(c.hits, r.Method+" "+r.URL.Path)
	c.present = append(c.present, ok)
	c.mu.Unlock()
	w.WriteHeader(http.StatusOK)
}

func (c *gate3PresenceStub) snapshot() ([]string, []bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.hits...), append([]bool(nil), c.present...)
}

// Gateway token unset: the internal-token header is absent on forwarded requests,
// never sent as an empty value, even when the client supplies its own token.
func TestChainGate3_UnsetGatewayTokenHeaderAbsent(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	stub := &gate3PresenceStub{}
	sock := startUnixUpstream(t, stub)
	s := testServer(&config.Config{ChainSocketPath: sock, Port: 8888, InternalAuthToken: ""})
	ts := httptest.NewServer(s.router)
	t.Cleanup(ts.Close)

	cases := []struct {
		method, path, auth string
	}{
		{http.MethodPost, "/api/chain/poaud/enable", chainGateToken(t, secret, "admin")},
		{http.MethodPost, "/api/chain/api/v1/validation-proofs/mint", chainGateToken(t, secret, "admin")},
		{http.MethodPost, "/api/chain/validation-proofs/mint", chainGateToken(t, secret, "admin")},
		{http.MethodGet, "/api/chain/poaud/status", ""},
		{http.MethodPost, "/api/chain/transaction", ""},
	}
	for _, c := range cases {
		stub.hits, stub.present = nil, nil
		if code := doGate3Request(t, ts, c.method, c.path, c.auth, "client-evil-token"); code != http.StatusOK {
			t.Fatalf("%s %s: status = %d, want 200", c.method, c.path, code)
		}
		hits, present := stub.snapshot()
		if len(hits) != 1 {
			t.Fatalf("%s %s: chain hits = %v, want exactly one", c.method, c.path, hits)
		}
		if present[0] {
			t.Errorf("%s %s: X-KNIRV-Internal-Token header present with no gateway token set; want absent", c.method, c.path)
		}
	}
}

// Gateway token unset: exactly one WARN is logged at router setup, and it is the
// only WARN about the internal token.
func TestChainGate3_UnsetGatewayTokenWarnsOnce(t *testing.T) {
	core, logs := observer.New(zapcore.WarnLevel)
	cfg := &config.Config{ChainSocketPath: "/nonexistent.sock", Port: 8888, InternalAuthToken: ""}
	s := &Server{config: cfg, logger: zap.New(core), router: mux.NewRouter()}
	s.setupRoutes()

	var n int
	for _, e := range logs.All() {
		if e.Level == zapcore.WarnLevel && strings.Contains(e.Message, "KNIRV_INTERNAL_AUTH_TOKEN is unset") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("internal-token WARN count = %d, want exactly 1", n)
	}
}

// OPTIONS preflight on every gated state-changing route is not gated: it is answered
// without a credential and reaches the chain/CORS layer with a 200.
func TestChainGate3_OptionsPreflightOnGatedRoutesNotGated(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	ts, stub := newGate3Server(t, gate3GatewayTok)

	for _, c := range chainAdminWriteCases {
		t.Run("OPTIONS "+c.path, func(t *testing.T) {
			stub.reset()
			req, err := http.NewRequest(http.MethodOptions, ts.URL+c.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Origin", "https://arena.knirv.com")
			req.Header.Set("Access-Control-Request-Method", c.method)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("OPTIONS %s: status = %d, want 200 (preflight must not be admin-gated)", c.path, resp.StatusCode)
			}
		})
	}
}
