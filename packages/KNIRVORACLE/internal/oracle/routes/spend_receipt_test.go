package routes

import (
	"net/http"
	"strings"
	"testing"
)

// The receipt id is accepted only on a request that carries the valid internal token.
func TestSpendCaptureReceiptNeedsInternalToken(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", spendTestToken)
	mux := spendTestMux(t)
	body := `{"hold_id":"spend:conn-1","call_id":"call-1","receipt_id":"rcpt-0001","cost":"10"}`
	for name, token := range map[string]string{"no token": "", "bad token": "wrong", "token of the wrong size": spendTestToken + "x"} {
		if rec := spendPost(mux, "/oracle/v3/spend/capture", body, token); rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s: status %d, want 401", name, rec.Code)
		}
	}
}

// No receipt, no charge: a capture without a receipt id is refused before the hold is read.
func TestSpendCaptureRequiresReceiptID(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", spendTestToken)
	mux := spendTestMux(t)
	for name, body := range map[string]string{
		"absent": `{"hold_id":"spend:conn-1","call_id":"call-1","cost":"10"}`,
		"empty":  `{"hold_id":"spend:conn-1","call_id":"call-1","receipt_id":"","cost":"10"}`,
	} {
		rec := spendPost(mux, "/oracle/v3/spend/capture", body, spendTestToken)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "receipt") {
			t.Fatalf("%s: status %d body %q, want 400 naming the receipt", name, rec.Code, rec.Body.String())
		}
	}
}

// A malformed receipt id is refused with 400 and the value is not echoed back.
func TestSpendCaptureMalformedReceiptRefused(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", spendTestToken)
	mux := spendTestMux(t)
	for _, bad := range []string{"rcpt 1", "../rcpt", "-rcpt", "rcpt,1", "*", strings.Repeat("r", 129)} {
		body := `{"hold_id":"spend:conn-1","call_id":"call-1","receipt_id":"` + bad + `","cost":"10"}`
		rec := spendPost(mux, "/oracle/v3/spend/capture", body, spendTestToken)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("receipt %q: status %d, want 400", bad, rec.Code)
		}
		if strings.Contains(rec.Body.String(), bad) {
			t.Fatalf("receipt %q was echoed in the error: %q", bad, rec.Body.String())
		}
	}
}

// A well-formed receipt against a hold that was never opened is not found, not accepted.
func TestSpendCaptureValidReceiptUnknownHoldNotFound(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", spendTestToken)
	mux := spendTestMux(t)
	body := `{"hold_id":"spend:nope","call_id":"call-1","receipt_id":"rcpt-0001","cost":"10"}`
	if rec := spendPost(mux, "/oracle/v3/spend/capture", body, spendTestToken); rec.Code != http.StatusNotFound {
		t.Fatalf("status %d, want 404", rec.Code)
	}
}
