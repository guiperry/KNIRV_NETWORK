package routes

// T-235 K1: the capture route accepts the signed receipt envelope.

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/knirvcorp/knirvoracle/internal/oracle"
	"github.com/knirvcorp/knirvoracle/internal/oracle/token"
	"go.uber.org/zap"
)

// refusingSource is a test-only ProviderKeySource that verifies nothing.
type refusingSource struct{}

func (refusingSource) VerifyProviderRecord([]byte, string, time.Time) (*token.ProviderRecord, error) {
	return nil, errors.New("test source refuses every record")
}

func signedRouteMux(t *testing.T) (*http.ServeMux, *OracleRoutes) {
	t.Helper()
	r := NewOracleRoutes(newTestOracleWithMode(t, oracle.ModeActive), zap.NewNop())
	mux := http.NewServeMux()
	r.RegisterRoutes(mux)
	return mux, r
}

func capturePost(mux *http.ServeMux, body string) *httptest.ResponseRecorder {
	return spendPost(mux, "/oracle/v3/spend/capture", body, spendTestToken)
}

// With a receipt object, the call id, receipt id and cost may not also be sent;
// with no record verifier wired the signed path is unavailable (503); with a
// verifier a malformed receipt is refused (403); and RequireSigned closes the
// bare receipt-id body.
func TestSpendCaptureSignedReceiptRoute(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", spendTestToken)
	mux, r := signedRouteMux(t)
	signed := `"receipt":{"envelope":"","signature":"","public_key":"","address":""},"directory_record":{}`

	if rec := capturePost(mux, `{"hold_id":"spend:conn-1","call_id":"call-1",`+signed+`}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("receipt with a call id: status %d, want 400", rec.Code)
	}
	if rec := capturePost(mux, `{"hold_id":"spend:conn-1",`+signed+`}`); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("no record verifier: status %d body %q, want 503", rec.Code, rec.Body.String())
	}
	if err := r.oracle.GetNRNToken().SetSpendReceiptPolicy(true, refusingSource{}); err != nil {
		t.Fatal(err)
	}
	if rec := capturePost(mux, `{"hold_id":"spend:conn-1",`+signed+`}`); rec.Code != http.StatusForbidden {
		t.Fatalf("malformed receipt: status %d body %q, want 403", rec.Code, rec.Body.String())
	}
	bare := capturePost(mux, `{"hold_id":"spend:conn-1","call_id":"call-1","receipt_id":"rcpt-0001","cost":"10"}`)
	if bare.Code != http.StatusBadRequest || !strings.Contains(bare.Body.String(), "signed delivery receipt") {
		t.Fatalf("bare id with RequireSigned: status %d body %q, want 400 naming the signed receipt", bare.Code, bare.Body.String())
	}
	if rec := spendPost(mux, "/oracle/v3/spend/capture", `{"hold_id":"spend:conn-1",`+signed+`}`, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("signed receipt without the internal token: status %d, want 401", rec.Code)
	}
}
