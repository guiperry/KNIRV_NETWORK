package token

import (
	"encoding/json"
	"errors"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/knirvcorp/knirvoracle/internal/oracle/ledger"
)

// Two paid calls (each with its own receipt) succeed, a third over the cap is
// refused and changes nothing, and each accepted receipt captured exactly once.
func TestReceiptTwoPaidCallsThenOverCapRejected(t *testing.T) {
	env := newBondTestEnv(t)
	holdID := env.openSpendHold(t, "conn-r1", 100, time.Now().Add(time.Hour))
	now := time.Now()
	if err := env.nrn.CaptureWithReceipt(holdID, "call-1", "rcpt-0001", big.NewInt(40), now); err != nil {
		t.Fatalf("first paid call: %v", err)
	}
	if err := env.nrn.CaptureWithReceipt(holdID, "call-2", "rcpt-0002", big.NewInt(50), now); err != nil {
		t.Fatalf("second paid call: %v", err)
	}
	if err := env.nrn.CaptureWithReceipt(holdID, "call-3", "rcpt-0003", big.NewInt(11), now); !errors.Is(err, ErrSpendHoldExhausted) {
		t.Fatalf("third call over the cap = %v, want ErrSpendHoldExhausted", err)
	}
	sh, _ := env.nrn.GetSpendHold(holdID)
	if sh.Spent.Cmp(big.NewInt(90)) != 0 {
		t.Fatalf("Spent = %s, want 90 (the refused call captured nothing)", sh.Spent)
	}
	// The refused call's receipt was not burnt: it can still pay a call that fits.
	if err := env.nrn.CaptureWithReceipt(holdID, "call-3", "rcpt-0003", big.NewInt(10), now); err != nil {
		t.Fatalf("receipt of a refused over-cap call must stay usable: %v", err)
	}
}

// Capture is refused without a receipt id and with a malformed one, and nothing is recorded.
func TestReceiptMissingOrMalformedRefused(t *testing.T) {
	env := newBondTestEnv(t)
	holdID := env.openSpendHold(t, "conn-r2", 100, time.Now().Add(time.Hour))
	before := len(env.recorded)
	if err := env.nrn.CaptureWithReceipt(holdID, "call-1", "", big.NewInt(10), time.Now()); !errors.Is(err, ErrSpendReceiptRequired) {
		t.Fatalf("no receipt = %v, want ErrSpendReceiptRequired", err)
	}
	for _, bad := range []string{" ", "rcpt 1", "../rcpt", "-rcpt", "rcpt\n1", "rcpt,1", "*", strings.Repeat("r", 129)} {
		if err := env.nrn.CaptureWithReceipt(holdID, "call-1", bad, big.NewInt(10), time.Now()); !errors.Is(err, ErrSpendReceiptMalformed) {
			t.Fatalf("receipt %q = %v, want ErrSpendReceiptMalformed", bad, err)
		}
	}
	if len(env.recorded) != before {
		t.Fatalf("a refused capture recorded %d entries", len(env.recorded)-before)
	}
	if sh, _ := env.nrn.GetSpendHold(holdID); sh.Spent.Sign() != 0 {
		t.Fatalf("Spent = %s, want 0", sh.Spent)
	}
}

// A repeat of the same capture with the same receipt is an idempotent no-op; the
// same receipt for a DIFFERENT call (same hold or another hold) is refused and never
// double-captures.
func TestReceiptIdempotentRepeatAndReplayOnAnotherCapture(t *testing.T) {
	env := newBondTestEnv(t)
	holdA := env.openSpendHold(t, "conn-r3a", 100, time.Now().Add(time.Hour))
	holdB := env.openSpendHold(t, "conn-r3b", 100, time.Now().Add(time.Hour))
	now := time.Now()
	if err := env.nrn.CaptureWithReceipt(holdA, "call-1", "rcpt-0001", big.NewInt(30), now); err != nil {
		t.Fatal(err)
	}
	recorded := len(env.recorded)
	if err := env.nrn.CaptureWithReceipt(holdA, "call-1", "rcpt-0001", big.NewInt(30), now); err != nil {
		t.Fatalf("idempotent repeat: %v", err)
	}
	if len(env.recorded) != recorded {
		t.Fatal("an idempotent repeat wrote a second record")
	}
	if err := env.nrn.CaptureWithReceipt(holdA, "call-1", "rcpt-0001", big.NewInt(31), now); !errors.Is(err, ErrSpendCaptureConflict) {
		t.Fatalf("same receipt and call at another cost = %v, want ErrSpendCaptureConflict", err)
	}
	if err := env.nrn.CaptureWithReceipt(holdA, "call-2", "rcpt-0001", big.NewInt(30), now); !errors.Is(err, ErrSpendReceiptReused) {
		t.Fatalf("same receipt for another call = %v, want ErrSpendReceiptReused", err)
	}
	if err := env.nrn.CaptureWithReceipt(holdB, "call-1", "rcpt-0001", big.NewInt(30), now); !errors.Is(err, ErrSpendReceiptReused) {
		t.Fatalf("same receipt on another hold = %v, want ErrSpendReceiptReused", err)
	}
	if err := env.nrn.CaptureWithReceipt(holdA, "call-1", "rcpt-0002", big.NewInt(30), now); !errors.Is(err, ErrSpendCaptureConflict) {
		t.Fatalf("a new receipt for an already captured call = %v, want ErrSpendCaptureConflict", err)
	}
	if err := env.nrn.CaptureWithReceipt(holdA, "call-2", "rcpt-0002", big.NewInt(30), now); err != nil {
		t.Fatalf("a fresh receipt for a fresh call must pay: %v", err)
	}
	shA, _ := env.nrn.GetSpendHold(holdA)
	shB, _ := env.nrn.GetSpendHold(holdB)
	if shA.Spent.Cmp(big.NewInt(60)) != 0 || shB.Spent.Sign() != 0 {
		t.Fatalf("Spent A=%s B=%s, want 60 and 0 (each receipt captured once)", shA.Spent, shB.Spent)
	}
	if err := env.nrn.CaptureWithReceipt(holdA, "call-1", "rcpt-0001", big.NewInt(30), now); err != nil {
		t.Fatalf("a replay of the first capture must stay idempotent after later captures: %v", err)
	}
}

// A store failure fails closed: nothing is captured, the receipt is not burnt, and
// the same receipt works once the store is back.
func TestReceiptStoreFailureFailsClosed(t *testing.T) {
	env := newBondTestEnv(t)
	holdID := env.openSpendHold(t, "conn-r4", 100, time.Now().Add(time.Hour))
	env.setFailingBatchRecorder()
	if err := env.nrn.CaptureWithReceipt(holdID, "call-1", "rcpt-0001", big.NewInt(20), time.Now()); err == nil {
		t.Fatal("capture with a failing store succeeded")
	}
	if sh, _ := env.nrn.GetSpendHold(holdID); sh.Spent.Sign() != 0 {
		t.Fatalf("Spent = %s after a store failure, want 0", sh.Spent)
	}
	env.nrn.SetRecorderBatch(nil)
	env.nrn.SetRecorder(nil)
	if err := env.nrn.CaptureWithReceipt(holdID, "call-2", "rcpt-0001", big.NewInt(20), time.Now()); err != nil {
		t.Fatalf("the receipt of a failed store write must stay usable: %v", err)
	}
}

// The receipt id is persisted with the capture and survives replay: a replayed or
// hydrated Oracle refuses a reused receipt and treats a repeat as idempotent.
func TestReceiptPersistsThroughReplayAndHydrate(t *testing.T) {
	env := newBondTestEnv(t)
	holdID := env.openSpendHold(t, "conn-r5", 100, time.Now().Add(time.Hour))
	now := time.Now()
	if err := env.nrn.CaptureWithReceipt(holdID, "call-1", "rcpt-0001", big.NewInt(25), now); err != nil {
		t.Fatal(err)
	}
	// The operator's initial funding is not part of env.recorded; prepend it as TestSpendFailoverReplay does.
	opMint, _ := json.Marshal(ledger.TokenMint{To: env.operatorKP.Address.String(), Amount: "100000"})
	records := append([]ledger.Record{{Seq: 0, Kind: ledger.KindTokenMint, Payload: opMint}}, env.recorded...)
	state, err := ledger.Replay(records)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	sh, ok := state.SpendHolds[holdID]
	if !ok || sh.Receipts["rcpt-0001"] != "call-1" {
		t.Fatalf("replayed receipts = %v, want rcpt-0001 -> call-1", sh.Receipts)
	}
	if err := env.nrn.HydrateSpendHolds(state.SpendHolds); err != nil {
		t.Fatalf("hydrate: %v", err)
	}
	if err := env.nrn.CaptureWithReceipt(holdID, "call-1", "rcpt-0001", big.NewInt(25), now); err != nil {
		t.Fatalf("idempotent repeat after hydrate: %v", err)
	}
	if err := env.nrn.CaptureWithReceipt(holdID, "call-9", "rcpt-0001", big.NewInt(25), now); !errors.Is(err, ErrSpendReceiptReused) {
		t.Fatalf("reused receipt after hydrate = %v, want ErrSpendReceiptReused", err)
	}
}

// Release returns exactly Cap - Spent: to the operator for an operator-funded hold,
// to the starter allowance for an allowance-funded hold; a second release is refused.
func TestReleaseUnspentReturnsRemainder(t *testing.T) {
	env := newBondTestEnv(t)
	holdID := env.openSpendHold(t, "conn-r6", 100, time.Now().Add(time.Hour))
	if err := env.nrn.CaptureWithReceipt(holdID, "call-1", "rcpt-0001", big.NewInt(30), time.Now()); err != nil {
		t.Fatal(err)
	}
	before := env.operatorBalance()
	var releaser AllowanceReleaser = env.nrn
	if err := releaser.ReleaseUnspent(holdID, time.Now()); err != nil {
		t.Fatalf("release: %v", err)
	}
	if got := env.operatorBalance() - before; got != 70 {
		t.Fatalf("operator got back %d, want 70 (Cap - Spent)", got)
	}
	if err := releaser.ReleaseUnspent(holdID, time.Now()); !errors.Is(err, ErrSpendHoldClosed) {
		t.Fatalf("second release = %v, want ErrSpendHoldClosed", err)
	}
	if err := env.nrn.CaptureWithReceipt(holdID, "call-2", "rcpt-0002", big.NewInt(1), time.Now()); !errors.Is(err, ErrSpendHoldClosed) {
		t.Fatalf("capture after release = %v, want ErrSpendHoldClosed", err)
	}
}

func TestReleaseUnspentReturnsRemainderToStarterAllowance(t *testing.T) {
	env := newStarterEnv(t)
	env.seedDeveloper(t)
	holdID := env.openStarterHold(t, "conn-r7", 3_000_000, time.Now().Add(time.Hour))
	if err := env.nrn.CaptureWithReceipt(holdID, "call-1", "rcpt-0001", big.NewInt(1_000_000), time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := env.nrn.ReleaseUnspent(holdID, time.Now()); err != nil {
		t.Fatalf("release: %v", err)
	}
	if got := env.allowance(); got != testStarterAmount-1_000_000 {
		t.Fatalf("allowance after release = %d, want %d (unheld 2000000 + remainder 2000000)", got, testStarterAmount-1_000_000)
	}
	if got := env.devBalance(); got != 0 {
		t.Fatalf("the remainder became a transferable balance: %d", got)
	}
}

// No error text carries the receipt id of another capture.
func TestReceiptErrorsDoNotLeak(t *testing.T) {
	env := newBondTestEnv(t)
	holdID := env.openSpendHold(t, "conn-r8", 100, time.Now().Add(time.Hour))
	if err := env.nrn.CaptureWithReceipt(holdID, "call-secret", "rcpt-0001", big.NewInt(5), time.Now()); err != nil {
		t.Fatal(err)
	}
	err := env.nrn.CaptureWithReceipt(holdID, "call-2", "rcpt-0001", big.NewInt(5), time.Now())
	if err == nil || strings.Contains(err.Error(), "call-secret") || strings.Contains(err.Error(), holdID) {
		t.Fatalf("reuse error leaks the other capture: %v", err)
	}
}
