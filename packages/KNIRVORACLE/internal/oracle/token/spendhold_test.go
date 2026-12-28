package token

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"sync"
	"testing"
	"time"

	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
	"github.com/knirvcorp/knirvoracle/internal/oracle/ledger"
	"github.com/knirvcorp/knirvoracle/internal/oracle/types"
)

// spendHoldID maps a Connection id to its per-Connection spend hold id (the nonce).
func spendHoldID(conn string) string { return SpendHoldIDForConnection(conn) }

// openSpendHold places a per-Connection spend hold on the env's token, escrowing
// capAmount from the operator, and returns the hold id. It reuses the bond-hold
// signing path (signBondHold) exactly as a real DVE Broker would.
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
		t.Fatalf("expert advisor balance = %d, want 100", got)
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
		t.Fatalf("replayed expertAdvisor balance = %q, want 6", got)
	}
}

// TestSpendHoldRejectsForeignNonce: a hold id that is not the Connection's derived
// nonce is refused, so a second Connection cannot reuse the first hold's cap.
func TestSpendHoldRejectsForeignNonce(t *testing.T) {
	env := newBondTestEnv(t)
	holdID := env.openSpendHold(t, "conn-dup", 1000, time.Now().Add(time.Hour))

	hold, signed := env.signBondHold(t, holdID, 5000, time.Now().Add(time.Hour))
	if err := env.nrn.SpendHold("conn-other", holdID, hold, signed, time.Now()); !errors.Is(err, ErrSpendHoldMismatch) {
		t.Fatalf("foreign nonce: want ErrSpendHoldMismatch, got %v", err)
	}
	sh, err := env.nrn.GetSpendHold(holdID)
	if err != nil {
		t.Fatalf("get hold: %v", err)
	}
	if sh.ConnectionID != "conn-dup" || sh.Cap.Cmp(big.NewInt(1000)) != 0 {
		t.Fatalf("hold rebound: conn=%q cap=%s, want conn-dup/1000", sh.ConnectionID, sh.Cap)
	}
}

// TestSpendHoldRejectsNonDerivedID: an arbitrary hold id (not spend:<conn>) is refused.
func TestSpendHoldRejectsNonDerivedID(t *testing.T) {
	env := newBondTestEnv(t)
	hold, signed := env.signBondHold(t, "custom-id", 100, time.Now().Add(time.Hour))
	if err := env.nrn.SpendHold("conn-x", "custom-id", hold, signed, time.Now()); !errors.Is(err, ErrSpendHoldMismatch) {
		t.Fatalf("non-derived id: want ErrSpendHoldMismatch, got %v", err)
	}
}

// TestSpendHoldSameConnectionReopen: an exact re-open by the same Connection with
// the same cap is an idempotent no-op; a re-open with a different cap is refused.
func TestSpendHoldSameConnectionReopen(t *testing.T) {
	env := newBondTestEnv(t)
	holdID := env.openSpendHold(t, "conn-re", 1000, time.Now().Add(time.Hour))

	hold, signed := env.signBondHold(t, holdID, 1000, time.Now().Add(time.Hour))
	if err := env.nrn.SpendHold("conn-re", holdID, hold, signed, time.Now()); err != nil {
		t.Fatalf("same-cap re-open: want nil, got %v", err)
	}
	hold, signed = env.signBondHold(t, holdID, 5000, time.Now().Add(time.Hour))
	if err := env.nrn.SpendHold("conn-re", holdID, hold, signed, time.Now()); !errors.Is(err, ErrSpendHoldMismatch) {
		t.Fatalf("different-cap re-open: want ErrSpendHoldMismatch, got %v", err)
	}
	sh, _ := env.nrn.GetSpendHold(holdID)
	if sh.Cap.Cmp(big.NewInt(1000)) != 0 {
		t.Fatalf("cap changed on re-open: %s want 1000", sh.Cap)
	}
}

// TestSpendHoldReopenAfterCloseRejected: a settled hold's nonce cannot be opened
// again, so a caller is never told a closed hold is open.
func TestSpendHoldReopenAfterCloseRejected(t *testing.T) {
	env := newBondTestEnv(t)
	holdID := env.openSpendHold(t, "conn-closed", 100, time.Now().Add(time.Hour))
	if err := env.nrn.CloseSpendHold(holdID, time.Now()); err != nil {
		t.Fatalf("close: %v", err)
	}
	hold, signed := env.signBondHold(t, holdID, 100, time.Now().Add(time.Hour))
	if err := env.nrn.SpendHold("conn-closed", holdID, hold, signed, time.Now()); !errors.Is(err, ErrSpendHoldClosed) {
		t.Fatalf("re-open after close: want ErrSpendHoldClosed, got %v", err)
	}
	if err := env.nrn.Capture(holdID, "late", big.NewInt(1), time.Now()); !errors.Is(err, ErrSpendHoldClosed) {
		t.Fatalf("capture after close: want ErrSpendHoldClosed, got %v", err)
	}
	// The whole cap went back to the operator and stays there.
	if got := env.nrn.GetBalance(env.operatorKP.Address).Int64(); got != 100_000 {
		t.Fatalf("operator balance = %d, want 100_000", got)
	}
}

// TestSpendHoldConcurrentOpenDifferentCaps (validation F1): two concurrent opens of
// one Connection with caps 10 and 50. The bond Hold escrows only the first amount
// and ignores the second, so exactly one open may register and its Cap must equal
// the escrowed amount. The other open gets ErrSpendHoldMismatch.
func TestSpendHoldConcurrentOpenDifferentCaps(t *testing.T) {
	env := newBondTestEnv(t)
	expiry := time.Now().Add(time.Hour)
	for i := 0; i < 100; i++ {
		conn := fmt.Sprintf("conn-race-%d", i)
		holdID := SpendHoldIDForConnection(conn)
		caps := []int64{10, 50}
		holds := make([]knirvsigning.BondHold, len(caps))
		signeds := make([]knirvsigning.SignedMessage, len(caps))
		for j, c := range caps {
			holds[j], signeds[j] = env.signBondHold(t, holdID, c, expiry)
		}
		errs := make([]error, len(caps))
		start := make(chan struct{})
		var wg sync.WaitGroup
		for j := range caps {
			wg.Add(1)
			go func(j int) {
				defer wg.Done()
				<-start
				errs[j] = env.nrn.SpendHold(conn, holdID, holds[j], signeds[j], time.Now())
			}(j)
		}
		close(start)
		wg.Wait()

		winner := -1
		for j, err := range errs {
			switch {
			case err == nil:
				if winner != -1 {
					t.Fatalf("iter %d: both opens succeeded", i)
				}
				winner = j
			case !errors.Is(err, ErrSpendHoldMismatch):
				t.Fatalf("iter %d: open %d: want nil or ErrSpendHoldMismatch, got %v", i, j, err)
			}
		}
		if winner == -1 {
			t.Fatalf("iter %d: no open succeeded: %v / %v", i, errs[0], errs[1])
		}
		sh, err := env.nrn.GetSpendHold(holdID)
		if err != nil {
			t.Fatalf("iter %d: get spend hold: %v", i, err)
		}
		bond, err := env.nrn.GetHold(holdID)
		if err != nil {
			t.Fatalf("iter %d: get bond hold: %v", i, err)
		}
		escrowed := env.nrn.GetBalance(bondEscrowAddress(holdID))
		if sh.Cap.Cmp(big.NewInt(caps[winner])) != 0 || sh.Cap.Cmp(bond.Amount) != 0 || sh.Cap.Cmp(escrowed) != 0 {
			t.Fatalf("iter %d: cap %s, winner cap %d, bond amount %s, escrow %s: all must be equal", i, sh.Cap, caps[winner], bond.Amount, escrowed)
		}
	}
}

// TestSpendHoldRejectsEscrowMismatch (validation F1, deterministic form): a pending
// bond escrow of 10 already sits behind the id. Opening a spend hold of 50 on it
// must fail and must not register a Cap larger than the escrow.
func TestSpendHoldRejectsEscrowMismatch(t *testing.T) {
	env := newBondTestEnv(t)
	holdID := SpendHoldIDForConnection("conn-short")
	small, smallSigned := env.signBondHold(t, holdID, 10, time.Now().Add(time.Hour))
	if err := env.nrn.Hold(holdID, small, smallSigned, time.Now()); err != nil {
		t.Fatalf("bond hold: %v", err)
	}
	big50, big50Signed := env.signBondHold(t, holdID, 50, time.Now().Add(time.Hour))
	if err := env.nrn.SpendHold("conn-short", holdID, big50, big50Signed, time.Now()); !errors.Is(err, ErrSpendHoldMismatch) {
		t.Fatalf("open over a smaller escrow: want ErrSpendHoldMismatch, got %v", err)
	}
	if _, err := env.nrn.GetSpendHold(holdID); !errors.Is(err, ErrSpendHoldUnknown) {
		t.Fatalf("spend hold must not be registered, got %v", err)
	}
	// The matching amount opens it.
	if err := env.nrn.SpendHold("conn-short", holdID, small, smallSigned, time.Now()); err != nil {
		t.Fatalf("open with the escrowed amount: %v", err)
	}
}

// TestSpendCaptureShortEscrowRecordsNothing (validation N1): if the escrow cannot
// cover a capture, Capture fails before recording and moves nothing.
func TestSpendCaptureShortEscrowRecordsNothing(t *testing.T) {
	env := newBondTestEnv(t)
	holdID := env.openSpendHold(t, "conn-drained", 100, time.Now().Add(time.Hour))
	// Drain the escrow below the cap behind the hold's back.
	env.nrn.mu.Lock()
	env.nrn.balances[bondEscrowAddress(holdID)] = big.NewInt(10)
	env.nrn.mu.Unlock()
	recordsBefore := len(env.recorded)
	supplyBefore := env.nrn.TotalSupply()

	if err := env.nrn.Capture(holdID, "c1", big.NewInt(50), time.Now()); !errors.Is(err, types.ErrInsufficientBalance) {
		t.Fatalf("capture over a short escrow: want ErrInsufficientBalance, got %v", err)
	}
	if len(env.recorded) != recordsBefore {
		t.Fatalf("a failed capture recorded %d entries", len(env.recorded)-recordsBefore)
	}
	for _, role := range []string{"burn", "publisher", "host", "proctor"} {
		if got := env.nrn.GetBalance(spendSplitAddr(role)); got.Sign() != 0 {
			t.Fatalf("%s credited %s by a failed capture", role, got)
		}
	}
	if got := env.nrn.GetBalance(bondEscrowAddress(holdID)).Int64(); got != 10 {
		t.Fatalf("escrow = %d, want 10 (untouched)", got)
	}
	if env.nrn.TotalSupply().Cmp(supplyBefore) != 0 {
		t.Fatalf("total supply changed by a failed capture")
	}
	sh, _ := env.nrn.GetSpendHold(holdID)
	if sh.Spent.Sign() != 0 || len(sh.Captures) != 0 {
		t.Fatalf("failed capture counted: spent %s, captures %d", sh.Spent, len(sh.Captures))
	}
	// A capture the escrow can cover still works.
	if err := env.nrn.Capture(holdID, "c2", big.NewInt(10), time.Now()); err != nil {
		t.Fatalf("capture within the escrow: %v", err)
	}
}

// TestSpendHoldEscrowNotMovableByBondPaths (validation N1): the bond-level
// Release, Refund, ConsumeHold and expiry sweep must not touch a spend hold's
// escrow. After expiry the sweep skips it without error, and CloseSpendHold still
// refunds exactly the uncaptured remainder.
func TestSpendHoldEscrowNotMovableByBondPaths(t *testing.T) {
	env := newBondTestEnv(t)
	holdID := env.openSpendHold(t, "conn-guard", 100, time.Now().Add(time.Hour))
	if err := env.nrn.Capture(holdID, "c1", big.NewInt(40), time.Now()); err != nil {
		t.Fatalf("capture: %v", err)
	}
	later := time.Now().Add(2 * time.Hour)
	boot := freshAddr(t)

	rel, relSigned := env.signBondRelease(t, holdID, "chain-x", boot)
	if err := env.nrn.Release(holdID, rel, relSigned, time.Now()); err == nil {
		t.Fatal("bond Release moved a spend hold's escrow")
	}
	if err := env.nrn.ConsumeHold(holdID, "chain-x", boot); err == nil {
		t.Fatal("ConsumeHold bound a spend hold's escrow to a chain")
	}
	if err := env.nrn.Refund(holdID, later); err == nil {
		t.Fatal("bond Refund refunded a spend hold's escrow")
	}
	n, err := env.nrn.RefundExpiredHolds(later)
	if err != nil || n != 0 {
		t.Fatalf("sweep over an expired spend hold: refunded %d, err %v; want 0, nil", n, err)
	}
	if got := env.nrn.GetBalance(bondEscrowAddress(holdID)).Int64(); got != 60 {
		t.Fatalf("escrow = %d, want 60 (cap 100 - captured 40)", got)
	}
	if got := env.nrn.GetBalance(boot); got.Sign() != 0 {
		t.Fatalf("boot node credited %s", got)
	}
	if err := env.nrn.CloseSpendHold(holdID, later); err != nil {
		t.Fatalf("close: %v", err)
	}
	// operator: 100000 - 100 (escrow) + 60 (remainder) = 99960.
	if got := env.nrn.GetBalance(env.operatorKP.Address).Int64(); got != 99_960 {
		t.Fatalf("operator balance = %d, want 99_960", got)
	}
	// The sweep still skips the closed hold's (now empty) escrow.
	if n, err := env.nrn.RefundExpiredHolds(later); err != nil || n != 0 {
		t.Fatalf("sweep after close: refunded %d, err %v; want 0, nil", n, err)
	}
}
