package routes

import (
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	ethcrypto "github.com/ethereum/go-ethereum/crypto"
	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
	"github.com/knirvcorp/knirvoracle/internal/oracle"
	"github.com/knirvcorp/knirvoracle/internal/oracle/crypto"
	"github.com/knirvcorp/knirvoracle/internal/oracle/ledger"
	"github.com/knirvcorp/knirvoracle/internal/oracle/token"
	"go.uber.org/zap"
)

const rentalTestToken = "rental-test-internal-token"

// rentalEnv is a real Oracle behind the real route mux, with a funded renter.
type rentalEnv struct {
	o      *oracle.Oracle
	mux    *http.ServeMux
	renter *crypto.KeyPair
}

func newRentalEnv(t *testing.T) *rentalEnv {
	t.Helper()
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", rentalTestToken)
	o := newTestOracleWithMode(t, oracle.ModeActive)
	renter, err := crypto.GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.GetNRNToken().Mint(renter.Address, big.NewInt(1_000_000)); err != nil {
		t.Fatalf("mint: %v", err)
	}
	mux := http.NewServeMux()
	NewOracleRoutes(o, zap.NewNop()).RegisterRoutes(mux)
	return &rentalEnv{o: o, mux: mux, renter: renter}
}

// signedHold builds a renter-signed BondHold for holdID and returns it with the
// signature encoded as the routes expect (a JSON SignedMessage in a string).
func (e *rentalEnv) signedHold(t *testing.T, holdID string, amount int64) (knirvsigning.BondHold, string) {
	t.Helper()
	tok := e.o.GetNRNToken()
	expiry := time.Now().Add(time.Hour)
	hold := knirvsigning.BondHold{
		HoldID:         holdID,
		Operator:       e.renter.Address.String(),
		Amount:         big.NewInt(amount).String(),
		RootRegistryID: tok.RootRegistryID(),
		ExpiresAtUnix:  uint64(expiry.Unix()),
	}
	signed, err := knirvsigning.SignMessage(ethcrypto.FromECDSA(e.renter.PrivateKey), knirvsigning.MessageEnvelope{
		SchemaVersion: knirvsigning.MessageSchemaVersion,
		Domain:        knirvsigning.RegistryDomain,
		Purpose:       knirvsigning.PurposeBondHold,
		ChainID:       tok.ChainID(),
		Nonce:         "bond-hold:" + holdID,
		IssuedAtUnix:  time.Now().Unix(),
		ExpiresAtUnix: expiry.Unix(),
		Payload:       mustJSON(t, hold),
	})
	if err != nil {
		t.Fatalf("sign hold: %v", err)
	}
	return hold, string(mustJSON(t, signed))
}

// openBody is the open request for a lease with a deposit and a spend hold.
func (e *rentalEnv) openBody(t *testing.T, rentalID, depositID string, deposit int64, conn string, spendCap int64) string {
	t.Helper()
	dep, depSig := e.signedHold(t, depositID, deposit)
	body := map[string]any{
		"rental_id":         rentalID,
		"deposit_hold_id":   depositID,
		"deposit_hold":      dep,
		"deposit_signature": depSig,
	}
	if conn != "" {
		spendID := token.SpendHoldIDForConnection(conn)
		sp, spSig := e.signedHold(t, spendID, spendCap)
		body["connection_id"] = conn
		body["spend_hold_id"] = spendID
		body["spend_hold"] = sp
		body["spend_signature"] = spSig
	}
	return string(mustJSON(t, body))
}

func (e *rentalEnv) do(method, path, body string) *httptest.ResponseRecorder {
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
	}
	req.Header.Set("X-KNIRV-Internal-Token", rentalTestToken)
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	return rec
}

func (e *rentalEnv) balance() int64 {
	return e.o.GetNRNToken().GetBalance(e.renter.Address).Int64()
}

func decodeRental(t *testing.T, rec *httptest.ResponseRecorder) rentalView {
	t.Helper()
	var v rentalView
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("decode lease: %v (%s)", err, rec.Body.String())
	}
	return v
}

// The whole lease lifecycle over the real route mux: open (deposit + spend hold +
// record), execute (one capture with a delivery receipt), end (deposit back,
// remainder back, record ended), and the record survives a fresh route set.
func TestRentalLeaseLifecycleOverRoutes(t *testing.T) {
	e := newRentalEnv(t)
	start := e.balance()
	const deposit, spendCap, cost = 5000, 3000, 1200
	conn := "lease-1-conn"
	spendID := token.SpendHoldIDForConnection(conn)

	open := e.openBody(t, "lease-1", "rental:lease-1", deposit, conn, spendCap)
	rec := e.do(http.MethodPost, "/oracle/v3/rental/open", open)
	if rec.Code != http.StatusOK {
		t.Fatalf("open: status %d: %s", rec.Code, rec.Body.String())
	}
	v := decodeRental(t, rec)
	if v.Status != "active" || v.HoldID != "rental:lease-1" || v.SpendHoldID != spendID || v.Operator != e.renter.Address.String() {
		t.Fatalf("open record = %+v", v)
	}
	if got := e.balance(); got != start-deposit-spendCap {
		t.Fatalf("after open renter balance = %d, want %d", got, start-deposit-spendCap)
	}
	// The same open again is idempotent: same record, no second escrow.
	if rec := e.do(http.MethodPost, "/oracle/v3/rental/open", open); rec.Code != http.StatusOK {
		t.Fatalf("repeat open: status %d: %s", rec.Code, rec.Body.String())
	}
	if got := e.balance(); got != start-deposit-spendCap {
		t.Fatalf("repeat open moved money: balance %d", got)
	}

	// Execute: one call charged against the lease's spend hold with its receipt.
	capture := `{"hold_id":"` + spendID + `","call_id":"call-1","receipt_id":"rcpt-lease-0001","cost":"1200"}`
	if rec := e.do(http.MethodPost, "/oracle/v3/spend/capture", capture); rec.Code != http.StatusOK {
		t.Fatalf("capture: status %d: %s", rec.Code, rec.Body.String())
	}
	_ = e.do(http.MethodPost, "/oracle/v3/spend/capture", capture) // a repeat never charges twice
	// The same receipt on another call is refused (Q487 replay).
	replay := `{"hold_id":"` + spendID + `","call_id":"call-2","receipt_id":"rcpt-lease-0001","cost":"1"}`
	if rec := e.do(http.MethodPost, "/oracle/v3/spend/capture", replay); rec.Code != http.StatusConflict {
		t.Fatalf("receipt replay on another call: status %d, want 409: %s", rec.Code, rec.Body.String())
	}
	sh, err := e.o.GetNRNToken().GetSpendHold(spendID)
	if err != nil {
		t.Fatal(err)
	}
	if sh.Spent.Int64() != cost {
		t.Fatalf("spent = %s, want %d", sh.Spent, cost)
	}

	// End: deposit and uncaptured remainder go back; the record says ended.
	rec = e.do(http.MethodPost, "/oracle/v3/rental/end", `{"rental_id":"lease-1"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("end: status %d: %s", rec.Code, rec.Body.String())
	}
	if v := decodeRental(t, rec); v.Status != "ended" || v.ReleasedAt == 0 {
		t.Fatalf("end record = %+v", v)
	}
	if got := e.balance(); got != start-cost {
		t.Fatalf("after end renter balance = %d, want %d (only the captured cost is gone)", got, start-cost)
	}
	h, err := e.o.GetNRNToken().GetHold("rental:lease-1")
	if err != nil {
		t.Fatal(err)
	}
	if h.Status != ledger.BondStatusReleased {
		t.Fatalf("deposit hold status = %q, want released", h.Status)
	}
	if sh, _ := e.o.GetNRNToken().GetSpendHold(spendID); sh.Status != ledger.SpendStatusSettled {
		t.Fatalf("spend hold status = %q, want settled", sh.Status)
	}
	// Ending again changes nothing.
	if rec := e.do(http.MethodPost, "/oracle/v3/rental/end", `{"rental_id":"lease-1"}`); rec.Code != http.StatusOK {
		t.Fatalf("repeat end: status %d: %s", rec.Code, rec.Body.String())
	}
	if got := e.balance(); got != start-cost {
		t.Fatalf("repeat end moved money: balance %d", got)
	}

	// The record is persisted: a fresh route set reads it from the data directory.
	fresh := http.NewServeMux()
	NewOracleRoutes(e.o, zap.NewNop()).RegisterRoutes(fresh)
	req := httptest.NewRequest(http.MethodGet, "/oracle/v3/rental/lease-1", nil)
	req.Header.Set("X-KNIRV-Internal-Token", rentalTestToken)
	got := httptest.NewRecorder()
	fresh.ServeHTTP(got, req)
	if got.Code != http.StatusOK {
		t.Fatalf("get after reopen: status %d: %s", got.Code, got.Body.String())
	}
	if v := decodeRental(t, got); v.Status != "ended" || v.SpendHoldID != spendID {
		t.Fatalf("persisted record = %+v", v)
	}
}

// Refusals fail closed and move no money.
func TestRentalRoutesRefuseAndFailClosed(t *testing.T) {
	e := newRentalEnv(t)
	start := e.balance()

	// Unknown lease: end and get are not found.
	if rec := e.do(http.MethodPost, "/oracle/v3/rental/end", `{"rental_id":"nope"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("end unknown: status %d, want 404", rec.Code)
	}
	if rec := e.do(http.MethodGet, "/oracle/v3/rental/nope", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("get unknown: status %d, want 404", rec.Code)
	}

	// A deposit hold without the rental prefix is refused by the token: no record.
	if rec := e.do(http.MethodPost, "/oracle/v3/rental/open", e.openBody(t, "lease-x", "bond:not-a-rental", 100, "", 0)); rec.Code != http.StatusBadRequest {
		t.Fatalf("non-rental deposit: status %d, want 400: %s", rec.Code, rec.Body.String())
	}
	if rec := e.do(http.MethodGet, "/oracle/v3/rental/lease-x", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("refused open left a record: status %d", rec.Code)
	}

	// An unsigned deposit (no hold) is refused.
	if rec := e.do(http.MethodPost, "/oracle/v3/rental/open", `{"rental_id":"lease-u","deposit_hold_id":"rental:u","deposit_hold":{},"deposit_signature":"{}"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("unsigned deposit: status %d, want 400", rec.Code)
	}

	// A spend hold signed for another renter is refused before any escrow.
	dep, depSig := e.signedHold(t, "rental:mix", 100)
	other := dep
	other.Operator = "not-the-renter"
	mixed := string(mustJSON(t, map[string]any{
		"rental_id": "lease-mix", "deposit_hold_id": "rental:mix", "deposit_hold": dep, "deposit_signature": depSig,
		"connection_id": "mix-conn", "spend_hold_id": token.SpendHoldIDForConnection("mix-conn"), "spend_hold": other, "spend_signature": depSig,
	}))
	if rec := e.do(http.MethodPost, "/oracle/v3/rental/open", mixed); rec.Code != http.StatusBadRequest {
		t.Fatalf("mixed renters: status %d, want 400", rec.Code)
	}
	if got := e.balance(); got != start {
		t.Fatalf("refusals moved money: balance %d, want %d", got, start)
	}

	// A hold that already backs a lease cannot back a second one, even ended.
	if rec := e.do(http.MethodPost, "/oracle/v3/rental/open", e.openBody(t, "lease-a", "rental:shared", 100, "", 0)); rec.Code != http.StatusOK {
		t.Fatalf("open lease-a: status %d: %s", rec.Code, rec.Body.String())
	}
	if rec := e.do(http.MethodPost, "/oracle/v3/rental/open", e.openBody(t, "lease-b", "rental:shared", 100, "", 0)); rec.Code != http.StatusConflict {
		t.Fatalf("hold reuse: status %d, want 409", rec.Code)
	}
	if got := e.balance(); got != start-100 {
		t.Fatalf("hold reuse moved money: balance %d, want %d", got, start-100)
	}
	// The used deposit hold with a NEW spend hold is refused the same way, before
	// any escrow moves: no new spend hold, the deposit hold unchanged, no lease
	// row, and every file in the Oracle data dir unchanged byte for byte.
	dataDir := filepath.Dir(e.o.RentalStorePath())
	filesBefore := readDataDir(t, dataDir)
	holdBefore, err := e.o.GetNRNToken().GetHold("rental:shared")
	if err != nil {
		t.Fatalf("get shared hold: %v", err)
	}
	reuseSpendID := token.SpendHoldIDForConnection("lease-b2-conn")
	if rec := e.do(http.MethodPost, "/oracle/v3/rental/open", e.openBody(t, "lease-b2", "rental:shared", 100, "lease-b2-conn", 50)); rec.Code != http.StatusConflict {
		t.Fatalf("hold reuse with a new spend hold: status %d, want 409: %s", rec.Code, rec.Body.String())
	}
	if got := e.balance(); got != start-100 {
		t.Fatalf("hold reuse with a new spend hold moved money: balance %d, want %d", got, start-100)
	}
	if sh, err := e.o.GetNRNToken().GetSpendHold(reuseSpendID); err == nil {
		t.Fatalf("hold reuse opened a spend hold: %+v", sh)
	}
	holdAfter, err := e.o.GetNRNToken().GetHold("rental:shared")
	if err != nil {
		t.Fatalf("get shared hold after reuse: %v", err)
	}
	if string(mustJSON(t, holdAfter)) != string(mustJSON(t, holdBefore)) {
		t.Fatalf("hold reuse changed the deposit hold: %+v, was %+v", holdAfter, holdBefore)
	}
	if rec := e.do(http.MethodGet, "/oracle/v3/rental/lease-b2", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("hold reuse recorded a lease: status %d, want 404", rec.Code)
	}
	if filesAfter := readDataDir(t, dataDir); !reflect.DeepEqual(filesAfter, filesBefore) {
		t.Fatalf("hold reuse changed the Oracle data dir")
	}

	// Without the internal token every rental route refuses.
	for _, path := range []string{"/oracle/v3/rental/open", "/oracle/v3/rental/end"} {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`))
		rec := httptest.NewRecorder()
		e.mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s without token: status %d, want 401", path, rec.Code)
		}
	}
	// GET is token-gated too: an existing lease is not readable without it.
	getReq := httptest.NewRequest(http.MethodGet, "/oracle/v3/rental/lease-a", nil)
	getRec := httptest.NewRecorder()
	e.mux.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusUnauthorized {
		t.Fatalf("GET lease without token: status %d, want 401", getRec.Code)
	}
}

// A store that cannot be read fails every rental route closed before money moves.
func TestRentalRoutesFailClosedOnStoreError(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", rentalTestToken)
	o := newTestOracleWithMode(t, oracle.ModeActive)
	if err := os.WriteFile(o.RentalStorePath(), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	renter, err := crypto.GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.GetNRNToken().Mint(renter.Address, big.NewInt(1_000)); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	NewOracleRoutes(o, zap.NewNop()).RegisterRoutes(mux)
	e := &rentalEnv{o: o, mux: mux, renter: renter}

	if rec := e.do(http.MethodPost, "/oracle/v3/rental/open", e.openBody(t, "lease-s", "rental:s", 100, "", 0)); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("open with broken store: status %d, want 503: %s", rec.Code, rec.Body.String())
	}
	if rec := e.do(http.MethodPost, "/oracle/v3/rental/end", `{"rental_id":"lease-s"}`); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("end with broken store: status %d, want 503", rec.Code)
	}
	if got := e.balance(); got != 1_000 {
		t.Fatalf("broken store moved money: balance %d", got)
	}
}

// readDataDir returns every regular file under dir with its bytes, so a test can
// prove a refused request left the persisted state untouched.
func readDataDir(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files[path] = string(b)
		return nil
	})
	if err != nil {
		t.Fatalf("read data dir: %v", err)
	}
	return files
}
