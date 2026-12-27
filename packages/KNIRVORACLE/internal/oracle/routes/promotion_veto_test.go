package routes

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/knirvcorp/knirvoracle/internal/oracle"
	"go.uber.org/zap"
)

// T-833 veto route tests. Synthetic values only.

func postVeto(mux http.Handler, token string, body []byte) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, promotionVetoPath, bytes.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	mux.ServeHTTP(rec, req)
	return rec
}

func TestPromotionVetoRouteIsInternalAndTokenGated(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "")
	t.Setenv("KNIRV_VERIFIER_REGISTRATION_TOKEN", "s3cret")
	r := NewOracleRoutes(newTestOracleWithMode(t, oracle.ModeStandby), zap.NewNop())
	internal := map[string]bool{}
	for _, p := range r.InternalRoutePatterns() {
		internal[p] = true
	}
	if !internal[promotionVetoPath] {
		t.Fatal("the veto route is not in the internal-only table")
	}
	public := http.NewServeMux()
	r.RegisterRoutes(public)
	if rec := postVeto(public, "s3cret", []byte(`{}`)); rec.Code != http.StatusForbidden {
		t.Fatalf("veto on the public listener: status %d, want 403", rec.Code)
	}
	mux := http.NewServeMux()
	r.RegisterInternalRoutes(mux)
	if rec := postVeto(mux, "", []byte(`{}`)); rec.Code != http.StatusForbidden {
		t.Fatalf("veto without operator token: status %d, want 403", rec.Code)
	}
}

func TestPromotionVetoRouteMethodAndBodyChecks(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "")
	t.Setenv("KNIRV_VERIFIER_REGISTRATION_TOKEN", "s3cret")
	r := NewOracleRoutes(newTestOracleWithMode(t, oracle.ModeStandby), zap.NewNop())
	mux := http.NewServeMux()
	r.RegisterInternalRoutes(mux)

	get := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, promotionVetoPath, nil)
	req.Header.Set("Authorization", "Bearer s3cret")
	mux.ServeHTTP(get, req)
	if get.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET veto: status %d, want 405", get.Code)
	}
	if rec := postVeto(mux, "s3cret", []byte(`{"envelope":`)); rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed veto body: status %d, want 400", rec.Code)
	}
	if rec := postVeto(mux, "s3cret", []byte(`{"unknown":1}`)); rec.Code != http.StatusBadRequest {
		t.Fatalf("veto body with unknown field: status %d, want 400", rec.Code)
	}
	if rec := postVeto(mux, "s3cret", []byte(`{} {}`)); rec.Code != http.StatusBadRequest {
		t.Fatalf("veto body with trailing data: status %d, want 400", rec.Code)
	}
	big := bytes.Repeat([]byte("a"), maxPromotionVetoBytes+1)
	if rec := postVeto(mux, "s3cret", big); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversize veto body: status %d, want 413", rec.Code)
	}
}

func TestPromotionVetoWithNoPendingRecordRefusesAndStoresNothing(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "")
	t.Setenv("KNIRV_VERIFIER_REGISTRATION_TOKEN", "s3cret")
	r := NewOracleRoutes(newTestOracleWithMode(t, oracle.ModeStandby), zap.NewNop())
	mux := http.NewServeMux()
	r.RegisterInternalRoutes(mux)
	// An empty but well-formed SignedMessage: no pending record, so the veto is
	// refused before any signature is read (409), and no state changes.
	rec := postVeto(mux, "s3cret", []byte(`{}`))
	if rec.Code != http.StatusConflict {
		t.Fatalf("veto with no pending record: status %d (%s), want 409", rec.Code, rec.Body.String())
	}
	if st := r.oracle.PromotionStatus(); st.State != "none" {
		t.Fatalf("a refused veto changed the state: %+v", st)
	}
}
