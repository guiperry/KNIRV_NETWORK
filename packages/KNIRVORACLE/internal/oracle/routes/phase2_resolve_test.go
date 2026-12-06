package routes

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/knirvcorp/knirvoracle/internal/oracle"
	"go.uber.org/zap"
)

// FINDINGS H3: the violation resolution route is internal-only and token-gated.
func TestPhase2ResolveRouteIsInternalAndTokenGated(t *testing.T) {
	r := NewOracleRoutes(newTestOracleWithMode(t, oracle.ModeActive), zap.NewNop())
	internal := false
	for _, p := range r.InternalRoutePatterns() {
		if p == "/oracle/v3/authority/resolve" {
			internal = true
		}
	}
	if !internal {
		t.Fatal("resolve route is not in the internal-only table")
	}
	mux := http.NewServeMux()
	r.RegisterInternalRoutes(mux)
	post := func(token string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/oracle/v3/authority/resolve", strings.NewReader(`{"key":"nope","resolved_by":"op","reason":"x"}`))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		mux.ServeHTTP(rec, req)
		return rec
	}
	t.Setenv("KNIRV_VERIFIER_REGISTRATION_TOKEN", "")
	if rec := post("anything"); rec.Code != http.StatusForbidden {
		t.Fatalf("unset token: status %d, want 403", rec.Code)
	}
	t.Setenv("KNIRV_VERIFIER_REGISTRATION_TOKEN", "s3cret")
	if rec := post("wrong"); rec.Code != http.StatusForbidden {
		t.Fatalf("wrong token: status %d, want 403", rec.Code)
	}
	if rec := post("s3cret"); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "not found") {
		t.Fatalf("unknown violation: status %d body %s", rec.Code, rec.Body.String())
	}

	// The public listener refuses it.
	pub := http.NewServeMux()
	r.RegisterRoutes(pub)
	rec := httptest.NewRecorder()
	pub.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/oracle/v3/authority/resolve", strings.NewReader("{}")))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("public listener: status %d, want 403", rec.Code)
	}
}
