package server

import (
	"net/http"
	"testing"
)

// KNIRVCHAIN's /internal/* routes must never be proxied through /api/chain/.
// Every spelling that would reach them must answer 404 and must not touch the
// chain stub.
var chainInternalPaths = []string{
	"/api/chain/internal",
	"/api/chain/internal/",
	"/api/chain/internal/dht/announceResource",
	"/api/chain/internal/dht/findResource",
	"/api/chain/internal/db/getCapability",
	"/api/chain/internal/db/idExists",
	"/api/chain/internal/p2p/received-block",
	"/api/chain/internal/p2p/received-tx",
	"/api/chain/internal/chain/sync",
}

// Spelling variants that resolve to /api/chain/internal/... after decoding and
// cleaning. Each must also be refused.
var chainInternalVariants = []string{
	"/api/chain/%69nternal/p2p/received-block", // percent-encoded letter
	"/api/chain/%2finternal/p2p/received-tx",   // encoded slash
	"/api/chain//internal/p2p/received-block",  // doubled slash
	"/api/chain/./internal/p2p/received-block", // dot segment
	"/api/chain/x/../internal/chain/sync",      // dot-dot back into internal
	"/api/chain/INTERNAL/db/idExists",          // upper case
	"/api/chain/Internal/dht/announceResource", // mixed case
}

func TestChainInternal_BlockedWith404NeverProxied(t *testing.T) {
	t.Setenv("KNIRV_JWT_SECRET", randomHex(t))
	ts, stub := newChainGateServer(t)

	for _, methods := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodDelete} {
		for _, p := range append(append([]string{}, chainInternalPaths...), chainInternalVariants...) {
			t.Run(methods+"_"+p, func(t *testing.T) {
				stub.reset()
				if code := doChainRequest(t, ts, methods, p, ""); code != http.StatusNotFound {
					t.Fatalf("status = %d, want 404", code)
				}
				if got := stub.saw(t); len(got) != 0 {
					t.Fatalf("chain stub was hit for internal path: %v", got)
				}
			})
		}
	}
}

// Internal-looking names that are not the /internal/ segment stay proxied.
func TestChainInternal_NonInternalPathsStillProxied(t *testing.T) {
	t.Setenv("KNIRV_JWT_SECRET", randomHex(t))
	ts, stub := newChainGateServer(t)

	cases := []struct {
		method, path, want string
	}{
		{http.MethodGet, "/api/chain/chain", "GET /chain"},
		{http.MethodGet, "/api/chain/reflections", "GET /reflections"},
		{http.MethodGet, "/api/chain/poaud/status", "GET /poaud/status"},
		{http.MethodGet, "/api/chain/internalish/x", "GET /internalish/x"},
		{http.MethodGet, "/api/chain/x/internal", "GET /x/internal"},
		{http.MethodGet, "/api/chain/chain?p=/internal/", "GET /chain"},
	}
	for _, c := range cases {
		t.Run(c.method+" "+c.path, func(t *testing.T) {
			stub.reset()
			if code := doChainRequest(t, ts, c.method, c.path, ""); code != http.StatusOK {
				t.Fatalf("status = %d, want 200", code)
			}
			got := stub.saw(t)
			if len(got) != 1 || got[0] != c.want {
				t.Fatalf("chain saw %v, want [%s]", got, c.want)
			}
		})
	}
}

// The poaud admin gate still applies to its own routes after the internal block.
func TestChainInternal_PoAuDGateUnchanged(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	ts, stub := newChainGateServer(t)

	if code := doChainRequest(t, ts, http.MethodPost, "/api/chain/poaud/enable", ""); code != http.StatusUnauthorized {
		t.Fatalf("no token: status = %d, want 401", code)
	}
	auth := chainGateToken(t, secret, "admin")
	stub.reset()
	if code := doChainRequest(t, ts, http.MethodPost, "/api/chain/poaud/enable", auth); code != http.StatusOK {
		t.Fatalf("admin: status = %d, want 200", code)
	}
	if got := stub.saw(t); len(got) != 1 || got[0] != "POST /poaud/enable" {
		t.Fatalf("admin chain saw %v, want [POST /poaud/enable]", got)
	}
}
