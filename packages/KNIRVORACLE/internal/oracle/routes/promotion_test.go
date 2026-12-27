package routes

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/knirvcorp/knirvoracle/internal/oracle"
	"github.com/knirvcorp/knirvoracle/internal/oracle/promotion"
	"go.uber.org/zap"
)

// T-222 E3a route tests. Synthetic values only.

func promotionBody(t *testing.T) []byte {
	t.Helper()
	r, err := promotion.NewRecord("knirv-testnet", "knirv-oracle-1", "knirv1testowneraddress", 7, 1234,
		strings.Repeat("ab", 32), strings.Repeat("cd", 32), time.Unix(1765000000, 0), promotion.DefaultVetoWindow)
	if err != nil {
		t.Fatalf("NewRecord: %v", err)
	}
	b, err := promotion.Encode(r)
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	return b
}

func postPromotion(mux http.Handler, path, token string, body []byte) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	mux.ServeHTTP(rec, req)
	return rec
}

func TestPromotionSubmitRouteIsInternalAndTokenGated(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "")
	t.Setenv("KNIRV_VERIFIER_REGISTRATION_TOKEN", "s3cret")
	r := NewOracleRoutes(newTestOracleWithMode(t, oracle.ModeStandby), zap.NewNop())
	internal := map[string]bool{}
	for _, p := range r.InternalRoutePatterns() {
		internal[p] = true
	}
	if !internal[promotionSubmitPath] || !internal[promotionCancelPath] {
		t.Fatal("promotion submit/cancel are not in the internal-only table")
	}
	public := http.NewServeMux()
	r.RegisterRoutes(public)
	if rec := postPromotion(public, promotionSubmitPath, "s3cret", promotionBody(t)); rec.Code != http.StatusForbidden {
		t.Fatalf("submit on the public listener: status %d, want 403", rec.Code)
	}
	mux := http.NewServeMux()
	r.RegisterInternalRoutes(mux)
	if rec := postPromotion(mux, promotionSubmitPath, "", promotionBody(t)); rec.Code != http.StatusForbidden {
		t.Fatalf("submit without token: status %d, want 403", rec.Code)
	}
	if rec := postPromotion(mux, promotionCancelPath, "", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("cancel without token: status %d, want 403", rec.Code)
	}
	// With the token, a standby with no verified mirror refuses (409) and
	// stores nothing.
	rec := postPromotion(mux, promotionSubmitPath, "s3cret", promotionBody(t))
	if rec.Code != http.StatusConflict {
		t.Fatalf("submit on a standby with no mirror: status %d (%s), want 409", rec.Code, rec.Body.String())
	}
	if st := r.oracle.PromotionStatus(); st.State != "none" {
		t.Fatalf("a refused submit changed the state: %+v", st)
	}
}

func TestPromotionSubmitRefusedOnActive(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "")
	t.Setenv("KNIRV_VERIFIER_REGISTRATION_TOKEN", "s3cret")
	r := NewOracleRoutes(newTestOracleWithMode(t, oracle.ModeActive), zap.NewNop())
	mux := http.NewServeMux()
	r.RegisterInternalRoutes(mux)
	rec := postPromotion(mux, promotionSubmitPath, "s3cret", promotionBody(t))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "only a standby") {
		t.Fatalf("submit on an active node: status %d (%s), want 409 only-a-standby", rec.Code, rec.Body.String())
	}
}

func TestPromotionSubmitRejectsMalformedRecord(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "")
	t.Setenv("KNIRV_VERIFIER_REGISTRATION_TOKEN", "s3cret")
	r := NewOracleRoutes(newTestOracleWithMode(t, oracle.ModeStandby), zap.NewNop())
	mux := http.NewServeMux()
	r.RegisterInternalRoutes(mux)
	bad := bytes.Replace(promotionBody(t), []byte(`{`), []byte(`{"bogus":1,`), 1)
	if rec := postPromotion(mux, promotionSubmitPath, "s3cret", bad); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field: status %d, want 400", rec.Code)
	}
}

func TestPromotionStatusServedOnStandby(t *testing.T) {
	inst := newTestOracleWithMode(t, oracle.ModeStandby)
	r := NewOracleRoutes(inst, zap.NewNop())
	mux := http.NewServeMux()
	r.RegisterRoutes(mux)
	h := Guard(inst.Mode(), mux)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, promotionStatusPath, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status on standby: status %d (%s), want 200", rec.Code, rec.Body.String())
	}
	var st oracle.PromotionStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if st.State != "none" || st.ReadyToSwap {
		t.Fatalf("status = %+v, want none and not ready", st)
	}
}

func TestPromotionErrorStatusMapping(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want int
	}{
		{oracle.ErrNoValidatorSet, http.StatusServiceUnavailable},
		{oracle.ErrPromotionNotStandby, http.StatusConflict},
		{oracle.ErrPromotionDiverged, http.StatusConflict},
		{promotion.ErrPromotionPending, http.StatusConflict},
		{promotion.ErrReplay, http.StatusBadRequest},
		{promotion.ErrStaleRecord, http.StatusBadRequest},
	} {
		if got := promotionErrorStatus(tc.err); got != tc.want {
			t.Fatalf("promotionErrorStatus(%v) = %d, want %d", tc.err, got, tc.want)
		}
	}
}
