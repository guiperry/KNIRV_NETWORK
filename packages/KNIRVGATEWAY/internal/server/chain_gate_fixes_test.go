package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// chainTokenRoute is one KNIRVCHAIN write route that checks the internal token at
// the chain. The list is written by hand on purpose. Drift: when a chain route is
// added, or its token check moves, update this list from the chain line in chainRef.
// The mode says what the gateway must do: "gated" (admin only, token injected after the
// admin check), "blocked" (404 for every caller, never proxied) or "read" (an ungated
// GET passthrough that never receives the token; the chain answers 401).
type chainTokenRoute struct {
	gatewayPath string
	mode        string
	chainRef    string
}

var chainTokenCheckingRoutes = []chainTokenRoute{
	{"/api/chain/api/v1/validation-proofs/mint", "gated", "KNIRVCHAIN internal/blockchain/validation_proof.go:131"},
	{"/api/chain/api/v1/ulora-bundles/mint", "gated", "KNIRVCHAIN internal/blockchain/ulorabundle.go:98"},
	{"/api/chain/api/v1/badge-credentials/mint", "gated", "KNIRVCHAIN internal/blockchain/badge_credential.go:245"},
	{"/api/chain/api/v1/badge-credentials/revoke", "gated", "KNIRVCHAIN internal/blockchain/badge_credential.go:324"},
	{"/api/chain/api/v1/event-bundles/mint", "blocked", "KNIRVCHAIN internal/blockchain/eventbundle.go:316"},
	{"/api/chain/add_reflection", "blocked", "KNIRVCHAIN internal/blockchain/blockchain_server.go:772 and route_peer_auth.go:6"},
	{"/api/chain/poaud/enable", "gated", "KNIRVCHAIN internal/blockchain/blockchain_server.go:3554"},
	{"/api/chain/poaud/disable", "gated", "KNIRVCHAIN internal/blockchain/blockchain_server.go:3596"},
	{"/api/chain/poaud/network-authors/add", "gated", "KNIRVCHAIN internal/blockchain/blockchain_server.go:3669"},
	{"/api/chain/poaud/network-authors/remove", "gated", "KNIRVCHAIN internal/blockchain/blockchain_server.go:3707"},
	// Read route (GET). The chain checks the internal token here (requireInternalToken),
	// registered at blockchain_server.go:361. The gateway does not gate it: it is an
	// ungated passthrough that never gets the token, so anon and admin both get 401 from
	// the chain. TestGateFixes_ReadTokenRouteIsPassThrough pins that.
	{"/api/chain/api/v1/badge-credentials/authority/stats", "read", "KNIRVCHAIN internal/blockchain/badge_authority.go:372 (requireInternalToken), registered blockchain_server.go:361"},
}

// Every chain route that checks the internal token is gated or blocked at the gateway.
// Anonymous: never reaches the chain. Admin: gated routes reach it once, blocked never.
func TestGateFixes_EveryTokenCheckingRouteGatedOrBlocked(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	ts, stub := newV1Server(t, gate3GatewayTok)

	for _, rt := range chainTokenCheckingRoutes {
		if rt.mode == "read" {
			continue // a GET passthrough; TestGateFixes_ReadTokenRouteIsPassThrough covers it
		}
		t.Run(rt.gatewayPath, func(t *testing.T) {
			stub.reset()
			if code := v1Request(t, ts, http.MethodPost, rt.gatewayPath, ""); rt.mode == "gated" && code != http.StatusUnauthorized {
				t.Fatalf("anonymous status = %d, want 401 (%s)", code, rt.chainRef)
			} else if rt.mode == "blocked" && code != http.StatusNotFound {
				t.Fatalf("anonymous status = %d, want 404 (%s)", code, rt.chainRef)
			}
			if hits := stub.snapshot(); len(hits) != 0 {
				t.Fatalf("anonymous request reached the chain: %d hits", len(hits))
			}

			stub.reset()
			code := v1Request(t, ts, http.MethodPost, rt.gatewayPath, chainGateToken(t, secret, "admin"))
			hits := stub.snapshot()
			switch rt.mode {
			case "gated":
				if code != http.StatusOK || len(hits) != 1 {
					t.Fatalf("admin: status = %d, chain hits = %d, want 200 and 1 (%s)", code, len(hits), rt.chainRef)
				}
			case "blocked":
				if code != http.StatusNotFound || len(hits) != 0 {
					t.Fatalf("admin: status = %d, chain hits = %d, want 404 and 0 (%s)", code, len(hits), rt.chainRef)
				}
			default:
				t.Fatalf("unknown mode %q", rt.mode)
			}
		})
	}
}

// F1: add_reflection is blocked for every caller and every spelling that normalises to it.
func TestGateFixes_AddReflectionBlocked(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	ts, stub := newV1Server(t, gate3GatewayTok)

	spellings := []string{
		"/api/chain/add_reflection",
		"/api/chain/add_reflection;x",
		"/api/chain/add_reflection/;x",
		"/api/chain/add_reflection%3bx",
	}
	for _, p := range spellings {
		for _, auth := range []string{"", chainGateToken(t, secret, "admin")} {
			stub.reset()
			code := v1Request(t, ts, http.MethodPost, p, auth)
			if code != http.StatusNotFound {
				t.Errorf("POST %s auth=%v: status = %d, want 404", p, auth != "", code)
			}
			if hits := stub.snapshot(); len(hits) != 0 {
				t.Errorf("POST %s auth=%v: blocked route reached the chain: %d hits", p, auth != "", len(hits))
			}
		}
	}
}

// F3: the bare (no /api/v1) mint and revoke paths are a documented pass-through. The
// chain has no such routes and answers 404. No gateway token is attached, and no client
// credential is forwarded.
func TestGateFixes_BareMintPathPassesThroughWithoutToken(t *testing.T) {
	t.Setenv("KNIRV_JWT_SECRET", randomHex(t))
	ts, stub := newV1Server(t, gate3GatewayTok)

	bare := []string{
		"validation-proofs/mint",
		"ulora-bundles/mint",
		"badge-credentials/mint",
		"badge-credentials/revoke",
	}
	for _, b := range bare {
		stub.reset()
		if code := v1Request(t, ts, http.MethodPost, "/api/chain/"+b, ""); code != http.StatusOK {
			t.Fatalf("POST bare %s: status = %d, want 200 (stub)", b, code)
		}
		hits := stub.snapshot()
		if len(hits) != 1 {
			t.Fatalf("POST bare %s: chain hits = %d, want 1", b, len(hits))
		}
		h := hits[0]
		if h.method+" "+h.path != "POST /"+b {
			t.Errorf("POST bare %s: chain saw %q", b, h.method+" "+h.path)
		}
		if h.internal != "" {
			t.Errorf("POST bare %s: internal token forwarded on an ungated path: %q", b, h.internal)
		}
		if h.has["Authorization"] || h.has["Cookie"] || h.has["Proxy-Authorization"] {
			t.Errorf("POST bare %s: client credential reached the chain: %+v", b, h.has)
		}
	}
}

// F4: a ";" suffix on the last segment, followed by a slash, must not slip past the gate.
// Anonymous: 401, zero chain hits. Admin: reaches the chain once.
func TestGateFixes_SemicolonThenSlashStillGated(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	ts, stub := newV1Server(t, gate3GatewayTok)

	for _, rt := range independentV1Routes {
		for _, suffix := range []string{"/;x", "/;x/", ";x/"} {
			p := rt.gatewayPath + suffix
			stub.reset()
			if code := v1Request(t, ts, http.MethodPost, p, ""); code != http.StatusUnauthorized {
				t.Errorf("anonymous POST %s: status = %d, want 401", p, code)
			}
			if hits := stub.snapshot(); len(hits) != 0 {
				t.Errorf("anonymous POST %s: gate bypassed, chain hits = %d", p, len(hits))
			}
			stub.reset()
			if code := v1Request(t, ts, http.MethodPost, p, chainGateToken(t, secret, "admin")); code != http.StatusOK {
				t.Errorf("admin POST %s: status = %d, want 200", p, code)
			}
			if hits := stub.snapshot(); len(hits) != 1 {
				t.Errorf("admin POST %s: chain hits = %d, want 1", p, len(hits))
			}
		}
	}
}

// F4 unit: the gate key drops ";..." suffixes and cleans what remains.
func TestGateFixes_WriteGateKeyCleansAfterSemicolon(t *testing.T) {
	cases := map[string]string{
		"/api/chain/api/v1/validation-proofs/mint":     "/api/v1/validation-proofs/mint",
		"/api/chain/api/v1/validation-proofs/mint;x":   "/api/v1/validation-proofs/mint",
		"/api/chain/api/v1/validation-proofs/mint/;x":  "/api/v1/validation-proofs/mint",
		"/api/chain/api/v1/validation-proofs/mint/;x/": "/api/v1/validation-proofs/mint",
		"/api/chain/poaud/enable/;x":                   "/poaud/enable",
		"/api/chain/poaud/enable/;x/;y":                "/poaud/enable",
		"/api/chain/;x":                                "/",
	}
	for in, want := range cases {
		req := httptest.NewRequest(http.MethodPost, in, nil)
		if got := chainWriteGateKey(req); got != want {
			t.Errorf("chainWriteGateKey(%q) = %q, want %q", in, got, want)
		}
	}
}

// F6: an admin token must carry a non-empty sub claim. Role alone is not enough.
func TestGateFixes_AdminTokenRequiresSubject(t *testing.T) {
	const secret = "gate-fixes-subject-secret"
	t.Setenv("KNIRV_JWT_SECRET", secret)
	exp := time.Now().Add(time.Hour).Unix()

	refused := map[string]jwt.MapClaims{
		"missing sub":    {"role": "admin", "exp": exp},
		"empty sub":      {"role": "admin", "sub": "", "exp": exp},
		"whitespace sub": {"role": "admin", "sub": "   \t", "exp": exp},
	}
	for name, claims := range refused {
		t.Run(name, func(t *testing.T) {
			tok := "Bearer " + signAdminToken(t, jwt.SigningMethodHS256, secret, claims)
			code, called := serveAdmin(t, http.MethodPost, tok)
			if code != http.StatusUnauthorized || called {
				t.Fatalf("status = %d, called = %v, want 401 and not called", code, called)
			}
		})
	}

	ok := "Bearer " + signAdminToken(t, jwt.SigningMethodHS256, secret, jwt.MapClaims{"role": "admin", "sub": "operator-1", "exp": exp})
	if code, called := serveAdmin(t, http.MethodPost, ok); code != http.StatusOK || !called {
		t.Fatalf("valid admin token with sub: status = %d, called = %v", code, called)
	}
}

// F6 at the router: a sub-less admin token never reaches the chain on a gated route.
func TestGateFixes_SubjectlessAdminNeverReachesChain(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	ts, stub := newV1Server(t, gate3GatewayTok)

	noSub := "Bearer " + signAdminToken(t, jwt.SigningMethodHS256, secret, jwt.MapClaims{"role": "admin", "exp": time.Now().Add(time.Hour).Unix()})
	for _, rt := range independentV1Routes {
		stub.reset()
		if code := v1Request(t, ts, http.MethodPost, rt.gatewayPath, noSub); code != http.StatusUnauthorized {
			t.Errorf("%s: sub-less admin status = %d, want 401", rt.chainPath, code)
		}
		if hits := stub.snapshot(); len(hits) != 0 {
			t.Errorf("%s: sub-less admin reached the chain: %d hits", rt.chainPath, len(hits))
		}
	}
}
