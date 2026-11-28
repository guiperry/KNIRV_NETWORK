package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/config"
	"github.com/golang-jwt/jwt/v5"
)

// chainStub records every request the gateway forwards to the chain socket.
type chainStub struct {
	mu   sync.Mutex
	hits []string // "METHOD /path"
}

func (c *chainStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	c.hits = append(c.hits, r.Method+" "+r.URL.Path)
	c.mu.Unlock()
	w.WriteHeader(http.StatusOK)
}

func (c *chainStub) saw(t *testing.T) []string {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.hits...)
}

func (c *chainStub) reset() {
	c.mu.Lock()
	c.hits = nil
	c.mu.Unlock()
}

// newChainGateServer wires the real gateway routes to a stub chain socket.
func newChainGateServer(t *testing.T) (*httptest.Server, *chainStub) {
	t.Helper()
	stub := &chainStub{}
	sock := startUnixUpstream(t, stub)
	s := testServer(&config.Config{ChainSocketPath: sock, Port: 8888})
	ts := httptest.NewServer(s.router)
	t.Cleanup(ts.Close)
	return ts, stub
}

func chainGateToken(t *testing.T, secret string, role string) string {
	t.Helper()
	claims := jwt.MapClaims{"role": role, "sub": "test-admin", "exp": time.Now().Add(time.Hour).Unix()}
	return "Bearer " + signAdminToken(t, jwt.SigningMethodHS256, secret, claims)
}

func doChainRequest(t *testing.T, ts *httptest.Server, method, path, auth string) int {
	t.Helper()
	req, err := http.NewRequest(method, ts.URL+path, strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

var gatedPoAuDPaths = []string{
	"/api/chain/poaud/enable",
	"/api/chain/poaud/disable",
	"/api/chain/poaud/network-authors/add",
	"/api/chain/poaud/network-authors/remove",
}

// Admin gate: no token => 401, non-admin => 403, admin => proxied with prefix stripped.
func TestChainPoAuDGate_AdminRequired(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	ts, stub := newChainGateServer(t)

	for _, p := range gatedPoAuDPaths {
		t.Run("no_token_"+p, func(t *testing.T) {
			stub.reset()
			if code := doChainRequest(t, ts, http.MethodPost, p, ""); code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401", code)
			}
			if got := stub.saw(t); len(got) != 0 {
				t.Fatalf("chain received request without token: %v", got)
			}
		})
		t.Run("wrong_secret_"+p, func(t *testing.T) {
			stub.reset()
			auth := chainGateToken(t, randomHex(t), "admin")
			if code := doChainRequest(t, ts, http.MethodPost, p, auth); code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401", code)
			}
			if got := stub.saw(t); len(got) != 0 {
				t.Fatalf("chain received request with bad token: %v", got)
			}
		})
		t.Run("non_admin_"+p, func(t *testing.T) {
			stub.reset()
			auth := chainGateToken(t, secret, "user")
			if code := doChainRequest(t, ts, http.MethodPost, p, auth); code != http.StatusForbidden {
				t.Fatalf("status = %d, want 403", code)
			}
			if got := stub.saw(t); len(got) != 0 {
				t.Fatalf("chain received request from non-admin: %v", got)
			}
		})
		t.Run("admin_proxied_"+p, func(t *testing.T) {
			stub.reset()
			auth := chainGateToken(t, secret, "admin")
			if code := doChainRequest(t, ts, http.MethodPost, p, auth); code != http.StatusOK {
				t.Fatalf("status = %d, want 200", code)
			}
			want := "POST " + strings.TrimPrefix(p, "/api/chain")
			got := stub.saw(t)
			if len(got) != 1 || got[0] != want {
				t.Fatalf("chain saw %v, want [%s]", got, want)
			}
		})
	}
}

// Routes outside the four gated paths keep their previous behaviour: reachable
// without credentials, proxied with the prefix stripped.
func TestChainPoAuDGate_OtherRoutesUnchanged(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	ts, stub := newChainGateServer(t)

	cases := []struct {
		method, path, want string
	}{
		{http.MethodGet, "/api/chain/poaud/status", "GET /poaud/status"},
		{http.MethodGet, "/api/chain/poaud/network-authors", "GET /poaud/network-authors"},
		{http.MethodGet, "/api/chain/txn_pool", "GET /txn_pool"},
		{http.MethodPost, "/api/chain/poaud/unknown", "POST /poaud/unknown"},
	}
	for _, c := range cases {
		t.Run(c.method+" "+c.path, func(t *testing.T) {
			stub.reset()
			if code := doChainRequest(t, ts, c.method, c.path, ""); code != http.StatusOK {
				t.Fatalf("status = %d, want 200 with no token", code)
			}
			got := stub.saw(t)
			if len(got) != 1 || got[0] != c.want {
				t.Fatalf("chain saw %v, want [%s]", got, c.want)
			}
		})
	}
}

// Wrong role names are refused even when they look close to admin.
func TestChainPoAuDGate_OnlyAdminRoleAccepted(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	ts, stub := newChainGateServer(t)

	for _, role := range []string{"", "Admin", "operator", "superadmin"} {
		stub.reset()
		auth := chainGateToken(t, secret, role)
		if code := doChainRequest(t, ts, http.MethodPost, "/api/chain/poaud/enable", auth); code != http.StatusForbidden {
			t.Errorf("role %q: status = %d, want 403", role, code)
		}
		if got := stub.saw(t); len(got) != 0 {
			t.Errorf("role %q reached chain: %v", role, got)
		}
	}
}
