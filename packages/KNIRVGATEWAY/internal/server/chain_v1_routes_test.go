package server

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/config"
	"github.com/golang-jwt/jwt/v5"
)

// The chain's real state-changing write routes, reached through the gateway's
// /api/chain/ passthrough. These are the spellings KNIRVCHAIN's own mux registers
// (internal/blockchain/blockchain_server.go: mux.HandleFunc for /api/v1/*/mint,
// /api/v1/badge-credentials/revoke and /poaud/*). This list is written out by hand on
// purpose: it is not derived from chainAdminWriteExact or chainPoAuDGatedPaths, so a
// typo in the gateway table cannot make the test and the table agree.
type v1WriteRoute struct {
	gatewayPath string // what a client calls, through the gateway
	chainPath   string // what the chain's mux registers (prefix stripped)
	auditRoute  string // the route name the admin audit line must carry
}

var independentV1Routes = []v1WriteRoute{
	{"/api/chain/api/v1/validation-proofs/mint", "/api/v1/validation-proofs/mint", "/api/v1/validation-proofs/mint"},
	{"/api/chain/api/v1/ulora-bundles/mint", "/api/v1/ulora-bundles/mint", "/api/v1/ulora-bundles/mint"},
	{"/api/chain/api/v1/badge-credentials/mint", "/api/v1/badge-credentials/mint", "/api/v1/badge-credentials/mint"},
	{"/api/chain/api/v1/badge-credentials/revoke", "/api/v1/badge-credentials/revoke", "/api/v1/badge-credentials/revoke"},
	{"/api/chain/poaud/enable", "/poaud/enable", "/poaud/enable"},
	{"/api/chain/poaud/disable", "/poaud/disable", "/poaud/disable"},
	{"/api/chain/poaud/network-authors/add", "/poaud/network-authors/add", "/poaud/network-authors/add"},
	{"/api/chain/poaud/network-authors/remove", "/poaud/network-authors/remove", "/poaud/network-authors/remove"},
}

// unsignedAdminToken is an alg-none token that claims role admin.
func unsignedAdminToken(t *testing.T) string {
	t.Helper()
	enc := base64.RawURLEncoding.EncodeToString
	hdr, err := json.Marshal(map[string]string{"alg": "none", "typ": "JWT"})
	if err != nil {
		t.Fatal(err)
	}
	pl, err := json.Marshal(map[string]any{"role": "admin", "sub": "x", "exp": time.Now().Add(time.Hour).Unix()})
	if err != nil {
		t.Fatal(err)
	}
	return "Bearer " + enc(hdr) + "." + enc(pl) + "."
}

// v1Request sends one request through the real router. A session cookie, a proxy
// credential and a client internal-token header are always present, so the test also
// proves the gateway strips them before the chain sees the request.
func v1Request(t *testing.T, ts *httptest.Server, method, path, auth string) int {
	t.Helper()
	req, err := http.NewRequest(method, ts.URL+path, strings.NewReader(`{"x":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	req.Header.Set("Cookie", "knirv_session=client-cookie-canary")
	req.Header.Set("Proxy-Authorization", "Basic client-proxy-canary")
	req.Header.Set("X-KNIRV-Internal-Token", "client-evil-token")
	resp, err := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// v1Hit is one request the chain socket received: method, path after the prefix
// strip, the gateway's internal-token header values, and which client credential
// headers were present at all.
type v1Hit struct {
	method, path, internal string
	has                    map[string]bool
}

type v1Stub struct {
	mu   sync.Mutex
	hits []v1Hit
}

func (c *v1Stub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	has := map[string]bool{}
	for _, k := range []string{"Authorization", "Cookie", "Proxy-Authorization"} {
		_, ok := r.Header[k]
		has[k] = ok
	}
	c.mu.Lock()
	c.hits = append(c.hits, v1Hit{
		method:   r.Method,
		path:     r.URL.Path,
		internal: strings.Join(r.Header.Values("X-KNIRV-Internal-Token"), ","),
		has:      has,
	})
	c.mu.Unlock()
	w.WriteHeader(http.StatusOK)
}

func (c *v1Stub) reset() {
	c.mu.Lock()
	c.hits = nil
	c.mu.Unlock()
}

func (c *v1Stub) snapshot() []v1Hit {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]v1Hit(nil), c.hits...)
}

// newV1Server wires the real router to a header-recording chain stub.
func newV1Server(t *testing.T, internalTok string) (*httptest.Server, *v1Stub) {
	t.Helper()
	stub := &v1Stub{}
	sock := startUnixUpstream(t, stub)
	s := testServer(&config.Config{ChainSocketPath: sock, Port: 8888, InternalAuthToken: internalTok})
	ts := httptest.NewServer(s.router)
	t.Cleanup(ts.Close)
	return ts, stub
}

// v1RefusedCred is one credential shape the gateway must refuse on every v1 route.
type v1RefusedCred struct {
	name string
	auth func(t *testing.T, secret string) string
	want int
}

func v1RefusedCreds() []v1RefusedCred {
	return []v1RefusedCred{
		{"anonymous", func(*testing.T, string) string { return "" }, http.StatusUnauthorized},
		{"malformed", func(*testing.T, string) string { return "Bearer not.a.jwt" }, http.StatusUnauthorized},
		{"forged_signature", func(t *testing.T, _ string) string { return chainGateToken(t, randomHex(t), "admin") }, http.StatusUnauthorized},
		{"alg_none", func(t *testing.T, _ string) string { return unsignedAdminToken(t) }, http.StatusUnauthorized},
		{"expired", func(t *testing.T, secret string) string {
			claims := jwt.MapClaims{"role": "admin", "sub": "test-admin", "exp": time.Now().Add(-time.Hour).Unix()}
			return "Bearer " + signAdminToken(t, jwt.SigningMethodHS256, secret, claims)
		}, http.StatusUnauthorized},
		{"non_admin", func(t *testing.T, secret string) string { return chainGateToken(t, secret, "user") }, http.StatusForbidden},
	}
}

// Refused at the gateway: every credential shape, every v1 route, the chain sees nothing.
func TestV1Routes_RefusedAtGatewayChainSeesNothing(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	ts, stub := newV1Server(t, gate3GatewayTok)

	for _, rt := range independentV1Routes {
		for _, c := range v1RefusedCreds() {
			t.Run(rt.chainPath+"/"+c.name, func(t *testing.T) {
				stub.reset()
				if code := v1Request(t, ts, http.MethodPost, rt.gatewayPath, c.auth(t, secret)); code != c.want {
					t.Fatalf("status = %d, want %d", code, c.want)
				}
				if hits := stub.snapshot(); len(hits) != 0 {
					t.Fatalf("chain reached by a refused request: %d hits", len(hits))
				}
			})
		}
	}
}

// Admin: the chain sees one request, carrying the gateway's internal token and no
// client credential. The client's own internal-token header is never forwarded.
func TestV1Routes_AdminReachesChainWithGatewayTokenOnly(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	ts, stub := newV1Server(t, gate3GatewayTok)

	for _, rt := range independentV1Routes {
		t.Run(rt.chainPath, func(t *testing.T) {
			stub.reset()
			if code := v1Request(t, ts, http.MethodPost, rt.gatewayPath, chainGateToken(t, secret, "admin")); code != http.StatusOK {
				t.Fatalf("admin status = %d, want 200", code)
			}
			hits := stub.snapshot()
			if len(hits) != 1 {
				t.Fatalf("chain hits = %d, want 1", len(hits))
			}
			h := hits[0]
			if h.method+" "+h.path != "POST "+rt.chainPath {
				t.Fatalf("chain saw %q, want %q", h.method+" "+h.path, "POST "+rt.chainPath)
			}
			if h.internal != gate3GatewayTok {
				t.Fatalf("internal token = %q, want the gateway token", h.internal)
			}
			if h.has["Authorization"] || h.has["Cookie"] || h.has["Proxy-Authorization"] {
				t.Fatalf("client credential reached the chain: %+v", h.has)
			}
		})
	}
}

// Gateway token unset: an admin request is still admitted and audited, but the chain
// gets no internal-token header at all (KNIRVCHAIN then answers 503, fail closed).
func TestV1Routes_UnsetGatewayTokenNoHeader(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	stub := &gate3PresenceStub{}
	sock := startUnixUpstream(t, stub)
	s := testServer(&config.Config{ChainSocketPath: sock, Port: 8888, InternalAuthToken: ""})
	ts := httptest.NewServer(s.router)
	t.Cleanup(ts.Close)

	for _, rt := range independentV1Routes {
		stub.hits, stub.present = nil, nil
		if code := v1Request(t, ts, http.MethodPost, rt.gatewayPath, chainGateToken(t, secret, "admin")); code != http.StatusOK {
			t.Fatalf("%s: admin status = %d, want 200", rt.chainPath, code)
		}
		hits, present := stub.snapshot()
		if len(hits) != 1 || hits[0] != "POST "+rt.chainPath {
			t.Fatalf("%s: chain saw %v", rt.chainPath, hits)
		}
		if present[0] {
			t.Fatalf("%s: internal-token header present with the gateway token unset", rt.chainPath)
		}
	}
}

// Event-bundle mint has its own session-authorised gateway route; the chain path
// /api/chain/api/v1/event-bundles/mint stays blocked (404), never proxied, for admins too.
func TestV1Routes_EventBundleChainPathNeverProxied(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	ts, stub := newV1Server(t, gate3GatewayTok)
	for _, auth := range []string{"", chainGateToken(t, secret, "admin")} {
		stub.reset()
		if code := v1Request(t, ts, http.MethodPost, "/api/chain/api/v1/event-bundles/mint", auth); code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404", code)
		}
		if hits := stub.snapshot(); len(hits) != 0 {
			t.Fatalf("blocked route reached the chain: %d hits", len(hits))
		}
	}
}

// Spelling variants of every v1 route are gated (or path-cleaned by the gateway) and
// never reach the chain without admin.
func TestV1Routes_SpellingVariantsNeverForwardedUngated(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	ts, stub := newV1Server(t, gate3GatewayTok)
	variants := func(p string) []string {
		return []string{
			p + "/",
			p + ";x",
			strings.Replace(p, "/api/chain/", "/api/chain//", 1),
			strings.Replace(p, "/api/chain/", "/api/chain/x/../", 1),
			strings.Replace(p, "/api/v1/", "/API/V1/", 1),
			strings.Replace(p, "/api/chain/", "/api/chain/%2e%2e/", 1),
		}
	}
	for _, rt := range independentV1Routes {
		for _, p := range variants(rt.gatewayPath) {
			stub.reset()
			code := doGate3RequestNoFollow(t, ts, http.MethodPost, p)
			switch code {
			case http.StatusUnauthorized, http.StatusMovedPermanently, http.StatusPermanentRedirect, http.StatusNotFound:
			default:
				t.Errorf("POST %s no token: status = %d, want 401, a path-clean redirect or 404", p, code)
			}
			if hits := stub.snapshot(); len(hits) != 0 {
				t.Errorf("POST %s: chain reached without admin: %d hits", p, len(hits))
			}
		}
	}
}

// Independent check of the gate table: the v1 routes above are exactly the /api/v1
// entries of the gateway's tables, and the bare chain-relative spellings that never
// existed on the chain are gone.
func TestV1Routes_TableMatchesIndependentList(t *testing.T) {
	want := map[string]bool{}
	for _, rt := range independentV1Routes {
		want[rt.chainPath] = true
	}
	for k := range chainAdminWriteExact {
		if strings.HasPrefix(k, "/api/v1/") && !want[k] {
			t.Errorf("table entry %s is not an independent v1 route", k)
		}
	}
	for k := range chainPoAuDGatedPaths {
		if !want[k] {
			t.Errorf("PoAuD table entry %s is not an independent route", k)
		}
	}
	for _, rt := range independentV1Routes {
		if strings.HasPrefix(rt.chainPath, "/api/v1/") && !chainAdminWriteExact[rt.chainPath] {
			t.Errorf("independent v1 route %s is missing from chainAdminWriteExact", rt.chainPath)
		}
		if strings.HasPrefix(rt.chainPath, "/poaud/") && !chainPoAuDGatedPaths[rt.chainPath] {
			t.Errorf("independent PoAuD route %s is missing from chainPoAuDGatedPaths", rt.chainPath)
		}
	}
	for _, bare := range []string{"/validation-proofs/mint", "/ulora-bundles/mint", "/badge-credentials/mint", "/badge-credentials/revoke"} {
		if chainAdminWriteExact[bare] {
			t.Errorf("dead bare entry %s is still in the table", bare)
		}
	}
}

// Every gated request, admitted or refused, writes exactly one audit line with the v1
// route name, and the admitted one reaches the chain exactly once.
func TestV1Routes_OneAuditLinePerRequest(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	logger, buf := newAuditLogger()
	s, hits := newAdminAuditServer(t, logger, http.StatusOK)

	for _, rt := range independentV1Routes {
		buf.reset()
		*hits = 0
		auditServe(s, http.MethodPost, rt.gatewayPath, "", "198.51.100.9:1")
		auditServe(s, http.MethodPost, rt.gatewayPath, chainGateToken(t, secret, "admin"), "198.51.100.9:2")
		if *hits != 1 {
			t.Errorf("%s: chain hits = %d, want 1 (admin only)", rt.chainPath, *hits)
		}
		lines := auditLines(t, buf.String())
		if len(lines) != 2 {
			t.Errorf("%s: audit lines = %d, want 2 (one per request)", rt.chainPath, len(lines))
			continue
		}
		if lines[0]["route"] != rt.auditRoute || lines[0]["outcome"] != "denied_unauthenticated" {
			t.Errorf("%s: refused line = route %v outcome %v", rt.chainPath, lines[0]["route"], lines[0]["outcome"])
		}
		if lines[1]["route"] != rt.auditRoute || lines[1]["outcome"] != "allowed" {
			t.Errorf("%s: admitted line = route %v outcome %v", rt.chainPath, lines[1]["route"], lines[1]["outcome"])
		}
	}
}

// The audit route resolver agrees with the independent list for every v1 route, and
// the upstream status of an admitted request that writes nothing is logged as 0.
func TestV1Routes_AuditRouteNameAndEmptyStatus(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	for _, rt := range independentV1Routes {
		req := httptest.NewRequest(http.MethodPost, rt.gatewayPath, nil)
		entry, ok := chainAdminWriteEntry(req)
		if !ok || entry != rt.auditRoute {
			t.Errorf("%s: audit entry = %q,%v want %q", rt.chainPath, entry, ok, rt.auditRoute)
		}
	}

	// A handler that writes nothing and returns: admitted, finished, no status written.
	logger, buf := newAuditLogger()
	silent := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	h := auditChainAdminWrite(logger, requireAdminJWT, silent)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/chain/api/v1/badge-credentials/mint", nil)
	req.Header.Set("Authorization", chainGateToken(t, secret, "admin"))
	h.ServeHTTP(rec, req)
	lines := auditLines(t, buf.String())
	if len(lines) != 1 {
		t.Fatalf("audit lines = %d, want 1", len(lines))
	}
	if lines[0]["status"] != float64(0) {
		t.Errorf("status = %v, want 0 when nothing was written", lines[0]["status"])
	}
	if lines[0]["outcome"] != "allowed" {
		t.Errorf("outcome = %v, want allowed", lines[0]["outcome"])
	}
}
