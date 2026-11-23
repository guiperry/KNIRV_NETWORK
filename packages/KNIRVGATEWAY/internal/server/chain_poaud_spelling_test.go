package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// doChainRawRequest is doChainRequest without redirect following, so the gorilla
// clean-path 301s are observed as they are instead of being followed.
func doChainRawRequest(t *testing.T, ts *httptest.Server, method, path, auth string) int {
	t.Helper()
	req, err := http.NewRequest(method, ts.URL+path, strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// Spellings that the gateway routes to the gated handler (no clean-path redirect),
// each of which must be refused without a token and never reach the chain.
var chainPoAuDBypassSpellings = []string{
	"/api/chain/poaud/enable/",
	"/api/chain/poaud/enable%2F",
	"/api/chain/poaud/enable%2f",
	"/api/chain/poaud/disable/",
	"/api/chain/poaud/network-authors/add/",
	"/api/chain/poaud/network-authors/remove/",
	"/api/chain/poaud/network-authors/add%2F",
	"/api/chain/poaud/%65nable",
	"/api/chain/poaud/enable?x=1",
	"/api/chain/poaud/ENABLE",
	"/api/chain/Poaud/enable",
	"/api/chain/%70oaud/enable",
}

func TestChainPoAuDSpelling_BypassTableNoToken401NeverChain(t *testing.T) {
	t.Setenv("KNIRV_JWT_SECRET", randomHex(t))
	ts, stub := newChainGateServer(t)

	for _, p := range chainPoAuDBypassSpellings {
		t.Run("POST_"+p, func(t *testing.T) {
			stub.reset()
			if code := doChainRawRequest(t, ts, http.MethodPost, p, ""); code != http.StatusUnauthorized {
				t.Fatalf("no token: status = %d, want 401", code)
			}
			if got := stub.saw(t); len(got) != 0 {
				t.Fatalf("chain stub was hit without a token: %v", got)
			}
		})
	}
}

func TestChainPoAuDSpelling_BypassTableNonAdmin403(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	ts, stub := newChainGateServer(t)
	auth := chainGateToken(t, secret, "operator")

	for _, p := range chainPoAuDBypassSpellings {
		t.Run("POST_"+p, func(t *testing.T) {
			stub.reset()
			if code := doChainRawRequest(t, ts, http.MethodPost, p, auth); code != http.StatusForbidden {
				t.Fatalf("non-admin: status = %d, want 403", code)
			}
			if got := stub.saw(t); len(got) != 0 {
				t.Fatalf("chain stub was hit by non-admin: %v", got)
			}
		})
	}
}

// An admin is proxied. The chain sees the path the client sent with the prefix
// stripped (the gate changes who may send it, not what is forwarded).
func TestChainPoAuDSpelling_BypassTableAdminProxied(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	ts, stub := newChainGateServer(t)
	auth := chainGateToken(t, secret, "admin")

	cases := []struct {
		path, want string
	}{
		{"/api/chain/poaud/enable/", "POST /poaud/enable/"},
		{"/api/chain/poaud/enable%2F", "POST /poaud/enable/"},
		{"/api/chain/poaud/network-authors/add/", "POST /poaud/network-authors/add/"},
		{"/api/chain/poaud/enable", "POST /poaud/enable"},
	}
	for _, c := range cases {
		t.Run(c.path, func(t *testing.T) {
			stub.reset()
			if code := doChainRawRequest(t, ts, http.MethodPost, c.path, auth); code != http.StatusOK {
				t.Fatalf("admin: status = %d, want 200", code)
			}
			if got := stub.saw(t); len(got) != 1 || got[0] != c.want {
				t.Fatalf("chain saw %v, want [%s]", got, c.want)
			}
		})
	}
}

// Every method on a gated spelling needs the admin token, not only POST.
func TestChainPoAuDSpelling_AllMethodsGated(t *testing.T) {
	t.Setenv("KNIRV_JWT_SECRET", randomHex(t))
	ts, stub := newChainGateServer(t)

	for _, m := range []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodDelete, http.MethodOptions} {
		for _, p := range []string{"/api/chain/poaud/enable/", "/api/chain/poaud/network-authors/remove%2F"} {
			t.Run(m+"_"+p, func(t *testing.T) {
				stub.reset()
				if code := doChainRawRequest(t, ts, m, p, ""); code != http.StatusUnauthorized && code != http.StatusMethodNotAllowed {
					t.Fatalf("no token: status = %d, want 401 (or 405)", code)
				}
				if got := stub.saw(t); len(got) != 0 {
					t.Fatalf("chain stub was hit without a token: %v", got)
				}
			})
		}
	}
}

// Routes that are not the four gated mutating paths stay open for every spelling
// that normalises to them.
func TestChainPoAuDSpelling_OpenRoutesUnchanged(t *testing.T) {
	t.Setenv("KNIRV_JWT_SECRET", randomHex(t))
	ts, stub := newChainGateServer(t)

	cases := []struct {
		method, path, want string
	}{
		{http.MethodGet, "/api/chain/poaud/status", "GET /poaud/status"},
		{http.MethodGet, "/api/chain/poaud/status/", "GET /poaud/status/"},
		{http.MethodGet, "/api/chain/poaud/network-authors", "GET /poaud/network-authors"},
		{http.MethodGet, "/api/chain/poaud/network-authors/", "GET /poaud/network-authors/"},
	}
	for _, c := range cases {
		t.Run(c.method+" "+c.path, func(t *testing.T) {
			stub.reset()
			if code := doChainRawRequest(t, ts, c.method, c.path, ""); code != http.StatusOK {
				t.Fatalf("status = %d, want 200 with no token", code)
			}
			if got := stub.saw(t); len(got) != 1 || got[0] != c.want {
				t.Fatalf("chain saw %v, want [%s]", got, c.want)
			}
		})
	}
}

// Corpus: every spelling that normalises to a gated path, for each method, with
// no token and with a non-admin token. No response may be 2xx and the chain must
// never see the request. A gateway-level redirect (301) is acceptable: the
// redirected request re-enters this gate.
var chainPoAuDCorpus = []string{
	"/api/chain/poaud/enable",
	"/api/chain/poaud/enable/",
	"/api/chain/poaud/enable//",
	"/api/chain//poaud/enable",
	"/api/chain/./poaud/enable",
	"/api/chain/poaud/./enable",
	"/api/chain/poaud/enable/.",
	"/api/chain/poaud/x/../enable",
	"/api/chain/poaud/enable%2F",
	"/api/chain/poaud/enable%2f",
	"/api/chain/poaud%2Fenable",
	"/api/chain/%2Fpoaud%2Fenable",
	"/api/chain/poaud/%65nable",
	"/api/chain/poaud/%65NABLE/",
	"/api/chain/POAUD/enable",
	"/api/chain/Poaud/Enable/",
	"/api/chain/poaud/disable",
	"/api/chain/poaud/disable/",
	"/api/chain/poaud/network-authors/add",
	"/api/chain/poaud/network-authors/add/",
	"/api/chain/poaud/network-authors/add%2F",
	"/api/chain/poaud/network-authors%2Fadd",
	"/api/chain/poaud/network-authors/remove",
	"/api/chain/poaud/network-authors/remove/",
	"/api/chain/poaud/network-authors/REMOVE",
	"/api/chain/poaud/network-authors/remove?y=2",
}

func TestChainPoAuDSpelling_CorpusNeverReachesChainWithoutAdmin(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	ts, stub := newChainGateServer(t)
	nonAdmin := chainGateToken(t, secret, "operator")

	for _, m := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodDelete} {
		for _, p := range chainPoAuDCorpus {
			for _, auth := range []string{"", nonAdmin} {
				name := m + "_" + p
				if auth != "" {
					name += "_nonadmin"
				}
				t.Run(name, func(t *testing.T) {
					stub.reset()
					code := doChainRawRequest(t, ts, m, p, auth)
					if code >= 200 && code < 300 {
						t.Fatalf("status = %d, a gated spelling was answered 2xx without admin", code)
					}
					if got := stub.saw(t); len(got) != 0 {
						t.Fatalf("chain stub was hit without admin: %v", got)
					}
				})
			}
		}
	}
}

// Normalisation unit checks: the helper must agree with the gated set for each
// spelling class, so the routing and the admin decision cannot diverge.
func TestChainPoAuDSpelling_NormaliseAgreesWithGate(t *testing.T) {
	cases := []struct {
		raw   string
		gated bool
	}{
		{"/api/chain/poaud/enable/", true},
		{"/api/chain/poaud/enable%2F", true},
		{"/api/chain/poaud/ENABLE", true},
		{"/api/chain/poaud/network-authors/remove//", true},
		{"/api/chain/poaud/status", false},
		{"/api/chain/poaud/status/", false},
		{"/api/chain/poaud/network-authors", false},
		{"/api/chain/poaud/network-authors/", false},
		{"/api/chain/poaud/network-authors/list", false},
	}
	for _, c := range cases {
		t.Run(c.raw, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodGet, "http://gw"+c.raw, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got := isChainPoAuDGated(req, nil); got != c.gated {
				t.Fatalf("isChainPoAuDGated(%q) = %v, want %v (normalised %q)", c.raw, got, c.gated, chainSubpathNormalised(req))
			}
		})
	}
}
