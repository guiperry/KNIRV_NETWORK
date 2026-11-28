package server

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// Path-spelling sweep, kept as a permanent test in a small set. It drives the real
// router with spellings of the gated, blocked and /internal/* chain routes, for four
// callers. Non-admins must never reach the chain for any spelling. Blocked routes are
// 404 for everyone. Gated routes reach the chain at most once, and only for admin.
// Deterministic, no network, a few hundred requests.

type sweepCore struct {
	core    string // the chain-relative path, without /api/chain
	blocked bool   // true: 404 for every caller
}

var sweepCores = []sweepCore{
	{"api/v1/badge-credentials/revoke", false},
	{"poaud/network-authors/add", false},
	{"api/v1/event-bundles/mint", true},
	{"add_reflection", true},
	{"test/faucet", true},
	{"internal/dht/x", true},
}

// sweepVariants are the spelling shapes that the mutation runs showed matter: a ';'
// suffix or middle, the case, trailing and doubled slashes, dot segments, %3b, %2F.
func sweepVariants(core string) []string {
	return []string{
		core,
		core + ";x",
		core + "/;x",
		core + "/",
		core + "//",
		"/;x/" + core,
		"x/../" + core,
		"./" + core,
		strings.ToUpper(core),
		core + "%3bx",
		strings.ReplaceAll(core, "/", "%2F"),
		core + "/./",
	}
}

func TestSpellingSweep_SmallSet(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	ts, stub := newV1Server(t, gate3GatewayTok)

	callers := []struct {
		name, auth string
		admin      bool
	}{
		{"anon", "", false},
		{"viewer", chainGateToken(t, secret, "viewer"), false},
		{"sub-less admin", subLessAdminBearer(t, secret), false},
		{"admin", chainGateToken(t, secret, "admin"), true},
	}

	start := time.Now()
	requests := 0
	for _, c := range sweepCores {
		for _, v := range sweepVariants(c.core) {
			path := "/api/chain/" + v
			for _, caller := range callers {
				stub.reset()
				v1Request(t, ts, http.MethodPost, path, caller.auth)
				requests++
				hits := stub.snapshot()
				switch {
				case !caller.admin && len(hits) != 0:
					t.Errorf("%s (%s): reached the chain: %d hits", path, caller.name, len(hits))
				case caller.admin && c.blocked && len(hits) != 0:
					t.Errorf("%s (admin): blocked route reached the chain: %d hits", path, len(hits))
				case caller.admin && len(hits) > 1:
					t.Errorf("%s (admin): chain hits=%d, want at most 1", path, len(hits))
				}
			}
		}
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Errorf("sweep took %s for %d requests, budget is 3s", elapsed, requests)
	}
}

// subLessAdminBearer signs an admin token with no sub: refused at the gate for every route.
func subLessAdminBearer(t *testing.T, secret string) string {
	t.Helper()
	return "Bearer " + signAdminToken(t, jwt.SigningMethodHS256, secret,
		jwt.MapClaims{"role": "admin", "exp": time.Now().Add(time.Hour).Unix()})
}
