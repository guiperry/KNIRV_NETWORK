package routes

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/knirvcorp/knirvoracle/internal/oracle"
	"go.uber.org/zap"
)

const spendTicketPath = "/oracle/v3/spend/ticket"

const spendTicketBody = `{"hold_id":"spend:nope","ticket_id":"tkt-1","resource":"knirv://cortex/c1/stem/s1","action":"invoke","holder_pubkey":"02aa","audience":"gateway","max_spend_nrn":10,"max_uses":1}`

func TestSpendTicketRefusesWithoutInternalToken(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", spendTestToken)
	mux := spendTestMux(t)
	if rec := spendPost(mux, spendTicketPath, spendTicketBody, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("without token: status %d, want 401", rec.Code)
	}
	if rec := spendPost(mux, spendTicketPath, spendTicketBody, "wrong"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong token: status %d, want 401", rec.Code)
	}
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "")
	if rec := spendPost(mux, spendTicketPath, spendTicketBody, "anything"); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("no configured token: status %d, want 503", rec.Code)
	}
}

func TestSpendTicketMethodNotAllowed(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", spendTestToken)
	mux := spendTestMux(t)
	req := httptest.NewRequest(http.MethodGet, spendTicketPath, nil)
	req.Header.Set("X-KNIRV-Internal-Token", spendTestToken)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET: status %d, want 405", rec.Code)
	}
}

// A ticket request with no open hold is refused, and nothing is signed.
func TestSpendTicketUnknownHoldNotFound(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", spendTestToken)
	mux := spendTestMux(t)
	if rec := spendPost(mux, spendTicketPath, spendTicketBody, spendTestToken); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown hold: status %d, want 404 (%s)", rec.Code, rec.Body.String())
	}
}

func TestSpendTicketRejectsBadRequest(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", spendTestToken)
	mux := spendTestMux(t)
	bad := map[string]string{
		"not json":     `not json`,
		"no hold id":   `{"ticket_id":"tkt-1","resource":"r","action":"a","holder_pubkey":"02aa","audience":"g","max_spend_nrn":1,"max_uses":1}`,
		"negative ttl": `{"hold_id":"spend:x","ticket_id":"tkt-1","resource":"r","action":"a","holder_pubkey":"02aa","audience":"g","max_spend_nrn":1,"max_uses":1,"ttl_seconds":-1}`,
		"ttl too long": `{"hold_id":"spend:x","ticket_id":"tkt-1","resource":"r","action":"a","holder_pubkey":"02aa","audience":"g","max_spend_nrn":1,"max_uses":1,"ttl_seconds":301}`,
		"no ticket id": `{"hold_id":"spend:x","resource":"r","action":"a","holder_pubkey":"02aa","audience":"g","max_spend_nrn":1,"max_uses":1}`,
	}
	for name, body := range bad {
		if rec := spendPost(mux, spendTicketPath, body, spendTestToken); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400 (%s)", name, rec.Code, rec.Body.String())
		}
	}
}

// Fail closed: an Oracle with no root signer (so no root epoch) refuses to sign
// with 503, even for a well-formed request, and the 503 comes from the handler's
// own RootSigner() == nil branch. NewOracle always derives the root signer from
// the owner key, so a signer-less Oracle cannot be built through it; the zero
// oracle.Oracle value is in active mode (empty config) with no replication
// source, so RootSigner is nil without any production seam. The handler is called
// directly (not through the mux), so the standby gate cannot be what answers.
func TestSpendTicketFailsClosedWithoutRootSigner(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", spendTestToken)
	o := &oracle.Oracle{}
	if o.Mode() != oracle.ModeActive {
		t.Fatalf("test oracle mode %q, want active (the standby gate must not answer)", o.Mode())
	}
	if o.RootSigner() != nil {
		t.Fatal("test oracle unexpectedly has a root signer")
	}
	if _, err := o.RootEpoch(); !errors.Is(err, oracle.ErrRootEpochUnset) {
		t.Fatalf("RootEpoch error %v, want ErrRootEpochUnset", err)
	}
	r := NewOracleRoutes(o, zap.NewNop())
	req := httptest.NewRequest(http.MethodPost, spendTicketPath, strings.NewReader(spendTicketBody))
	req.Header.Set("X-KNIRV-Internal-Token", spendTestToken)
	rec := httptest.NewRecorder()
	r.handleSpendTicket(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("no root signer: status %d, want 503 (%s)", rec.Code, rec.Body.String())
	}
	if got := strings.TrimSpace(rec.Body.String()); got != "Root signer unavailable (fail closed)" {
		t.Fatalf("no root signer: body %q, want the handler's root-signer fail-closed message", got)
	}
}

// The active test Oracle (owner key configured) exposes the replication epoch as
// its root epoch.
func TestSpendTicketOracleHasRootEpoch(t *testing.T) {
	o := newTestOracleWithMode(t, oracle.ModeActive)
	epoch, err := o.RootEpoch()
	if err != nil {
		t.Fatalf("RootEpoch: %v", err)
	}
	if epoch == 0 {
		t.Fatal("RootEpoch returned 0 without an error")
	}
}
