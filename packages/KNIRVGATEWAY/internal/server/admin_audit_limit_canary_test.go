package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Canary absence on the GATED route: an authenticated admin write goes through the real
// router, carries canaries in every request channel (bearer token, signing secret, cookie,
// internal header, query string, body), and the upstream answers with a canary body. None
// of these may appear in any captured audit line. The audit line is still written, so the
// check cannot pass vacuously.
func TestChainAdminAudit_GatedRouteCanaryAbsent(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	logger, buf := newAuditLogger()
	s, hits := newAdminAuditServer(t, logger, http.StatusOK)

	tok := auditToken(t, secret, "admin", "admin-sub-canary")
	bearer := strings.TrimPrefix(tok, "Bearer ")
	cookieCanary := "cookie-canary-" + randomHex(t)
	headerCanary := "x-internal-canary-" + randomHex(t)
	queryCanary := "query-canary-" + randomHex(t)
	bodyCanary := "body-canary-" + randomHex(t)
	const upstreamCanary = "upstream-body" // the body newAdminAuditServer's upstream writes
	canaries := []string{secret, bearer, cookieCanary, headerCanary, queryCanary, bodyCanary, upstreamCanary}

	req := httptest.NewRequest(http.MethodPost, auditPath+"?q="+queryCanary, strings.NewReader(bodyCanary))
	req.RemoteAddr = "192.0.2.9:9"
	req.Header.Set("Authorization", tok)
	req.Header.Set("Cookie", "session="+cookieCanary)
	req.Header.Set("X-KNIRV-Internal-Token", headerCanary)
	rec := httptest.NewRecorder()
	s.router.ServeHTTP(rec, req)

	if *hits != 1 {
		t.Fatalf("chain hits=%d, want 1 (the gated route must reach the upstream)", *hits)
	}
	if !strings.Contains(rec.Body.String(), upstreamCanary) {
		t.Fatalf("client response lacks the upstream canary; the absence check would be vacuous")
	}
	lines := auditLines(t, buf.String())
	if len(lines) == 0 {
		t.Fatalf("no audit line written for the gated route; the absence check would be vacuous")
	}
	raw := buf.String()
	for _, c := range canaries {
		if strings.Contains(raw, c) {
			t.Fatalf("canary %q leaked into the gated-route audit log", c[:min(len(c), 12)]+"...")
		}
	}
	if strings.Contains(raw, "Bearer ") {
		t.Fatalf("an Authorization scheme prefix leaked into the gated-route audit log")
	}
}
