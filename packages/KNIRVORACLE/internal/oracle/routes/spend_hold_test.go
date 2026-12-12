package routes

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/knirvcorp/knirvoracle/internal/oracle"
	"go.uber.org/zap"
)

const spendTestToken = "spend-hold-test-internal-token"

var spendRoutePaths = []string{"/oracle/v3/spend/hold", "/oracle/v3/spend/capture", "/oracle/v3/spend/close"}

func spendTestMux(t *testing.T) *http.ServeMux {
	t.Helper()
	r := NewOracleRoutes(newTestOracleWithMode(t, oracle.ModeActive), zap.NewNop())
	mux := http.NewServeMux()
	r.RegisterRoutes(mux)
	return mux
}

func spendPost(mux *http.ServeMux, path, body, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	if token != "" {
		req.Header.Set("X-KNIRV-Internal-Token", token)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

// Without the internal token every spend route refuses; with no token configured the
// route fails closed (503) rather than serving.
func TestSpendRoutesRefuseWithoutInternalToken(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", spendTestToken)
	mux := spendTestMux(t)
	for _, path := range spendRoutePaths {
		if rec := spendPost(mux, path, `{}`, ""); rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s without token: status %d, want 401", path, rec.Code)
		}
		if rec := spendPost(mux, path, `{}`, "wrong"); rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s with wrong token: status %d, want 401", path, rec.Code)
		}
	}
}

func TestSpendRoutesFailClosedWhenTokenUnset(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "")
	mux := spendTestMux(t)
	for _, path := range spendRoutePaths {
		if rec := spendPost(mux, path, `{}`, "anything"); rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s with no configured token: status %d, want 503", path, rec.Code)
		}
	}
}

// An unsigned or malformed hold is refused before any escrow moves.
func TestSpendHoldRefusesUnsignedHold(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", spendTestToken)
	mux := spendTestMux(t)
	body := `{"connection_id":"conn-1","hold_id":"spend:conn-1","hold":{},"signature":"{}"}`
	if rec := spendPost(mux, "/oracle/v3/spend/hold", body, spendTestToken); rec.Code != http.StatusBadRequest {
		t.Fatalf("unsigned hold: status %d, want 400", rec.Code)
	}
	if rec := spendPost(mux, "/oracle/v3/spend/hold", `{"connection_id":"conn-1","hold_id":"spend:conn-1","hold":{},"signature":"not json"}`, spendTestToken); rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed signature: status %d, want 400", rec.Code)
	}
}

// A capture or close against a hold that was never opened is not found.
func TestSpendCaptureAndCloseUnknownHoldNotFound(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", spendTestToken)
	mux := spendTestMux(t)
	capture := `{"hold_id":"spend:nope","call_id":"call-1","receipt_id":"rcpt-0001","cost":"10"}`
	if rec := spendPost(mux, "/oracle/v3/spend/capture", capture, spendTestToken); rec.Code != http.StatusNotFound {
		t.Fatalf("capture on unknown hold: status %d, want 404", rec.Code)
	}
	if rec := spendPost(mux, "/oracle/v3/spend/close", `{"hold_id":"spend:nope"}`, spendTestToken); rec.Code != http.StatusNotFound {
		t.Fatalf("close on unknown hold: status %d, want 404", rec.Code)
	}
}

// A cost that is not a non-negative base-10 integer is refused before the token is touched.
func TestSpendCaptureRejectsBadCost(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", spendTestToken)
	mux := spendTestMux(t)
	for _, cost := range []string{"abc", "-1", "1.5", ""} {
		body := `{"hold_id":"spend:conn-1","call_id":"call-1","receipt_id":"rcpt-0001","cost":"` + cost + `"}`
		if rec := spendPost(mux, "/oracle/v3/spend/capture", body, spendTestToken); rec.Code != http.StatusBadRequest {
			t.Fatalf("cost %q: status %d, want 400", cost, rec.Code)
		}
	}
}
