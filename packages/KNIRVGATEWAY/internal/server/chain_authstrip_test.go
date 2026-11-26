package server

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/config"
)

// credHit is what one upstream received for the credential-bearing headers.
// has records PRESENCE per header: an empty-valued header is present with value
// "", an absent header is not present. The value fields are for messages only.
type credHit struct {
	auth, cookie, proxyAuth, internal, peerAuth string
	has                                         map[string]bool
}

// credStub records the credential headers of every request an upstream socket gets.
type credStub struct {
	mu   sync.Mutex
	hits []credHit
}

func (c *credStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	has := map[string]bool{}
	for _, k := range []string{"Authorization", "Cookie", "Proxy-Authorization"} {
		_, ok := r.Header[k]
		has[k] = ok
	}
	c.mu.Lock()
	c.hits = append(c.hits, credHit{
		auth:      strings.Join(r.Header.Values("Authorization"), ","),
		cookie:    strings.Join(r.Header.Values("Cookie"), ","),
		proxyAuth: strings.Join(r.Header.Values("Proxy-Authorization"), ","),
		internal:  strings.Join(r.Header.Values("X-KNIRV-Internal-Token"), ","),
		peerAuth:  strings.Join(r.Header.Values("X-KNIRV-Peer-Auth"), ","),
		has:       has,
	})
	c.mu.Unlock()
	w.WriteHeader(http.StatusOK)
}

func (c *credStub) snapshot() []credHit {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]credHit(nil), c.hits...)
}

func (c *credStub) reset() {
	c.mu.Lock()
	c.hits = nil
	c.mu.Unlock()
}

// assertNoCredentials fails if the upstream saw any client credential header,
// including one that is present with an empty value.
func assertNoCredentials(t *testing.T, label string, h credHit) {
	t.Helper()
	for _, k := range []string{"Authorization", "Cookie", "Proxy-Authorization"} {
		if h.has[k] {
			t.Errorf("%s: chain socket received %s (value %q); want the header absent", label, k, h.value(k))
		}
	}
}

func (h credHit) value(k string) string {
	switch k {
	case "Authorization":
		return h.auth
	case "Cookie":
		return h.cookie
	case "Proxy-Authorization":
		return h.proxyAuth
	}
	return ""
}

// sendWithCredentials sends one request through handler carrying an admin-style
// bearer token, a session cookie, a proxy credential, and client-supplied
// gateway-identity headers that the gateway must never forward.
func sendWithCredentials(t *testing.T, handler http.Handler, method, path string) {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	req.RemoteAddr = "203.0.113.7:4444"
	req.Header.Set("Authorization", "Bearer "+randomHex(t))
	req.Header.Set("Cookie", "session="+randomHex(t))
	req.Header.Set("Proxy-Authorization", "Basic "+randomHex(t))
	req.Header.Set("X-KNIRV-Internal-Token", "client-evil-"+randomHex(t))
	req.Header.Set("X-KNIRV-Peer-Auth", "client-peer-"+randomHex(t))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("%s %s: status = %d, want 200", method, path, rec.Code)
	}
}

// TestChainSocketStripsCredentialHeaders: the chain socket never receives the
// client's Authorization, Cookie or Proxy-Authorization, even when the request
// carries the gateway's own internal token from context.
func TestChainSocketStripsCredentialHeaders(t *testing.T) {
	stub := &credStub{}
	sock := startUnixUpstream(t, stub)
	proxy := newChainSocketProxy(sock, "http://knirvchain")

	req := httptest.NewRequest(http.MethodPost, "/chain", nil)
	req.RemoteAddr = "203.0.113.7:4444"
	req.Header.Set("Authorization", "Bearer "+randomHex(t))
	req.Header.Set("Cookie", "session="+randomHex(t))
	req.Header.Set("Proxy-Authorization", "Basic "+randomHex(t))
	req.Header.Set("X-KNIRV-Peer-Auth", "client-peer-"+randomHex(t))
	req = req.WithContext(withGatewayInternalToken(req.Context(), gate3GatewayTok))
	proxy.ServeHTTP(httptest.NewRecorder(), req)

	hits := stub.snapshot()
	if len(hits) != 1 {
		t.Fatalf("chain hits = %d, want 1", len(hits))
	}
	h := hits[0]
	assertNoCredentials(t, "chain", h)
	if h.peerAuth != "" {
		t.Errorf("client X-KNIRV-Peer-Auth reached chain socket: %q", h.peerAuth)
	}
	if h.internal != gate3GatewayTok {
		t.Errorf("chain internal token = %q, want the gateway token only", h.internal)
	}
}

// TestChainSocketStripsDuplicateAuthorization: every duplicate Authorization
// value is removed, not only the first one.
func TestChainSocketStripsDuplicateAuthorization(t *testing.T) {
	stub := &credStub{}
	sock := startUnixUpstream(t, stub)
	proxy := newChainSocketProxy(sock, "http://knirvchain")

	req := httptest.NewRequest(http.MethodGet, "/chain", nil)
	req.Header.Add("Authorization", "Bearer a-"+randomHex(t))
	req.Header.Add("Authorization", "Bearer b-"+randomHex(t))
	proxy.ServeHTTP(httptest.NewRecorder(), req)

	hits := stub.snapshot()
	if len(hits) != 1 {
		t.Fatalf("chain hits = %d, want 1", len(hits))
	}
	assertNoCredentials(t, "duplicate Authorization", hits[0])
}

// TestChainSocketStripsEmptyCredentialHeaders: a credential header sent with an
// empty value is deleted, not forwarded as an empty header (presence, not value).
func TestChainSocketStripsEmptyCredentialHeaders(t *testing.T) {
	stub := &credStub{}
	sock := startUnixUpstream(t, stub)
	proxy := newChainSocketProxy(sock, "http://knirvchain")

	req := httptest.NewRequest(http.MethodGet, "/chain", nil)
	req.Header.Set("Authorization", "")
	req.Header.Set("Cookie", "")
	proxy.ServeHTTP(httptest.NewRecorder(), req)

	hits := stub.snapshot()
	if len(hits) != 1 {
		t.Fatalf("chain hits = %d, want 1", len(hits))
	}
	assertNoCredentials(t, "empty credential headers", hits[0])
}

// TestStripChainCredentialHeadersCaseInsensitive: an in-process header map with
// non-canonical keys (which net/http never produces from the wire) is still swept.
func TestStripChainCredentialHeadersCaseInsensitive(t *testing.T) {
	h := http.Header{}
	h["authorization"] = []string{"Bearer x"}
	h["COOKIE"] = []string{"session=x"}
	h["proxy-authorization"] = []string{"Basic eA=="}
	h["X-Keep-Me"] = []string{"yes"}
	stripChainCredentialHeaders(h)
	for k := range h {
		switch strings.ToLower(k) {
		case "authorization", "cookie", "proxy-authorization":
			t.Errorf("credential key %q survived the strip", k)
		}
	}
	if _, ok := h["X-Keep-Me"]; !ok {
		t.Errorf("unrelated header was removed")
	}
}

// TestBackendSocketKeepsCredentialHeaders: the backend socket proxy still gets the
// session JWT and cookie. Only the chain socket strips them.
func TestBackendSocketKeepsCredentialHeaders(t *testing.T) {
	stub := &credStub{}
	sock := startUnixUpstream(t, stub)
	proxy := newSocketProxy(sock, "http://knirvserver")

	jwtValue := "Bearer " + randomHex(t)
	cookieValue := "session=" + randomHex(t)
	req := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
	req.Header.Set("Authorization", jwtValue)
	req.Header.Set("Cookie", cookieValue)
	proxy.ServeHTTP(httptest.NewRecorder(), req)

	hits := stub.snapshot()
	if len(hits) != 1 {
		t.Fatalf("backend hits = %d, want 1", len(hits))
	}
	if hits[0].auth != jwtValue {
		t.Errorf("backend Authorization = %q, want the client JWT", hits[0].auth)
	}
	if hits[0].cookie != cookieValue {
		t.Errorf("backend Cookie = %q, want the client cookie", hits[0].cookie)
	}
}

// TestChainSocketUpgradeRequestStripsCredentials: a WebSocket-style upgrade
// through the chain proxy strips credentials as well.
func TestChainSocketUpgradeRequestStripsCredentials(t *testing.T) {
	stub := &credStub{}
	sock := startUnixUpstream(t, stub)
	proxy := newChainSocketProxy(sock, "http://knirvchain")

	req := httptest.NewRequest(http.MethodGet, "/chain", nil)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Authorization", "Bearer "+randomHex(t))
	req.Header.Set("Cookie", "session="+randomHex(t))
	proxy.ServeHTTP(httptest.NewRecorder(), req)

	hits := stub.snapshot()
	if len(hits) != 1 {
		t.Fatalf("chain hits = %d, want 1", len(hits))
	}
	assertNoCredentials(t, "upgrade request", hits[0])
}

// TestChainAdminRouteRawSocketNoCredentials: raw HTTP bytes with odd-case
// header names, a duplicate Authorization, Cookie, Proxy-Authorization and a
// Connection: close, Authorization, Cookie hop-by-hop list, sent to an admin-gated
// chain route with a valid admin JWT. The admin request must still succeed and
// the chain must see no credentials.
func TestChainAdminRouteRawSocketNoCredentials(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	stub := &credStub{}
	sock := startUnixUpstream(t, stub)
	s := testServer(&config.Config{ChainSocketPath: sock, Port: 8888, InternalAuthToken: gate3GatewayTok})
	ts := httptest.NewServer(s.router)
	defer ts.Close()

	admin := chainGateToken(t, secret, "admin")
	conn, err := net.Dial("tcp", strings.TrimPrefix(ts.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	raw := fmt.Sprintf("POST %s HTTP/1.1\r\nHost: gw\r\nauthorization: %s\r\nAUTHORIZATION: Bearer junk\r\nCookie: session=x\r\nProxy-Authorization: Basic eA==\r\nConnection: close, Authorization, Cookie\r\nContent-Length: 0\r\n\r\n", gatedPoAuDPaths[0], admin)
	if _, err := conn.Write([]byte(raw)); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	hits := stub.snapshot()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("admin raw request status = %d, want 200 (hits %d)", resp.StatusCode, len(hits))
	}
	if len(hits) != 1 {
		t.Fatalf("chain hits = %d, want 1", len(hits))
	}
	assertNoCredentials(t, "raw admin request", hits[0])
	if hits[0].internal != gate3GatewayTok {
		t.Errorf("chain internal token = %q, want gateway token", hits[0].internal)
	}
}

// TestChainConnectionHeaderCannotBypassAdminGate: Connection: Authorization must
// not let an invalid bearer token reach an admin route.
func TestChainConnectionHeaderCannotBypassAdminGate(t *testing.T) {
	t.Setenv("KNIRV_JWT_SECRET", randomHex(t))
	stub := &credStub{}
	sock := startUnixUpstream(t, stub)
	s := testServer(&config.Config{ChainSocketPath: sock, Port: 8888, InternalAuthToken: gate3GatewayTok})

	req := httptest.NewRequest(http.MethodPost, gatedPoAuDPaths[0], nil)
	req.RemoteAddr = "203.0.113.7:4444"
	req.Header.Set("Authorization", "Bearer not-a-real-token")
	req.Header.Set("Connection", "Authorization")
	rec := httptest.NewRecorder()
	s.router.ServeHTTP(rec, req)
	if rec.Code == http.StatusOK {
		t.Fatalf("invalid bearer with Connection: Authorization reached admin route (200)")
	}
	if n := len(stub.snapshot()); n != 0 {
		t.Errorf("rejected request still reached chain (%d hits)", n)
	}
}

// fixedAuthorizer accepts every session and reports no bound wallet.
type fixedAuthorizer struct{}

func (fixedAuthorizer) Authorize(context.Context, string) error { return nil }
func (fixedAuthorizer) AuthorizeWithWallet(context.Context, string) (string, error) {
	return "", nil
}

// TestEventBundleMintChainHopStripsAuthorization: the mint route authorises the
// caller's session itself, then forwards to the chain. The chain hop must carry
// the internal token and no client Authorization or Cookie.
func TestEventBundleMintChainHopStripsAuthorization(t *testing.T) {
	stub := &credStub{}
	sock := startUnixUpstream(t, stub)
	chainProxy := newChainSocketProxy(sock, "http://knirvchain")
	mint := newEventBundleMintProxy(chainProxy, gate3GatewayTok, fixedAuthorizer{})

	req := httptest.NewRequest(http.MethodPost, "/api/v1/event-bundles/mint", strings.NewReader("{}"))
	req.RemoteAddr = "203.0.113.7:4444"
	req.Header.Set("Authorization", "Bearer "+randomHex(t))
	req.Header.Set("Cookie", "session="+randomHex(t))
	rec := httptest.NewRecorder()
	mint.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("mint status = %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}

	hits := stub.snapshot()
	if len(hits) != 1 {
		t.Fatalf("chain hits = %d, want 1", len(hits))
	}
	assertNoCredentials(t, "mint chain hop", hits[0])
	if hits[0].internal != gate3GatewayTok {
		t.Errorf("mint chain hop internal token = %q, want gateway token", hits[0].internal)
	}
}

// adminWriteRoute is one gateway path the admin gate covers, with the path the
// chain sees after the /api/chain prefix is stripped.
type adminWriteRoute struct {
	gatewayPath string
	chainPath   string
}

// chainAdminWriteRoutes derives the test routes from the same tables the gate
// uses (chainAdminWriteExact and chainAdminWritePrefixes). A route added to the
// gate's tables is tested automatically; a route missing from them is not gated.
func chainAdminWriteRoutes() []adminWriteRoute {
	keys := make([]string, 0, len(chainAdminWriteExact))
	for k := range chainAdminWriteExact {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []adminWriteRoute
	for _, k := range keys {
		out = append(out, adminWriteRoute{gatewayPath: "/api/chain" + k, chainPath: k})
	}
	for _, base := range chainAdminWritePrefixes {
		p := base + "/invoke"
		out = append(out, adminWriteRoute{gatewayPath: "/api/chain" + p, chainPath: p})
	}
	return out
}

// TestChainAdminWriteRoutesReachChainWithGatewayTokenOnly: an admin request to
// each admin-gated state-changing route reaches the chain with the gateway's
// internal token and without the client's Authorization or Cookie.
func TestChainAdminWriteRoutesReachChainWithGatewayTokenOnly(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	stub := &credStub{}
	sock := startUnixUpstream(t, stub)
	s := testServer(&config.Config{ChainSocketPath: sock, Port: 8888, InternalAuthToken: gate3GatewayTok})
	admin := chainGateToken(t, secret, "admin")

	for _, rt := range chainAdminWriteRoutes() {
		t.Run(rt.chainPath, func(t *testing.T) {
			stub.reset()
			req := httptest.NewRequest(http.MethodPost, rt.gatewayPath, nil)
			req.RemoteAddr = "203.0.113.7:4444"
			req.Header.Set("Authorization", admin)
			req.Header.Set("Cookie", "session="+randomHex(t))
			req.Header.Set("X-KNIRV-Internal-Token", "client-evil-"+randomHex(t))
			rec := httptest.NewRecorder()
			s.router.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("admin POST %s: status = %d, want 200", rt.gatewayPath, rec.Code)
			}
			hits := stub.snapshot()
			if len(hits) != 1 {
				t.Fatalf("chain hits = %d, want 1", len(hits))
			}
			assertNoCredentials(t, rt.gatewayPath, hits[0])
			if hits[0].internal != gate3GatewayTok {
				t.Errorf("chain internal token = %q, want gateway token only", hits[0].internal)
			}
		})
	}
}

// TestChainAdminWriteRoutesRejectNonAdmin: without an admin token the route
// answers 401, and for a non-admin 403. In both cases the chain is never called.
func TestChainAdminWriteRoutesRejectNonAdmin(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	stub := &credStub{}
	sock := startUnixUpstream(t, stub)
	s := testServer(&config.Config{ChainSocketPath: sock, Port: 8888, InternalAuthToken: gate3GatewayTok})
	user := chainGateToken(t, secret, "user")

	for _, rt := range chainAdminWriteRoutes() {
		t.Run(rt.chainPath, func(t *testing.T) {
			stub.reset()
			for _, c := range []struct {
				auth string
				want int
			}{{"", http.StatusUnauthorized}, {user, http.StatusForbidden}} {
				req := httptest.NewRequest(http.MethodPost, rt.gatewayPath, nil)
				req.RemoteAddr = "203.0.113.7:4444"
				if c.auth != "" {
					req.Header.Set("Authorization", c.auth)
				}
				rec := httptest.NewRecorder()
				s.router.ServeHTTP(rec, req)
				if rec.Code != c.want {
					t.Errorf("POST %s auth=%t: status = %d, want %d", rt.gatewayPath, c.auth != "", rec.Code, c.want)
				}
			}
			if n := len(stub.snapshot()); n != 0 {
				t.Errorf("chain reached without admin: %d hits", n)
			}
		})
	}
}

// TestChainAdminWriteRoutesUnsetGatewayTokenNoHeader: with no gateway token
// configured, the admin request is still proxied but the chain sees no internal
// token header at all.
func TestChainAdminWriteRoutesUnsetGatewayTokenNoHeader(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	stub := &credStub{}
	sock := startUnixUpstream(t, stub)
	s := testServer(&config.Config{ChainSocketPath: sock, Port: 8888, InternalAuthToken: ""})
	admin := chainGateToken(t, secret, "admin")

	for _, rt := range chainAdminWriteRoutes() {
		t.Run(rt.chainPath, func(t *testing.T) {
			stub.reset()
			req := httptest.NewRequest(http.MethodPost, rt.gatewayPath, nil)
			req.RemoteAddr = "203.0.113.7:4444"
			req.Header.Set("Authorization", admin)
			req.Header.Set("X-KNIRV-Internal-Token", "client-evil-"+randomHex(t))
			rec := httptest.NewRecorder()
			s.router.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", rec.Code)
			}
			hits := stub.snapshot()
			if len(hits) != 1 {
				t.Fatalf("chain hits = %d, want 1", len(hits))
			}
			if hits[0].has["X-KNIRV-Internal-Token"] || hits[0].internal != "" {
				t.Errorf("chain saw internal token %q; want header absent", hits[0].internal)
			}
		})
	}
}

// TestChainAdminWriteGateDrift: the gate matcher agrees with the table in both
// directions. Every table route is a state-changing gated route, GET on it stays
// open, and a path that is not in the table is not gated.
func TestChainAdminWriteGateDrift(t *testing.T) {
	for _, rt := range chainAdminWriteRoutes() {
		req := httptest.NewRequest(http.MethodPost, rt.gatewayPath, nil)
		if !isChainStateChangingGated(req, nil) {
			t.Errorf("table route %s is not admin-gated by the matcher", rt.gatewayPath)
		}
		get := httptest.NewRequest(http.MethodGet, rt.gatewayPath, nil)
		if isChainStateChangingGated(get, nil) {
			t.Errorf("GET %s is admin-gated; reads must stay open", rt.gatewayPath)
		}
	}

	for _, p := range []string{"/api/chain/nft/uploads", "/api/chain/nft/upload-extra", "/api/chain/mcp/capabilityx/invoke"} {
		req := httptest.NewRequest(http.MethodPost, p, nil)
		if isChainStateChangingGated(req, nil) {
			t.Errorf("%s is admin-gated but is not in the gate table", p)
		}
	}
}

// TestChainAdminRouteReachesChainWithoutCredentials: an admin request to an
// admin-gated PoAuD chain route reaches the chain with the injected internal token
// and without the admin bearer token or cookie.
func TestChainAdminRouteReachesChainWithoutCredentials(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	stub := &credStub{}
	sock := startUnixUpstream(t, stub)
	s := testServer(&config.Config{ChainSocketPath: sock, Port: 8888, InternalAuthToken: gate3GatewayTok})
	admin := chainGateToken(t, secret, "admin")

	for _, p := range gatedPoAuDPaths {
		req := httptest.NewRequest(http.MethodPost, p, nil)
		req.RemoteAddr = "203.0.113.7:4444"
		req.Header.Set("Authorization", admin)
		req.Header.Set("Cookie", "session="+randomHex(t))
		req.Header.Set("X-KNIRV-Internal-Token", "client-evil-"+randomHex(t))
		rec := httptest.NewRecorder()
		s.router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("admin POST %s: status = %d, want 200", p, rec.Code)
		}
	}

	hits := stub.snapshot()
	if len(hits) != len(gatedPoAuDPaths) {
		t.Fatalf("chain hits = %d, want %d", len(hits), len(gatedPoAuDPaths))
	}
	for i, h := range hits {
		assertNoCredentials(t, fmt.Sprintf("PoAuD hit %d", i), h)
		if h.internal != gate3GatewayTok {
			t.Errorf("hit %d: chain internal token = %q, want gateway token only", i, h.internal)
		}
	}
}

// TestChainOpenRouteNeverReceivesCredentials: a non-admin chain route still
// reaches the chain, but never with the client's credentials or internal token.
func TestChainOpenRouteNeverReceivesCredentials(t *testing.T) {
	t.Setenv("KNIRV_JWT_SECRET", randomHex(t))
	stub := &credStub{}
	sock := startUnixUpstream(t, stub)
	s := testServer(&config.Config{ChainSocketPath: sock, Port: 8888, InternalAuthToken: gate3GatewayTok})

	sendWithCredentials(t, s.router, http.MethodGet, "/api/chain/poaud/status")

	hits := stub.snapshot()
	if len(hits) != 1 {
		t.Fatalf("chain hits = %d, want 1", len(hits))
	}
	assertNoCredentials(t, "open chain route", hits[0])
	// The gateway injects its internal token only behind the admin gate, so an
	// open route must reach the chain with no internal token at all.
	if hits[0].internal != "" {
		t.Errorf("open chain route received internal token %q; want none", hits[0].internal)
	}
}

// TestChainOpenPassthroughNeverGetsInternalToken: a non-table path in the open
// passthrough never receives the internal token, even when the caller is an admin.
func TestChainOpenPassthroughNeverGetsInternalToken(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	stub := &credStub{}
	sock := startUnixUpstream(t, stub)
	s := testServer(&config.Config{ChainSocketPath: sock, Port: 8888, InternalAuthToken: gate3GatewayTok})

	req := httptest.NewRequest(http.MethodPost, "/api/chain/nft/uploads", nil)
	req.RemoteAddr = "203.0.113.7:4444"
	req.Header.Set("Authorization", chainGateToken(t, secret, "admin"))
	rec := httptest.NewRecorder()
	s.router.ServeHTTP(rec, req)

	hits := stub.snapshot()
	if len(hits) != 1 {
		t.Fatalf("chain hits = %d, want 1 (status %d)", len(hits), rec.Code)
	}
	if hits[0].internal != "" {
		t.Errorf("open passthrough received internal token %q; want none", hits[0].internal)
	}
	assertNoCredentials(t, "open passthrough", hits[0])
}
