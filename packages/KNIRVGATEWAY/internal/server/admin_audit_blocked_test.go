package server

import (
	"net/http"
	"strings"
	"testing"
)

// N5: every blocked or /internal/* attempt is answered 404, never reaches the chain,
// and writes exactly one chain_admin_audit line with outcome denied_blocked. The
// route name comes from the table (or the fixed /internal/* name), never the raw path.

func TestChainBlockedAudit_OneLinePerBlockedAttempt(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)

	cases := []struct {
		path, route string
	}{
		{"/api/chain/add_reflection", "/add_reflection"},
		{"/api/chain/Add_Reflection;x", "/add_reflection"},
		{"/api/chain/api/v1/event-bundles/mint", "/api/v1/event-bundles/mint"},
		{"/api/chain/api/v1/event-bundles/mint/;x", "/api/v1/event-bundles/mint"},
		{"/api/chain/test/faucet", "/test/faucet"},
		{"/api/chain/;x/internal/dht/x", "/internal/*"},
		{"/api/chain/internal/db", "/internal/*"},
	}
	const remote = "203.0.113.7:4444"
	for _, tc := range cases {
		for _, caller := range []struct {
			name, auth, sub string
		}{
			{"anon", "", "-"},
			{"admin", auditToken(t, secret, "admin", "admin-sub-1"), "admin-sub-1"},
		} {
			logger, buf := newAuditLogger()
			s, hits := newAdminAuditServer(t, logger, http.StatusOK)
			rec := auditServe(s, http.MethodPost, tc.path, caller.auth, remote)
			if rec.Code != http.StatusNotFound {
				t.Fatalf("%s (%s): status=%d, want 404", tc.path, caller.name, rec.Code)
			}
			if *hits != 0 {
				t.Fatalf("%s (%s): chain hits=%d, want 0", tc.path, caller.name, *hits)
			}
			lines := auditLines(t, buf.String())
			if len(lines) != 1 {
				t.Fatalf("%s (%s): audit lines=%d, want 1; log=%s", tc.path, caller.name, len(lines), buf.String())
			}
			l := lines[0]
			if l["outcome"] != "denied_blocked" || l["status"] != float64(404) {
				t.Errorf("%s (%s): outcome=%v status=%v, want denied_blocked 404", tc.path, caller.name, l["outcome"], l["status"])
			}
			if l["route"] != tc.route {
				t.Errorf("%s (%s): route=%v, want %s", tc.path, caller.name, l["route"], tc.route)
			}
			if l["method"] != http.MethodPost || l["remote_addr"] != "203.0.113.7" {
				t.Errorf("%s (%s): method=%v remote_addr=%v", tc.path, caller.name, l["method"], l["remote_addr"])
			}
			if l["subject"] != caller.sub {
				t.Errorf("%s (%s): subject=%v, want %s", tc.path, caller.name, l["subject"], caller.sub)
			}
			// The line never carries the bearer token or the request body.
			if caller.auth != "" && strings.Contains(buf.String(), strings.TrimPrefix(caller.auth, "Bearer ")) {
				t.Errorf("%s (%s): audit log carries the bearer token", tc.path, caller.name)
			}
			if strings.Contains(buf.String(), "body-canary") {
				t.Errorf("%s (%s): audit log carries the request body", tc.path, caller.name)
			}
		}
	}
}

// Unrelated 404s and ungated routes produce no audit line at all.
func TestChainBlockedAudit_UnrelatedNotAudited(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	logger, buf := newAuditLogger()
	s, _ := newAdminAuditServer(t, logger, http.StatusOK)

	for _, p := range []string{
		"/api/chain/internals/x",
		"/api/chain/;x/internals",
		"/api/chain/;x/chain",
		"/api/chain/nope",
		"/api/nope/x",
	} {
		auditServe(s, http.MethodGet, p, "", "")
	}
	if n := len(auditLines(t, buf.String())); n != 0 {
		t.Fatalf("audit lines for unrelated or ungated requests=%d, want 0; log=%s", n, buf.String())
	}
}
