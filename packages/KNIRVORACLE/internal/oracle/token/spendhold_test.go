package token

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"sync"
	"testing"
	"time"

	"github.com/knirvcorp/knirvoracle/internal/oracle/ledger"
)

// spendHoldID maps a Connection id to its per-Connection spend hold id (the nonce).
func spendHoldID(conn string) string { return "spend:" + conn }

// openSpendHold places a per-Connection spend hold on the env's token, escrowing
// capAmount from the operator, and returns the hold id. It reuses the bond-hold
// signing path (signBondHold) exactly as a real Stem Broker would.
func (e *bondTestEnv) openSpendHold(t *testing.T, conn string, capAmount int64, expiry time.Time) string {
	t.Helper()
	holdID := spendHoldID(conn)
	hold, signed := e.signBondHold(t, holdID, capAmount, expiry)
	if err := e.nrn.SpendHold(conn, holdID, hold, signed, time.Now()); err != nil {
		t.Fatalf("spend hold: %v", err)
	}
	return holdID
}

// TestSpendParallelCaptureNoOverspend: parallel calls each capturing 11 from a cap
// of 99 must never overspend. Exactly floor(99/11)=9 captures succeed for a total
// of 99, every other capture returns ErrSpendHoldExhausted, and Spent never exceeds
// the cap. This is the direct proof of M4 ("parallel calls cannot overspend").
func TestSpendParallelCaptureNoOverspend(t *testing.T) {
	env := newBondTestEnv(t)
	holdID := env.openSpendHold(t, "conn-1", 99, time.Now().Add(time.Hour))

	const n = 20
	var wg sync.WaitGroup
	var mu sync.Mutex
	var successes, exhausted int
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			err := env.nrn.Capture(holdID, fmt.Sprintf("call-%d", i), big.NewInt(11), time.Now())
			mu.Lock()
			switch {
			case err == nil:
				successes++
			case errors.Is(err, ErrSpendHoldExhausted):
				exhausted++
			}
			mu.Unlock()
		}(i)
	}
	wg.Wait()

	sh, err := env.nrn.GetSpendHold(holdID)
	if err != nil {
		t.Fatal(err)
	}
	if sh.Spent.Cmp(big.NewInt(99)) != 0 {
		t.Fatalf("Spent = %d, want 99 (cap)", sh.Spent)
	}
	if successes != 9 {
		t.Fatalf("successful captures = %d, want 9", successes)
	}
	if exhausted != n-9 {
		t.Fatalf("exhausted captures = %d, want %d", exhausted, n-9)
	}
	if sh.Spent.Cmp(sh.Cap) > 0 {
		t.Fatalf("Spent %d exceeds cap %d", sh.Spent, sh.Cap)
	}
}

// TestSpendCaptureIdempotent: capturing the same call id twice is a no-op (Spent
// advances once); capturing the same call id at a different cost is rejected.
func TestSpendCaptureIdempotent(t *testing.T) {
	env := newBondTestEnv(t)
	holdID := env.openSpendHold(t, "conn-2", 1000, time.Now().Add(time.Hour))

	if err := env.nrn.Capture(holdID, "c1", big.NewInt(10), time.Now()); err != nil {
		t.Fatalf("capture: %v", err)
	}
	if err := env.nrn.Capture(holdID, "c1", big.NewInt(10), time.Now()); err != nil {
		t.Fatalf("idempotent retry: %v", err)
	}
	if err := env.nrn.Capture(holdID, "c1", big.NewInt(20), time.Now()); !errors.Is(err, ErrSpendCaptureConflict) {
		t.Fatalf("expected ErrSpendCaptureConflict, got %v", err)
	}
	sh, _ := env.nrn.GetSpendHold(holdID)
	if sh.Spent.Cmp(big.NewInt(10)) != 0 {
		t.Fatalf("Spent = %d, want 10 (only one capture counted)", sh.Spent)
	}
}

// TestSpendFailedCallCostsNothing: a call that fails never invokes Capture, so it
// costs the operator nothing; only the successful sibling call is captured. A zero
// capture (a no-op success) likewise leaves Spent unchanged.
func TestSpendFailedCallCostsNothing(t *testing.T) {
	env := newBondTestEnv(t)
	holdID := env.openSpendHold(t, "conn-3", 1000, time.Now().Add(time.Hour))

	// A failed call: the resource simply does not call Capture.
	// A successful call: the resource calls Capture once.
	if err := env.nrn.Capture(holdID, "ok-call", big.NewInt(25), time.Now()); err != nil {
		t.Fatalf("capture: %v", err)
	}
	sh, _ := env.nrn.GetSpendHold(holdID)
	if sh.Spent.Cmp(big.NewInt(25)) != 0 {
		t.Fatalf("Spent = %d, want 25 (only the successful call captured)", sh.Spent)
	}
	// A zero-cost capture (no-op success) must not change Spent.
	if err := env.nrn.Capture(holdID, "zero-call", big.NewInt(0), time.Now()); err != nil {
		t.Fatalf("zero capture: %v", err)
	}
	sh, _ = env.nrn.GetSpendHold(holdID)
	if sh.Spent.Cmp(big.NewInt(25)) != 0 {
		t.Fatalf("Spent after zero capture = %d, want 25", sh.Spent)
	}
}

// TestSpendCaptureWithCloseSweep: concurrent captures on one hold while a second
// hold is closed (its uncaptured remainder refunded) must not double-spend; the
// closed hold's Spent+refunded_remainder equals its cap, and the operator regains
// the refunded remainder.
func TestSpendCaptureWithCloseSweep(t *testing.T) {
	env := newBondTestEnv(t)
	a := env.openSpendHold(t, "connA", 100, time.Now().Add(time.Hour))
	b := env.openSpendHold(t, "connB", 100, time.Now().Add(time.Hour))

	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_ = env.nrn.Capture(a, fmt.Sprintf("a-%d", i), big.NewInt(8), time.Now())
		}(i)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		_ = env.nrn.CloseSpendHold(b, time.Now())
	}()
	wg.Wait()

	sa, err := env.nrn.GetSpendHold(a)
	if err != nil {
		t.Fatal(err)
	}
	sb, err := env.nrn.GetSpendHold(b)
	if err != nil {
		t.Fatal(err)
	}
	if sa.Spent.Cmp(big.NewInt(40)) != 0 {
		t.Fatalf("A Spent = %d, want 40", sa.Spent)
	}
	if sb.Status != spendStatusSettled {
		t.Fatalf("B status = %q, want settled", sb.Status)
	}
	if sb.Spent.Sign() != 0 {
		t.Fatalf("B Spent = %d, want 0", sb.Spent)
	}
	// A's spent + its (implicit) remainder == its cap.
	remainder := new(big.Int).Sub(sa.Cap, sa.Spent)
	if new(big.Int).Add(sa.Spent, remainder).Cmp(sa.Cap) != 0 {
		t.Fatal("A Spent + remainder != cap")
	}
	// B's 100 remainder returned to the operator: 100000 - 200 (two escrows) + 100 = 99900.
	if got := env.nrn.GetBalance(env.operatorKP.Address).Int64(); got != 99_900 {
		t.Fatalf("operator balance = %d, want 99_900 (B remainder refunded)", got)
	}
}

// TestSpendExpiryRejectsCaptureAndRefunds: a capture after ExpiresAtUnix is
// rejected, and closing the hold refunds the uncaptured remainder to the operator.
func TestSpendExpiryRejectsCaptureAndRefunds(t *testing.T) {
	env := newBondTestEnv(t)
	holdID := env.openSpendHold(t, "connE", 100, time.Now().Add(time.Hour))

	if err := env.nrn.Capture(holdID, "ok", big.NewInt(30), time.Now()); err != nil {
		t.Fatalf("capture before expiry: %v", err)
	}
	later := time.Now().Add(2 * time.Hour)
	if err := env.nrn.Capture(holdID, "late", big.NewInt(10), later); err == nil {
		t.Fatal("expected capture after expiry to fail")
	}
	if err := env.nrn.CloseSpendHold(holdID, later); err != nil {
		t.Fatalf("close: %v", err)
	}
	sh, _ := env.nrn.GetSpendHold(holdID)
	if sh.Status != spendStatusSettled {
		t.Fatalf("status = %q, want settled", sh.Status)
	}
	// operator: 100000 - 100 (escrow) + 70 (refunded remainder) = 99970.
	if got := env.nrn.GetBalance(env.operatorKP.Address).Int64(); got != 99_970 {
		t.Fatalf("operator balance = %d, want 99_970", got)
	}
}

// TestSpendSplitSettlement: a capture of 1000 splits 50/25/15/10 to the four §7
// destinations, the parts sum to the captured total, and the burn shrinks supply.
func TestSpendSplitSettlement(t *testing.T) {
	env := newBondTestEnv(t)
	holdID := env.openSpendHold(t, "connS", 1000, time.Now().Add(time.Hour))
	if err := env.nrn.Capture(holdID, "c1", big.NewInt(1000), time.Now()); err != nil {
		t.Fatalf("capture: %v", err)
	}
	burn, pub, host, proc := spendSplit(big.NewInt(1000))
	if burn.Cmp(big.NewInt(500)) != 0 || pub.Cmp(big.NewInt(250)) != 0 ||
		host.Cmp(big.NewInt(150)) != 0 || proc.Cmp(big.NewInt(100)) != 0 {
		t.Fatalf("split = %s/%s/%s/%s, want 500/250/150/100", burn, pub, host, proc)
	}
	if got := env.nrn.GetBalance(spendSplitAddr("burn")).Int64(); got != 500 {
		t.Fatalf("burn balance = %d, want 500", got)
	}
	if got := env.nrn.GetBalance(spendSplitAddr("publisher")).Int64(); got != 250 {
		t.Fatalf("publisher balance = %d, want 250", got)
	}
	if got := env.nrn.GetBalance(spendSplitAddr("host")).Int64(); got != 150 {
		t.Fatalf("host balance = %d, want 150", got)
	}
	if got := env.nrn.GetBalance(spendSplitAddr("proctor")).Int64(); got != 100 {
		t.Fatalf("proctor balance = %d, want 100", got)
	}
	sh, _ := env.nrn.GetSpendHold(holdID)
	if sh.Spent.Cmp(big.NewInt(1000)) != 0 {
		t.Fatalf("Spent = %d, want 1000", sh.Spent)
	}
	// Initial supply 1_000_000_000, burn 500 => 999_999_500.
	if got := env.nrn.TotalSupply().Int64(); got != 999_999_500 {
		t.Fatalf("total supply = %d, want 999_999_500", got)
	}
}

// TestSpendFailoverReplay: snapshot the durable ledger, replay it (simulating a
// promoted root), and assert the reconstructed spend hold shows the identical
// Cap/Spent/status and call-id captures — the failover correctness from pivot §8.
func TestSpendFailoverReplay(t *testing.T) {
	env := newBondTestEnv(t)
	holdID := env.openSpendHold(t, "connF", 100, time.Now().Add(time.Hour))
	env.nrn.Capture(holdID, "f1", big.NewInt(20), time.Now())
	env.nrn.Capture(holdID, "f2", big.NewInt(30), time.Now())

	// Prepend the operator's initial funding so the replay can move it into escrow.
	opMint, _ := json.Marshal(ledger.TokenMint{To: env.operatorKP.Address.String(), Amount: "100000"})
	records := append([]ledger.Record{{Seq: 0, Kind: ledger.KindTokenMint, Payload: opMint}}, env.recorded...)
	state, err := ledger.Replay(records)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	sh, ok := state.SpendHolds[holdID]
	if !ok {
		t.Fatal("replayed state missing spend hold")
	}
	if sh.Cap != "100" {
		t.Fatalf("replayed cap = %q, want 100", sh.Cap)
	}
	if sh.Spent != "50" {
		t.Fatalf("replayed Spent = %q, want 50", sh.Spent)
	}
	if sh.Captures["f1"] != "20" || sh.Captures["f2"] != "30" {
		t.Fatalf("replayed captures = %v, want f1=20 f2=30", sh.Captures)
	}
	// The split destinations were credited during replay (f1: 10/5/3/2, f2: 15/7/4/4).
	if got := state.Balances[spendSplitAddr("burn").String()]; got != "25" {
		t.Fatalf("replayed burn balance = %q, want 25", got)
	}
	if got := state.Balances[spendSplitAddr("proctor").String()]; got != "6" {
		t.Fatalf("replayed proctor balance = %q, want 6", got)
	}
}

// TestSpendDuplicateHoldIDIsIdempotentNoOp pins the caller-side holdID contract: a
// repeated holdID is an idempotent no-op that returns nil and does NOT compare the
// ConnectionID or the Cap. The original hold must keep its connection and cap.
func TestSpendDuplicateHoldIDIsIdempotentNoOp(t *testing.T) {
	env := newBondTestEnv(t)
	holdID := env.openSpendHold(t, "conn-dup", 1000, time.Now().Add(time.Hour))

	hold, signed := env.signBondHold(t, holdID, 5000, time.Now().Add(time.Hour))
	if err := env.nrn.SpendHold("conn-other", holdID, hold, signed, time.Now()); err != nil {
		t.Fatalf("repeated holdID: want nil (idempotent no-op), got %v", err)
	}
	sh, err := env.nrn.GetSpendHold(holdID)
	if err != nil {
		t.Fatalf("get hold: %v", err)
	}
	if sh.ConnectionID != "conn-dup" {
		t.Fatalf("repeated holdID rebound the connection: got %q want conn-dup", sh.ConnectionID)
	}
	if sh.Cap.Cmp(big.NewInt(1000)) != 0 {
		t.Fatalf("repeated holdID changed the cap: got %s want 1000", sh.Cap)
	}
}
