package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// N2: the /internal/* matcher uses the same ';'-stripping gate key as the write gate,
// so a ";" spelling of an /internal/* route is answered 404 and never reaches the chain.
func TestGateFixes_InternalSemicolonSpellingsBlocked(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	ts, stub := newV1Server(t, gate3GatewayTok)

	// Each spelling's segment cuts at ';' (the gate key), so these normalise to /internal/...
	spellings := []string{
		"/api/chain/;x/internal/dht/x",
		"/api/chain/%3bx/internal/dht/x",
		"/api/chain/internal;x/dht/x",
		"/api/chain/;x/Internal/DHT/x",
		"/api/chain/;/internal",
		"/api/chain/;x/internal",
	}
	callers := map[string]string{
		"anon":  "",
		"admin": chainGateToken(t, secret, "admin"),
	}
	for _, p := range spellings {
		for name, auth := range callers {
			stub.reset()
			if code := v1Request(t, ts, http.MethodGet, p, auth); code != http.StatusNotFound {
				t.Errorf("%s (%s): status %d, want 404", p, name, code)
			}
			if hits := stub.snapshot(); len(hits) != 0 {
				t.Errorf("%s (%s): reached the chain: %d hits", p, name, len(hits))
			}
		}
	}

	// Dot segments that resolve to /internal/ are answered by the stdlib cleanPath
	// redirect (301) before routing. They never reach the chain either way.
	for _, p := range []string{"/api/chain/;x/../internal/dht/x", "/api/chain/x;/../;y/internal/p2p/received-block"} {
		for name, auth := range callers {
			stub.reset()
			if code := v1Request(t, ts, http.MethodGet, p, auth); code != http.StatusMovedPermanently && code != http.StatusNotFound {
				t.Errorf("%s (%s): status %d, want 301 or 404", p, name, code)
			}
			if hits := stub.snapshot(); len(hits) != 0 {
				t.Errorf("%s (%s): reached the chain: %d hits", p, name, len(hits))
			}
		}
	}
}

// The ';' handling must not over-block. A segment that starts with ';' is empty after
// the cut, so ";internal/dht/x" is not an /internal/ request: it is passed on, and the
// chain's own mux (which has no such route) answers it. Names that only look internal
// and ordinary chain routes behind a ';' segment are passed on too.
func TestGateFixes_InternalMatcherNoOverBlock(t *testing.T) {
	ts, stub := newV1Server(t, gate3GatewayTok)
	for _, p := range []string{
		"/api/chain/internals/x",
		"/api/chain/;x/internals",
		"/api/chain/;x/chain",
		"/api/chain/;internal/dht/x",
		"/api/chain/%3binternal/dht/x",
	} {
		stub.reset()
		v1Request(t, ts, http.MethodGet, p, "")
		if hits := stub.snapshot(); len(hits) != 1 {
			t.Errorf("%s: chain hits=%d, want 1 (not an /internal/* request)", p, len(hits))
		}
	}
}

// BenchmarkIsChainInternalRequest measures the /internal/* matcher on the common
// (no ';') path and on a ';' path. Run with -benchmem; the no-';' case must not
// allocate more than the matcher before the ';' handling was added.
func BenchmarkIsChainInternalRequest(b *testing.B) {
	plain := httptest.NewRequest(http.MethodGet, "/api/chain/chain", nil)
	semi := httptest.NewRequest(http.MethodGet, "/api/chain/;x/chain", nil)
	b.Run("plain", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			isChainInternalRequest(plain, nil)
		}
	})
	b.Run("semicolon", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			isChainInternalRequest(semi, nil)
		}
	})
}
