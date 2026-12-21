package token

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"sync"
	"testing"
	"time"

	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
	"github.com/knirvcorp/knirvoracle/internal/oracle/crypto"
	"github.com/knirvcorp/knirvoracle/internal/oracle/ledger"
)

// T-235 K2: two-phase capture and dispute window. Every key here is synthetic,
// generated per test; no real key or vault is touched.

const k2Window = time.Hour

// newK2Env is a bond test env with the dispute window set (two-phase on).
func newK2Env(t *testing.T) *bondTestEnv {
	t.Helper()
	env := newBondTestEnv(t)
	if err := env.nrn.SetDisputeWindow(k2Window); err != nil {
		t.Fatalf("set dispute window: %v", err)
	}
	return env
}

// splitTotals is the sum of the four pooled split balances.
func splitTotals(n *NRN) *big.Int {
	sum := big.NewInt(0)
	for _, role := range []string{"burn", "publisher", "host", "proctor"} {
		sum.Add(sum, n.GetBalance(spendSplitAddr(role)))
	}
	return sum
}

// signDispute signs a payer dispute with kp through the SDK canonical path.
func signDispute(t *testing.T, n *NRN, kp *crypto.KeyPair, req SpendDisputeRequest, now time.Time) knirvsigning.SignedMessage {
	t.Helper()
	priv, err := hex.DecodeString(kp.PrivateKeyHex())
	if err != nil {
		t.Fatal(err)
	}
	payload, err := CanonicalSpendDispute(req)
	if err != nil {
		t.Fatal(err)
	}
	signed, err := knirvsigning.SignMessage(priv, knirvsigning.MessageEnvelope{
		SchemaVersion: knirvsigning.MessageSchemaVersion,
		Domain:        knirvsigning.RegistryDomain,
		Purpose:       PurposeSpendDispute,
		ChainID:       n.ChainID(),
		Nonce:         "dispute:" + req.ReceiptID,
		IssuedAtUnix:  now.Unix(),
		ExpiresAtUnix: now.Add(10 * time.Minute).Unix(),
		Payload:       payload,
	})
	if err != nil {
		t.Fatalf("sign dispute: %v", err)
	}
	return signed
}

func k2Req(holdID, call, receipt string) SpendDisputeRequest {
	return SpendDisputeRequest{HoldID: holdID, ReceiptID: receipt, CallID: call, ReasonCode: "not_delivered"}
}

func mustSpent(t *testing.T, n *NRN, holdID string, want int64) *SpendHoldView {
	t.Helper()
	sh, err := n.GetSpendHold(holdID)
	if err != nil {
		t.Fatal(err)
	}
	if sh.Spent.Cmp(big.NewInt(want)) != 0 {
		t.Fatalf("Spent = %s, want %d", sh.Spent, want)
	}
	return sh
}

// A capture reserves: Spent rises, the reservation is recorded with its
// maturity, and nothing is paid out or burned (mutant s1).
func TestCaptureReservesNoPayout(t *testing.T) {
	env := newK2Env(t)
	now := time.Now()
	holdID := env.openSpendHold(t, "k2-reserve", 100, now.Add(2*time.Hour))
	escrow := bondEscrowAddress(holdID)
	supply := new(big.Int).Set(env.nrn.TotalSupply())
	before := len(env.recorded)
	if err := env.nrn.CaptureWithReceipt(holdID, "c1", "r1", big.NewInt(40), now); err != nil {
		t.Fatalf("capture: %v", err)
	}
	if got := splitTotals(env.nrn); got.Sign() != 0 {
		t.Fatalf("split pools received %s at capture, want 0 (two-phase pays nothing)", got)
	}
	if env.nrn.TotalSupply().Cmp(supply) != 0 {
		t.Fatalf("supply changed at capture: %s, was %s", env.nrn.TotalSupply(), supply)
	}
	if got := env.nrn.GetBalance(escrow); got.Cmp(big.NewInt(100)) != 0 {
		t.Fatalf("escrow = %s, want 100 (the cost stays in the escrow)", got)
	}
	sh := mustSpent(t, env.nrn, holdID, 40)
	res, ok := sh.Reserved["c1"]
	if !ok || res.Cost.Cmp(big.NewInt(40)) != 0 || res.ReceiptID != "r1" || res.Disputed {
		t.Fatalf("reservation = %+v (ok=%v), want cost 40 receipt r1 undisputed", res, ok)
	}
	if want := uint64(now.Unix()) + uint64(k2Window/time.Second); res.MaturesAtUnix != want {
		t.Fatalf("matures_at = %d, want %d", res.MaturesAtUnix, want)
	}
	added := env.recorded[before:]
	if len(added) != 1 || added[0].Kind != ledger.KindSpendReserve {
		t.Fatalf("records at capture = %v, want one spend_reserve", kindsOf(added))
	}
}

func kindsOf(recs []ledger.Record) []string {
	out := make([]string, 0, len(recs))
	for _, r := range recs {
		out = append(out, r.Kind)
	}
	return out
}

// Without a dispute window the one-phase capture is unchanged (K2 is dormant
// until the window is configured).
func TestLegacyCaptureUnchangedWhenWindowUnset(t *testing.T) {
	env := newBondTestEnv(t)
	holdID := env.openSpendHold(t, "k2-legacy", 100, time.Now().Add(time.Hour))
	if err := env.nrn.CaptureWithReceipt(holdID, "c1", "r1", big.NewInt(40), time.Now()); err != nil {
		t.Fatalf("capture: %v", err)
	}
	if got := splitTotals(env.nrn); got.Cmp(big.NewInt(40)) != 0 { // burn, publisher, host, proctor
		t.Fatalf("split pools = %s, want 40 (one-phase pays at capture)", got)
	}
	sh := mustSpent(t, env.nrn, holdID, 40)
	if len(sh.Reserved) != 0 {
		t.Fatalf("one-phase capture reserved: %+v", sh.Reserved)
	}
}

// The window is required and positive; 0, a negative and a sub-second window
// are refused and leave the token one-phase (mutant s13).
func TestDisputeWindowZeroRefusedAtStartup(t *testing.T) {
	env := newBondTestEnv(t)
	for _, w := range []time.Duration{0, -time.Second, 1500 * time.Millisecond} {
		if err := env.nrn.SetDisputeWindow(w); !errors.Is(err, ErrDisputeWindowInvalid) {
			t.Fatalf("SetDisputeWindow(%s) = %v, want ErrDisputeWindowInvalid", w, err)
		}
	}
	if env.nrn.spendDisputeWindowSecs != 0 {
		t.Fatalf("a refused window was stored: %d", env.nrn.spendDisputeWindowSecs)
	}
}

// A reservation is disputed by its receipt id, so a two-phase capture needs one.
func TestReserveNeedsReceipt(t *testing.T) {
	env := newK2Env(t)
	holdID := env.openSpendHold(t, "k2-norcpt", 100, time.Now().Add(time.Hour))
	if err := env.nrn.Capture(holdID, "c1", big.NewInt(10), time.Now()); !errors.Is(err, ErrSpendReceiptRequired) {
		t.Fatalf("receipt-less two-phase capture = %v, want ErrSpendReceiptRequired", err)
	}
	mustSpent(t, env.nrn, holdID, 0)
}

// A payer dispute inside the window releases the cost back to the hold's free
// allowance (mutant s3).
func TestDisputeInWindowReleases(t *testing.T) {
	env := newK2Env(t)
	now := time.Now()
	holdID := env.openSpendHold(t, "k2-release", 100, now.Add(2*time.Hour))
	if err := env.nrn.CaptureWithReceipt(holdID, "c1", "r1", big.NewInt(60), now); err != nil {
		t.Fatal(err)
	}
	req := k2Req(holdID, "c1", "r1")
	if err := env.nrn.DisputeByPayer(req, signDispute(t, env.nrn, env.operatorKP, req, now), now); err != nil {
		t.Fatalf("dispute in window: %v", err)
	}
	sh := mustSpent(t, env.nrn, holdID, 0)
	if !sh.Reserved["c1"].Disputed {
		t.Fatalf("reservation not marked disputed: %+v", sh.Reserved["c1"])
	}
	// The released 60 is spendable again: a full-cap reservation now fits.
	if err := env.nrn.CaptureWithReceipt(holdID, "c2", "r2", big.NewInt(100), now); err != nil {
		t.Fatalf("capture after release: %v", err)
	}
}

// After matures_at a dispute is refused and nothing changes (mutant s2).
func TestDisputeAfterWindowRefused(t *testing.T) {
	env := newK2Env(t)
	now := time.Now()
	holdID := env.openSpendHold(t, "k2-late", 100, now.Add(3*time.Hour))
	if err := env.nrn.CaptureWithReceipt(holdID, "c1", "r1", big.NewInt(30), now); err != nil {
		t.Fatal(err)
	}
	late := now.Add(k2Window + 2*time.Second)
	before := len(env.recorded)
	if err := env.nrn.DisputeByReconciler(k2Req(holdID, "c1", "r1"), late); !errors.Is(err, ErrDisputeWindowClosed) {
		t.Fatalf("late dispute = %v, want ErrDisputeWindowClosed", err)
	}
	// The last second of the window is still inside it.
	edge := now.Add(k2Window)
	mustSpent(t, env.nrn, holdID, 30)
	if len(env.recorded) != before {
		t.Fatalf("a refused dispute wrote %d record(s)", len(env.recorded)-before)
	}
	if err := env.nrn.DisputeByReconciler(k2Req(holdID, "c1", "r1"), edge); err != nil {
		t.Fatalf("dispute at matures_at: %v", err)
	}
}

// A second dispute of the same reservation is a no-op: no record, no change.
func TestDisputeTwiceNoop(t *testing.T) {
	env := newK2Env(t)
	now := time.Now()
	holdID := env.openSpendHold(t, "k2-twice", 100, now.Add(2*time.Hour))
	if err := env.nrn.CaptureWithReceipt(holdID, "c1", "r1", big.NewInt(25), now); err != nil {
		t.Fatal(err)
	}
	if err := env.nrn.DisputeByReconciler(k2Req(holdID, "c1", "r1"), now); err != nil {
		t.Fatal(err)
	}
	before := len(env.recorded)
	if err := env.nrn.DisputeByReconciler(k2Req(holdID, "c1", "r1"), now); err != nil {
		t.Fatalf("second dispute = %v, want nil (no-op)", err)
	}
	if len(env.recorded) != before {
		t.Fatalf("second dispute wrote %d record(s)", len(env.recorded)-before)
	}
	mustSpent(t, env.nrn, holdID, 0)
}

// A dispute that names a receipt the hold never accepted, or a receipt bound to
// another call, is refused.
func TestDisputeUnknownReceiptRefused(t *testing.T) {
	env := newK2Env(t)
	now := time.Now()
	holdID := env.openSpendHold(t, "k2-unknown", 100, now.Add(2*time.Hour))
	if err := env.nrn.CaptureWithReceipt(holdID, "c1", "r1", big.NewInt(25), now); err != nil {
		t.Fatal(err)
	}
	for _, req := range []SpendDisputeRequest{k2Req(holdID, "c1", "r9"), k2Req(holdID, "c9", "r1")} {
		if err := env.nrn.DisputeByReconciler(req, now); !errors.Is(err, ErrSpendDisputeUnknown) {
			t.Fatalf("dispute %+v = %v, want ErrSpendDisputeUnknown", req, err)
		}
	}
	mustSpent(t, env.nrn, holdID, 25)
}

// 100 parallel reservations of 11 against a cap of 99: exactly 9 succeed and
// Spent never passes the cap (mutant s4).
func TestParallelReservesCannotOverspend(t *testing.T) {
	env := newK2Env(t)
	now := time.Now()
	holdID := env.openSpendHold(t, "k2-par", 99, now.Add(time.Hour))
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok, exhausted := 0, 0
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			err := env.nrn.CaptureWithReceipt(holdID, fmt.Sprintf("p%d", i), fmt.Sprintf("rp%d", i), big.NewInt(11), now)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				ok++
			case errors.Is(err, ErrSpendHoldExhausted):
				exhausted++
			default:
				t.Errorf("capture %d: %v", i, err)
			}
		}(i)
	}
	wg.Wait()
	if ok != 9 || exhausted != 91 {
		t.Fatalf("reserved %d, exhausted %d; want 9 and 91", ok, exhausted)
	}
	sh := mustSpent(t, env.nrn, holdID, 99)
	if len(sh.Reserved) != 9 {
		t.Fatalf("reservations = %d, want 9", len(sh.Reserved))
	}
}

// A failed call never captures, so closing refunds the whole cap and settles.
func TestFailedCallCostsNothingTwoPhase(t *testing.T) {
	env := newK2Env(t)
	start := env.nrn.GetBalance(env.operatorKP.Address).Int64()
	holdID := env.openSpendHold(t, "k2-failed", 100, time.Now().Add(time.Hour))
	if err := env.nrn.CloseSpendHold(holdID, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := env.nrn.GetBalance(env.operatorKP.Address).Int64(); got != start {
		t.Fatalf("operator balance = %d, want %d (nothing charged)", got, start)
	}
	if sh, _ := env.nrn.GetSpendHold(holdID); sh.Status != spendStatusSettled {
		t.Fatalf("status = %s, want settled", sh.Status)
	}
}

// Closing with an unmatured reservation refunds only Cap-Spent; the reserved
// cost stays in the escrow and the hold is spend-closing (mutant s7).
func TestCloseWithUnmaturedReservationKeepsEscrow(t *testing.T) {
	env := newK2Env(t)
	now := time.Now()
	start := env.nrn.GetBalance(env.operatorKP.Address).Int64()
	holdID := env.openSpendHold(t, "k2-close", 100, now.Add(time.Hour))
	if err := env.nrn.CaptureWithReceipt(holdID, "c1", "r1", big.NewInt(30), now); err != nil {
		t.Fatal(err)
	}
	if err := env.nrn.CloseSpendHold(holdID, now); err != nil {
		t.Fatalf("close: %v", err)
	}
	if got := env.nrn.GetBalance(env.operatorKP.Address).Int64(); got != start-30 {
		t.Fatalf("operator balance = %d, want %d (70 refunded, 30 reserved)", got, start-30)
	}
	if got := env.nrn.GetBalance(bondEscrowAddress(holdID)); got.Cmp(big.NewInt(30)) != 0 {
		t.Fatalf("escrow = %s, want 30", got)
	}
	if sh, _ := env.nrn.GetSpendHold(holdID); sh.Status != spendStatusClosing {
		t.Fatalf("status = %s, want %s", sh.Status, spendStatusClosing)
	}
}

// On a closing hold each dispute refunds its cost, and the last one settles it.
func TestDisputeOnClosingRefundsAndSettlesLast(t *testing.T) {
	env := newK2Env(t)
	now := time.Now()
	start := env.nrn.GetBalance(env.operatorKP.Address).Int64()
	holdID := env.openSpendHold(t, "k2-closing", 100, now.Add(time.Hour))
	for _, c := range []struct {
		call, rcpt string
		cost       int64
	}{{"c1", "r1", 30}, {"c2", "r2", 20}} {
		if err := env.nrn.CaptureWithReceipt(holdID, c.call, c.rcpt, big.NewInt(c.cost), now); err != nil {
			t.Fatal(err)
		}
	}
	if err := env.nrn.CloseSpendHold(holdID, now); err != nil {
		t.Fatal(err)
	}
	if err := env.nrn.DisputeByReconciler(k2Req(holdID, "c1", "r1"), now); err != nil {
		t.Fatalf("first dispute: %v", err)
	}
	if got := env.nrn.GetBalance(env.operatorKP.Address).Int64(); got != start-20 {
		t.Fatalf("after first dispute operator = %d, want %d", got, start-20)
	}
	if sh, _ := env.nrn.GetSpendHold(holdID); sh.Status != spendStatusClosing {
		t.Fatalf("status after first dispute = %s, want closing", sh.Status)
	}
	if err := env.nrn.DisputeByReconciler(k2Req(holdID, "c2", "r2"), now); err != nil {
		t.Fatalf("last dispute: %v", err)
	}
	if got := env.nrn.GetBalance(env.operatorKP.Address).Int64(); got != start {
		t.Fatalf("after last dispute operator = %d, want %d", got, start)
	}
	if got := env.nrn.GetBalance(bondEscrowAddress(holdID)); got.Sign() != 0 {
		t.Fatalf("escrow after last dispute = %s, want 0", got)
	}
	if sh, _ := env.nrn.GetSpendHold(holdID); sh.Status != spendStatusSettled {
		t.Fatalf("status after last dispute = %s, want settled", sh.Status)
	}
}

// Captures, a second close and tickets are refused on a closing hold (x7, x8).
func TestCaptureOnClosingRefused(t *testing.T) {
	env := newK2Env(t)
	now := time.Now()
	holdID := env.openSpendHold(t, "k2-cap-closing", 100, now.Add(time.Hour))
	if err := env.nrn.CaptureWithReceipt(holdID, "c1", "r1", big.NewInt(30), now); err != nil {
		t.Fatal(err)
	}
	if err := env.nrn.CloseSpendHold(holdID, now); err != nil {
		t.Fatal(err)
	}
	if err := env.nrn.CaptureWithReceipt(holdID, "c2", "r2", big.NewInt(10), now); !errors.Is(err, ErrSpendHoldClosed) {
		t.Fatalf("capture on closing = %v, want ErrSpendHoldClosed", err)
	}
	mustSpent(t, env.nrn, holdID, 30)
}

func TestCloseTwiceOnClosingRefused(t *testing.T) {
	env := newK2Env(t)
	now := time.Now()
	holdID := env.openSpendHold(t, "k2-close2", 100, now.Add(time.Hour))
	if err := env.nrn.CaptureWithReceipt(holdID, "c1", "r1", big.NewInt(30), now); err != nil {
		t.Fatal(err)
	}
	if err := env.nrn.CloseSpendHold(holdID, now); err != nil {
		t.Fatal(err)
	}
	bal := env.nrn.GetBalance(env.operatorKP.Address).Int64()
	if err := env.nrn.CloseSpendHold(holdID, now); !errors.Is(err, ErrSpendHoldClosed) {
		t.Fatalf("second close = %v, want ErrSpendHoldClosed", err)
	}
	if got := env.nrn.GetBalance(env.operatorKP.Address).Int64(); got != bal {
		t.Fatalf("second close moved money: %d, was %d", got, bal)
	}
}

func TestTicketOnClosingRefused(t *testing.T) {
	env := newK2Env(t)
	now := time.Now()
	holdID := env.openSpendHold(t, "k2-tkt", 1000, now.Add(time.Hour))
	if err := env.nrn.CaptureWithReceipt(holdID, "c1", "r1", big.NewInt(30), now); err != nil {
		t.Fatal(err)
	}
	if err := env.nrn.CloseSpendHold(holdID, now); err != nil {
		t.Fatal(err)
	}
	_, err := env.nrn.IssueSpendTicket(context.Background(), spendTicketSigner(t), ritChain, spendTicketEpoch, holdID, spendTicketRequest(10), now, time.Minute)
	if !errors.Is(err, ErrSpendHoldClosed) {
		t.Fatalf("ticket on closing = %v, want ErrSpendHoldClosed", err)
	}
}

// The close refund and the status change are one batch; a failing batch leaves
// money and status untouched (v2-R5 / N4).
func TestCloseRefundAndStatusOneBatch(t *testing.T) {
	env := newK2Env(t)
	now := time.Now()
	holdID := env.openSpendHold(t, "k2-batch", 100, now.Add(time.Hour))
	if err := env.nrn.CaptureWithReceipt(holdID, "c1", "r1", big.NewInt(30), now); err != nil {
		t.Fatal(err)
	}
	var batches [][]ledger.BatchEntry
	env.nrn.SetRecorderBatch(func(entries []ledger.BatchEntry) error {
		batches = append(batches, entries)
		return nil
	})
	if err := env.nrn.CloseSpendHold(holdID, now); err != nil {
		t.Fatal(err)
	}
	if len(batches) != 1 || len(batches[0]) != 2 ||
		batches[0][0].Kind != ledger.KindTokenTransfer || batches[0][1].Kind != ledger.KindSpendSettle {
		t.Fatalf("close wrote %d batch(es) %v, want one [token_transfer, spend_settle]", len(batches), batches)
	}
	if st := batches[0][1].Payload.(ledger.SpendSettle); st.Status != ledger.SpendStatusClosing || st.Remainder != "70" {
		t.Fatalf("settle entry = %+v, want closing with remainder 70", st)
	}

	// A failing batch: nothing moves and the hold stays open.
	env2 := newK2Env(t)
	hold2 := env2.openSpendHold(t, "k2-batch-fail", 100, now.Add(time.Hour))
	if err := env2.nrn.CaptureWithReceipt(hold2, "c1", "r1", big.NewInt(30), now); err != nil {
		t.Fatal(err)
	}
	bal := env2.nrn.GetBalance(env2.operatorKP.Address).Int64()
	env2.setFailingBatchRecorder()
	if err := env2.nrn.CloseSpendHold(hold2, now); err == nil {
		t.Fatal("close with a failing batch recorder succeeded")
	}
	if got := env2.nrn.GetBalance(env2.operatorKP.Address).Int64(); got != bal {
		t.Fatalf("failed close moved money: %d, was %d", got, bal)
	}
	if sh, _ := env2.nrn.GetSpendHold(hold2); sh.Status != spendStatusCapturedPartial {
		t.Fatalf("failed close changed status to %s", sh.Status)
	}
}

// The Oracle verifies a payer dispute itself; the signer is the hold's operator.
func TestOwnerDisputeVerifiedByOracle(t *testing.T) {
	env := newK2Env(t)
	now := time.Now()
	holdID := env.openSpendHold(t, "k2-payer", 100, now.Add(time.Hour))
	if err := env.nrn.CaptureWithReceipt(holdID, "c1", "r1", big.NewInt(30), now); err != nil {
		t.Fatal(err)
	}
	req := k2Req(holdID, "c1", "r1")
	before := len(env.recorded)
	if err := env.nrn.DisputeByPayer(req, signDispute(t, env.nrn, env.operatorKP, req, now), now); err != nil {
		t.Fatalf("payer dispute: %v", err)
	}
	var dp ledger.SpendDispute
	last := env.recorded[len(env.recorded)-1]
	if len(env.recorded) != before+1 || last.Kind != ledger.KindSpendDispute {
		t.Fatalf("records = %v, want one spend_dispute", kindsOf(env.recorded[before:]))
	}
	if err := json.Unmarshal(last.Payload, &dp); err != nil || dp.Kind != SpendDisputeKindPayer || dp.ReasonCode != "not_delivered" {
		t.Fatalf("dispute record = %+v (%v), want kind payer", dp, err)
	}
}

// A tampered signature is refused and nothing changes.
func TestDisputeBadOwnerSigRefused(t *testing.T) {
	env := newK2Env(t)
	now := time.Now()
	holdID := env.openSpendHold(t, "k2-badsig", 100, now.Add(time.Hour))
	if err := env.nrn.CaptureWithReceipt(holdID, "c1", "r1", big.NewInt(30), now); err != nil {
		t.Fatal(err)
	}
	req := k2Req(holdID, "c1", "r1")
	signed := signDispute(t, env.nrn, env.operatorKP, req, now)
	signed.Signature = append([]byte(nil), signed.Signature...)
	signed.Signature[len(signed.Signature)/2] ^= 0x01
	if err := env.nrn.DisputeByPayer(req, signed, now); !errors.Is(err, ErrSpendDisputeUnauthorized) {
		t.Fatalf("tampered dispute = %v, want ErrSpendDisputeUnauthorized", err)
	}
	mustSpent(t, env.nrn, holdID, 30)
}

// A valid signature by anyone other than the hold's operator is refused.
func TestDisputeWrongSignerRefused(t *testing.T) {
	env := newK2Env(t)
	now := time.Now()
	holdID := env.openSpendHold(t, "k2-wrongsig", 100, now.Add(time.Hour))
	if err := env.nrn.CaptureWithReceipt(holdID, "c1", "r1", big.NewInt(30), now); err != nil {
		t.Fatal(err)
	}
	req := k2Req(holdID, "c1", "r1")
	other, err := crypto.GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	if err := env.nrn.DisputeByPayer(req, signDispute(t, env.nrn, other, req, now), now); !errors.Is(err, ErrSpendDisputeUnauthorized) {
		t.Fatalf("non-operator dispute = %v, want ErrSpendDisputeUnauthorized", err)
	}
	mustSpent(t, env.nrn, holdID, 30)
}

// A signed dispute cannot be moved to another receipt or call; the same one
// presented twice is a no-op.
func TestDisputeNonceReplayRefused(t *testing.T) {
	env := newK2Env(t)
	now := time.Now()
	holdID := env.openSpendHold(t, "k2-replay", 100, now.Add(time.Hour))
	for _, c := range [][2]string{{"c1", "r1"}, {"c2", "r2"}} {
		if err := env.nrn.CaptureWithReceipt(holdID, c[0], c[1], big.NewInt(10), now); err != nil {
			t.Fatal(err)
		}
	}
	req1 := k2Req(holdID, "c1", "r1")
	signed1 := signDispute(t, env.nrn, env.operatorKP, req1, now)
	if err := env.nrn.DisputeByPayer(k2Req(holdID, "c2", "r2"), signed1, now); !errors.Is(err, ErrSpendDisputeUnauthorized) {
		t.Fatalf("dispute moved to another receipt = %v, want ErrSpendDisputeUnauthorized", err)
	}
	mustSpent(t, env.nrn, holdID, 20)
	if err := env.nrn.DisputeByPayer(req1, signed1, now); err != nil {
		t.Fatal(err)
	}
	before := len(env.recorded)
	if err := env.nrn.DisputeByPayer(req1, signed1, now); err != nil {
		t.Fatalf("same dispute twice = %v, want nil", err)
	}
	if len(env.recorded) != before {
		t.Fatal("a repeated dispute wrote a record")
	}
	mustSpent(t, env.nrn, holdID, 10)
}

// Replay plus hydrate restore every reservation, its dispute flag, the class
// and the closing status (failover; mutant s12).
func TestReplayRestoresReservations(t *testing.T) {
	env := newK2Env(t)
	now := time.Now()
	holdID := env.openSpendHold(t, "k2-replay-state", 100, now.Add(time.Hour))
	for _, c := range [][2]string{{"c1", "r1"}, {"c2", "r2"}} {
		if err := env.nrn.CaptureWithReceipt(holdID, c[0], c[1], big.NewInt(15), now); err != nil {
			t.Fatal(err)
		}
	}
	if err := env.nrn.DisputeByReconciler(k2Req(holdID, "c1", "r1"), now); err != nil {
		t.Fatal(err)
	}
	if err := env.nrn.CloseSpendHold(holdID, now); err != nil {
		t.Fatal(err)
	}
	opMint, _ := json.Marshal(ledger.TokenMint{To: env.operatorKP.Address.String(), Amount: "100000"})
	records := append([]ledger.Record{{Seq: 0, Kind: ledger.KindTokenMint, Payload: opMint}}, env.recorded...)
	state, err := ledger.Replay(records)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	st := state.SpendHolds[holdID]
	if st.Spent != "15" || st.Status != ledger.SpendStatusClosing || st.Class != ledger.SpendClassConnection {
		t.Fatalf("replayed hold = spent %s status %s class %q", st.Spent, st.Status, st.Class)
	}
	if got := state.Balances[bondEscrowAddress(holdID).String()]; got != "15" {
		t.Fatalf("replayed escrow = %q, want 15", got)
	}
	fresh := newBondTestEnv(t)
	if err := fresh.nrn.HydrateSpendHolds(state.SpendHolds); err != nil {
		t.Fatalf("hydrate: %v", err)
	}
	src, _ := env.nrn.GetSpendHold(holdID)
	dst, err := fresh.nrn.GetSpendHold(holdID)
	if err != nil {
		t.Fatal(err)
	}
	if dst.Status != src.Status || dst.Spent.Cmp(src.Spent) != 0 || dst.Class != src.Class || len(dst.Reserved) != 2 {
		t.Fatalf("hydrated %+v, source %+v", dst, src)
	}
	for k, r := range src.Reserved {
		h := dst.Reserved[k]
		if h.Cost.Cmp(r.Cost) != 0 || h.ReceiptID != r.ReceiptID || h.MaturesAtUnix != r.MaturesAtUnix || h.Disputed != r.Disputed {
			t.Fatalf("hydrated reservation %s = %+v, source %+v", k, h, r)
		}
	}
}

// A hold's class is part of its replay identity: the same id, operator and cap
// re-opened under another class is refused and moves nothing (v2.1-R6, x10).
func TestReopenWithOtherClassRefused(t *testing.T) {
	env := newBondTestEnv(t)
	expiry := time.Now().Add(time.Hour)
	holdID := env.openSpendHold(t, "k2-class", 100, expiry)
	bal := env.nrn.GetBalance(env.operatorKP.Address).Int64()
	hold, signed := env.signBondHold(t, holdID, 100, expiry)
	if err := env.nrn.SpendHoldForClass("k2-class", holdID, ledger.SpendClassStemRental, hold, signed, time.Now()); !errors.Is(err, ErrSpendHoldMismatch) {
		t.Fatalf("re-open as stem_rental = %v, want ErrSpendHoldMismatch", err)
	}
	if got := env.nrn.GetBalance(env.operatorKP.Address).Int64(); got != bal {
		t.Fatalf("refused re-open moved money: %d, was %d", got, bal)
	}
	// The exact same-class replay is still accepted.
	if err := env.nrn.SpendHold("k2-class", holdID, hold, signed, time.Now()); err != nil {
		t.Fatalf("same-class replay: %v", err)
	}
	if err := env.nrn.SpendHoldForClass("k2-class2", SpendHoldIDForConnection("k2-class2"), "bogus", hold, signed, time.Now()); !errors.Is(err, ErrSpendClassInvalid) {
		t.Fatalf("unknown class = %v, want ErrSpendClassInvalid", err)
	}
}
