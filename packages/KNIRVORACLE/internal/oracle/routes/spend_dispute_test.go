package routes

import (
	"encoding/hex"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
	"github.com/knirvcorp/knirvoracle/internal/oracle/crypto"
	"github.com/knirvcorp/knirvoracle/internal/oracle/ledger"
	"github.com/knirvcorp/knirvoracle/internal/oracle/token"
)

// T-235 K2 route tests. Synthetic keys only.

// openK2Hold turns two-phase on, opens a Connection spend hold over the route
// and reserves one capture over the route; it returns the hold id.
func openK2Hold(t *testing.T, e *rentalEnv, conn string, capAmount, cost int64) string {
	t.Helper()
	if err := e.o.GetNRNToken().SetDisputeWindow(time.Hour); err != nil {
		t.Fatal(err)
	}
	holdID := token.SpendHoldIDForConnection(conn)
	hold, sig := e.signedHold(t, holdID, capAmount)
	body := string(mustJSON(t, map[string]any{"connection_id": conn, "hold_id": holdID, "hold": hold, "signature": sig}))
	if rec := e.do(http.MethodPost, "/oracle/v3/spend/hold", body); rec.Code != http.StatusOK {
		t.Fatalf("spend hold: %d %s", rec.Code, rec.Body.String())
	}
	capBody := string(mustJSON(t, map[string]any{"hold_id": holdID, "call_id": "c1", "receipt_id": "r1", "cost": big.NewInt(cost).String()}))
	if rec := e.do(http.MethodPost, "/oracle/v3/spend/capture", capBody); rec.Code != http.StatusOK {
		t.Fatalf("capture: %d %s", rec.Code, rec.Body.String())
	}
	return holdID
}

func k2Spent(t *testing.T, e *rentalEnv, holdID string) int64 {
	t.Helper()
	sh, err := e.o.GetNRNToken().GetSpendHold(holdID)
	if err != nil {
		t.Fatal(err)
	}
	return sh.Spent.Int64()
}

func signK2Dispute(t *testing.T, e *rentalEnv, kp *crypto.KeyPair, req token.SpendDisputeRequest) string {
	t.Helper()
	priv, err := hex.DecodeString(kp.PrivateKeyHex())
	if err != nil {
		t.Fatal(err)
	}
	payload, err := token.CanonicalSpendDispute(req)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	signed, err := knirvsigning.SignMessage(priv, knirvsigning.MessageEnvelope{
		SchemaVersion: knirvsigning.MessageSchemaVersion,
		Domain:        knirvsigning.RegistryDomain,
		Purpose:       token.PurposeSpendDispute,
		ChainID:       e.o.GetNRNToken().ChainID(),
		Nonce:         "dispute:" + req.ReceiptID,
		IssuedAtUnix:  now.Unix(),
		ExpiresAtUnix: now.Add(10 * time.Minute).Unix(),
		Payload:       payload,
	})
	if err != nil {
		t.Fatalf("sign dispute: %v", err)
	}
	return string(mustJSON(t, signed))
}

// The reconciler kind needs the internal token and a finding id, and carries no
// signature; with them it releases the reservation.
func TestReconcilerDisputeTokenOnly(t *testing.T) {
	e := newRentalEnv(t)
	holdID := openK2Hold(t, e, "k2-rec-conn", 100, 40)
	body := func(extra map[string]any) string {
		m := map[string]any{"kind": "reconciler", "hold_id": holdID, "call_id": "c1", "receipt_id": "r1", "reason_code": "overuse"}
		for k, v := range extra {
			m[k] = v
		}
		return string(mustJSON(t, m))
	}
	noTok := httptest.NewRequest(http.MethodPost, "/oracle/v3/spend/dispute", strings.NewReader(body(map[string]any{"finding_id": "f1"})))
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, noTok)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("dispute without token: %d, want 401", rec.Code)
	}
	if rec := e.do(http.MethodPost, "/oracle/v3/spend/dispute", body(nil)); rec.Code != http.StatusBadRequest {
		t.Fatalf("reconciler without finding id: %d, want 400", rec.Code)
	}
	if rec := e.do(http.MethodPost, "/oracle/v3/spend/dispute", body(map[string]any{"finding_id": "f1", "signature": "{}"})); rec.Code != http.StatusBadRequest {
		t.Fatalf("reconciler with a signature: %d, want 400", rec.Code)
	}
	if got := k2Spent(t, e, holdID); got != 40 {
		t.Fatalf("refused disputes changed Spent to %d", got)
	}
	if rec := e.do(http.MethodPost, "/oracle/v3/spend/dispute", body(map[string]any{"finding_id": "f1"})); rec.Code != http.StatusOK {
		t.Fatalf("reconciler dispute: %d %s", rec.Code, rec.Body.String())
	}
	if got := k2Spent(t, e, holdID); got != 0 {
		t.Fatalf("Spent after dispute = %d, want 0", got)
	}
}

// A payer dispute is never accepted on the internal token alone: it needs the
// payer's signature, and the signer must be the hold's operator (mutant x6).
func TestPayerDisputeNeedsSignature(t *testing.T) {
	e := newRentalEnv(t)
	holdID := openK2Hold(t, e, "k2-payer-conn", 100, 40)
	req := token.SpendDisputeRequest{HoldID: holdID, ReceiptID: "r1", CallID: "c1", ReasonCode: "not_delivered"}
	body := func(sig string) string {
		m := map[string]any{"kind": "payer", "hold_id": holdID, "call_id": "c1", "receipt_id": "r1", "reason_code": "not_delivered"}
		if sig != "" {
			m["signature"] = sig
		}
		return string(mustJSON(t, m))
	}
	if rec := e.do(http.MethodPost, "/oracle/v3/spend/dispute", body("")); rec.Code != http.StatusBadRequest {
		t.Fatalf("payer dispute without signature: %d, want 400", rec.Code)
	}
	other, err := crypto.GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	if rec := e.do(http.MethodPost, "/oracle/v3/spend/dispute", body(signK2Dispute(t, e, other, req))); rec.Code != http.StatusForbidden {
		t.Fatalf("payer dispute signed by a non-operator: %d, want 403", rec.Code)
	}
	if got := k2Spent(t, e, holdID); got != 40 {
		t.Fatalf("refused payer disputes changed Spent to %d", got)
	}
	if rec := e.do(http.MethodPost, "/oracle/v3/spend/dispute", body(signK2Dispute(t, e, e.renter, req))); rec.Code != http.StatusOK {
		t.Fatalf("payer dispute: %d %s", rec.Code, rec.Body.String())
	}
	if got := k2Spent(t, e, holdID); got != 0 {
		t.Fatalf("Spent after payer dispute = %d, want 0", got)
	}
	if rec := e.do(http.MethodPost, "/oracle/v3/spend/dispute", `{"kind":"court","hold_id":"x"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown kind: %d, want 400", rec.Code)
	}
}

// A new lease refuses a spend hold id that another path already opened, before
// any escrow moves (v2.1-R6 fix 2, mutant x11).
func TestRentalOpenRefusesForeignSpendHold(t *testing.T) {
	e := newRentalEnv(t)
	conn := "lease-foreign-conn"
	spendID := token.SpendHoldIDForConnection(conn)
	hold, sig := e.signedHold(t, spendID, 300)
	pre := string(mustJSON(t, map[string]any{"connection_id": conn, "hold_id": spendID, "hold": hold, "signature": sig}))
	if rec := e.do(http.MethodPost, "/oracle/v3/spend/hold", pre); rec.Code != http.StatusOK {
		t.Fatalf("pre-open spend hold: %d %s", rec.Code, rec.Body.String())
	}
	bal := e.balance()
	if rec := e.do(http.MethodPost, "/oracle/v3/rental/open", e.openBody(t, "lease-foreign", "rental:lease-foreign", 500, conn, 300)); rec.Code != http.StatusConflict {
		t.Fatalf("rental open over a foreign spend hold: %d, want 409: %s", rec.Code, rec.Body.String())
	}
	if got := e.balance(); got != bal {
		t.Fatalf("refused rental open moved money: %d, was %d", got, bal)
	}
	if _, err := e.o.GetNRNToken().GetHold("rental:lease-foreign"); err == nil {
		t.Fatal("refused rental open escrowed the deposit hold")
	}
	if sh, _ := e.o.GetNRNToken().GetSpendHold(spendID); sh.Class != ledger.SpendClassConnection {
		t.Fatalf("pre-opened hold class = %q, want connection", sh.Class)
	}
}

// The exact replay of the same lease is still accepted, and the lease's spend
// hold is opened with class stem_rental.
func TestRentalReplaySameLeaseAccepted(t *testing.T) {
	e := newRentalEnv(t)
	conn := "lease-replay-conn"
	body := e.openBody(t, "lease-replay", "rental:lease-replay", 500, conn, 300)
	if rec := e.do(http.MethodPost, "/oracle/v3/rental/open", body); rec.Code != http.StatusOK {
		t.Fatalf("open: %d %s", rec.Code, rec.Body.String())
	}
	bal := e.balance()
	if rec := e.do(http.MethodPost, "/oracle/v3/rental/open", body); rec.Code != http.StatusOK {
		t.Fatalf("replay of the same lease: %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if got := e.balance(); got != bal {
		t.Fatalf("replay moved money: %d, was %d", got, bal)
	}
	sh, err := e.o.GetNRNToken().GetSpendHold(token.SpendHoldIDForConnection(conn))
	if err != nil {
		t.Fatal(err)
	}
	if sh.Class != ledger.SpendClassStemRental {
		t.Fatalf("lease spend hold class = %q, want stem_rental", sh.Class)
	}
}

// A retry after a failed lease write (both holds opened, record not written) is
// accepted without moving money: the stem_rental hold is this lease's own.
func TestRentalRetryAfterHoldsOpened(t *testing.T) {
	e := newRentalEnv(t)
	conn := "lease-retry-conn"
	body := e.openBody(t, "lease-retry", "rental:lease-retry", 500, conn, 300)
	var parts struct {
		DepositHold      knirvsigning.BondHold `json:"deposit_hold"`
		DepositSignature string                `json:"deposit_signature"`
		SpendHold        knirvsigning.BondHold `json:"spend_hold"`
		SpendSignature   string                `json:"spend_signature"`
		SpendHoldID      string                `json:"spend_hold_id"`
	}
	if err := json.Unmarshal([]byte(body), &parts); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	var depSigned, spSigned knirvsigning.SignedMessage
	if err := json.Unmarshal([]byte(parts.DepositSignature), &depSigned); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(parts.SpendSignature), &spSigned); err != nil {
		t.Fatal(err)
	}
	tok := e.o.GetNRNToken()
	now := time.Now()
	if err := tok.RentalDepositHold("rental:lease-retry", parts.DepositHold, depSigned, now); err != nil {
		t.Fatalf("deposit hold: %v", err)
	}
	if err := tok.SpendHoldForClass(conn, parts.SpendHoldID, ledger.SpendClassStemRental, parts.SpendHold, spSigned, now); err != nil {
		t.Fatalf("spend hold: %v", err)
	}
	after := e.balance()
	if rec := e.do(http.MethodPost, "/oracle/v3/rental/open", body); rec.Code != http.StatusOK {
		t.Fatalf("retry open: status %d (%s), want 200", rec.Code, rec.Body.String())
	}
	if got := e.balance(); got != after {
		t.Fatalf("retry moved funds: %d, want %d", got, after)
	}
}
