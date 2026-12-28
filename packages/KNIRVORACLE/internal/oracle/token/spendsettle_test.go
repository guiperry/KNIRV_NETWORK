package token

import (
	"encoding/json"
	"errors"
	"math/big"
	"testing"
	"time"

	"github.com/knirvcorp/knirvoracle/internal/oracle/ledger"
)

// T-235 K3: batch settle of matured two-phase captures. Builds on the K2 test
// helpers (newK2Env, splitTotals, mustSpent, kindsOf, k2Req). Keys are synthetic.

// k3After is the first whole second at which a reservation made at now matures.
func k3After(now time.Time) time.Time { return now.Add(k2Window + time.Second) }

func mustReserve(t *testing.T, n *NRN, holdID, call, receipt string, cost int64, now time.Time) {
	t.Helper()
	if err := n.CaptureWithReceipt(holdID, call, receipt, big.NewInt(cost), now); err != nil {
		t.Fatalf("capture %s: %v", call, err)
	}
}

func reservationOf(t *testing.T, n *NRN, holdID, call string) ReservationView {
	t.Helper()
	sh, err := n.GetSpendHold(holdID)
	if err != nil {
		t.Fatal(err)
	}
	r, ok := sh.Reserved[call]
	if !ok {
		t.Fatalf("no reservation %s on %s", call, holdID)
	}
	return r
}

// A matured reservation is paid once with the 50/25/15/10 split and the burn
// leaves the supply; a second pass pays nothing and records nothing.
func TestSettleMaturedPaysSplitOnce(t *testing.T) {
	env := newK2Env(t)
	now := time.Now()
	holdID := env.openSpendHold(t, "k3-once", 100, now.Add(2*time.Hour))
	mustReserve(t, env.nrn, holdID, "c1", "r1", 40, now)
	supply := new(big.Int).Set(env.nrn.TotalSupply())

	n, err := env.nrn.SettleMatured(k3After(now), 100)
	if err != nil || n != 1 {
		t.Fatalf("settle = %d, %v; want 1, nil", n, err)
	}
	for role, want := range map[string]int64{"burn": 20, "publisher": 10, "host": 6, "proctor": 4} {
		if got := env.nrn.GetBalance(spendSplitAddr(role)); got.Cmp(big.NewInt(want)) != 0 {
			t.Fatalf("%s pool = %s, want %d", role, got, want)
		}
	}
	if want := new(big.Int).Sub(supply, big.NewInt(20)); env.nrn.TotalSupply().Cmp(want) != 0 {
		t.Fatalf("supply = %s, want %s (burn 20)", env.nrn.TotalSupply(), want)
	}
	if got := env.nrn.GetBalance(bondEscrowAddress(holdID)); got.Cmp(big.NewInt(60)) != 0 {
		t.Fatalf("escrow = %s, want 60", got)
	}
	if r := reservationOf(t, env.nrn, holdID, "c1"); !r.Paid {
		t.Fatalf("reservation not marked paid: %+v", r)
	}
	mustSpent(t, env.nrn, holdID, 40) // Spent is not counted twice

	before := len(env.recorded)
	n, err = env.nrn.SettleMatured(k3After(now).Add(time.Hour), 100)
	if err != nil || n != 0 {
		t.Fatalf("second settle = %d, %v; want 0, nil", n, err)
	}
	if len(env.recorded) != before {
		t.Fatalf("second settle wrote %v", kindsOf(env.recorded[before:]))
	}
	if got := splitTotals(env.nrn); got.Cmp(big.NewInt(40)) != 0 {
		t.Fatalf("split pools = %s after a second pass, want 40 (paid once)", got)
	}
}

// A reservation is not paid while its dispute window is open: matures_at is the
// last second a dispute is accepted, so settle needs now > matures_at.
func TestSettleNotBeforeMaturity(t *testing.T) {
	env := newK2Env(t)
	now := time.Now()
	holdID := env.openSpendHold(t, "k3-edge", 100, now.Add(2*time.Hour))
	mustReserve(t, env.nrn, holdID, "c1", "r1", 40, now)
	edge := time.Unix(int64(reservationOf(t, env.nrn, holdID, "c1").MaturesAtUnix), 0)
	if n, err := env.nrn.SettleMatured(edge, 100); err != nil || n != 0 {
		t.Fatalf("settle at matures_at = %d, %v; want 0 (window still open)", n, err)
	}
	if got := splitTotals(env.nrn); got.Sign() != 0 {
		t.Fatalf("paid %s inside the window", got)
	}
	if n, err := env.nrn.SettleMatured(edge.Add(time.Second), 100); err != nil || n != 1 {
		t.Fatalf("settle one second later = %d, %v; want 1", n, err)
	}
}

// A disputed reservation is never paid (s5).
func TestSettleSkipsDisputed(t *testing.T) {
	env := newK2Env(t)
	now := time.Now()
	holdID := env.openSpendHold(t, "k3-disputed", 100, now.Add(2*time.Hour))
	mustReserve(t, env.nrn, holdID, "c1", "r1", 40, now)
	mustReserve(t, env.nrn, holdID, "c2", "r2", 20, now)
	if err := env.nrn.DisputeByReconciler(k2Req(holdID, "c1", "r1"), now); err != nil {
		t.Fatal(err)
	}
	n, err := env.nrn.SettleMatured(k3After(now), 100)
	if err != nil || n != 1 {
		t.Fatalf("settle = %d, %v; want 1 (only c2)", n, err)
	}
	if got := splitTotals(env.nrn); got.Cmp(big.NewInt(20)) != 0 {
		t.Fatalf("split pools = %s, want 20 (disputed c1 not paid)", got)
	}
	if r := reservationOf(t, env.nrn, holdID, "c1"); r.Paid {
		t.Fatal("disputed reservation marked paid")
	}
}

// Every payout of one pass is ONE ledger batch; a failing batch moves nothing
// and marks nothing paid (s6).
func TestSettleWritesOneBatch(t *testing.T) {
	env := newK2Env(t)
	now := time.Now()
	a := env.openSpendHold(t, "k3-batch-a", 100, now.Add(2*time.Hour))
	b := env.openSpendHold(t, "k3-batch-b", 100, now.Add(2*time.Hour))
	mustReserve(t, env.nrn, a, "c1", "ra1", 10, now)
	mustReserve(t, env.nrn, a, "c2", "ra2", 20, now)
	mustReserve(t, env.nrn, b, "c1", "rb1", 30, now)
	var batches [][]ledger.BatchEntry
	env.nrn.SetRecorderBatch(func(entries []ledger.BatchEntry) error {
		batches = append(batches, entries)
		return nil
	})
	if n, err := env.nrn.SettleMatured(k3After(now), 100); err != nil || n != 3 {
		t.Fatalf("settle = %d, %v; want 3", n, err)
	}
	if len(batches) != 1 || len(batches[0]) != 3 {
		t.Fatalf("settle wrote %d batch(es), want one batch of 3 spend_settle_capture", len(batches))
	}
	for _, e := range batches[0] {
		if e.Kind != ledger.KindSpendSettleCapture {
			t.Fatalf("batch entry kind %s, want spend_settle_capture", e.Kind)
		}
	}

	env2 := newK2Env(t)
	h := env2.openSpendHold(t, "k3-batch-fail", 100, now.Add(2*time.Hour))
	mustReserve(t, env2.nrn, h, "c1", "r1", 40, now)
	env2.setFailingBatchRecorder()
	if n, err := env2.nrn.SettleMatured(k3After(now), 100); err == nil || n != 0 {
		t.Fatalf("settle with a failing batch = %d, %v; want 0 and an error", n, err)
	}
	if got := splitTotals(env2.nrn); got.Sign() != 0 {
		t.Fatalf("failed batch paid %s", got)
	}
	if r := reservationOf(t, env2.nrn, h, "c1"); r.Paid {
		t.Fatal("failed batch marked the reservation paid")
	}
}

// A hold whose escrow does not cover its matured reservations records nothing
// and moves nothing; it is reported and counted (spend_settle_skipped).
func TestSettleBatchShortEscrowRecordsNothing(t *testing.T) {
	env := newK2Env(t)
	now := time.Now()
	holdID := env.openSpendHold(t, "k3-short", 100, now.Add(2*time.Hour))
	mustReserve(t, env.nrn, holdID, "c1", "r1", 40, now)
	env.nrn.balances[bondEscrowAddress(holdID)] = big.NewInt(39) // test hook: drain the escrow
	before := len(env.recorded)
	rep, err := env.nrn.SettleMaturedReport(k3After(now), 100)
	if err != nil || rep.Settled != 0 {
		t.Fatalf("settle = %+v, %v; want 0 settled, nil", rep, err)
	}
	if len(env.recorded) != before {
		t.Fatalf("short escrow wrote %v", kindsOf(env.recorded[before:]))
	}
	if len(rep.Skipped) != 1 || rep.Skipped[0].HoldID != holdID ||
		rep.Skipped[0].Need.Cmp(big.NewInt(40)) != 0 || rep.Skipped[0].Have.Cmp(big.NewInt(39)) != 0 {
		t.Fatalf("skipped = %+v, want hold %s need 40 have 39", rep.Skipped, holdID)
	}
	if got := env.nrn.SpendSettleSkippedTotal(); got != 1 {
		t.Fatalf("skipped total = %d, want 1", got)
	}
	if got := splitTotals(env.nrn); got.Sign() != 0 {
		t.Fatalf("short escrow paid %s", got)
	}
}

// One short hold cannot stall the batch: it is skipped and the others settle
// (v2-R5 per-hold isolation, x9). The short hold sorts first.
func TestShortHoldSkippedOthersSettle(t *testing.T) {
	env := newK2Env(t)
	now := time.Now()
	h1 := env.openSpendHold(t, "k3-iso-1", 100, now.Add(2*time.Hour))
	h2 := env.openSpendHold(t, "k3-iso-2", 100, now.Add(2*time.Hour))
	short, good := h1, h2
	if h2 < h1 {
		short, good = h2, h1
	}
	mustReserve(t, env.nrn, short, "c1", "rs1", 40, now)
	mustReserve(t, env.nrn, good, "c1", "rg1", 40, now)
	env.nrn.balances[bondEscrowAddress(short)] = big.NewInt(1) // test hook
	rep, err := env.nrn.SettleMaturedReport(k3After(now), 100)
	if err != nil || rep.Settled != 1 || len(rep.Skipped) != 1 || rep.Skipped[0].HoldID != short {
		t.Fatalf("settle = %+v, %v; want 1 settled and the short hold skipped", rep, err)
	}
	if r := reservationOf(t, env.nrn, good, "c1"); !r.Paid {
		t.Fatal("covered hold was not settled")
	}
	if r := reservationOf(t, env.nrn, short, "c1"); r.Paid {
		t.Fatal("short hold was settled")
	}
}

// The ledger replays a settle to the same balances, supply and paid flags; a
// hydrated token pays nothing again; a repeated settle record is refused.
func TestSettleIdempotentOnReplay(t *testing.T) {
	env := newK2Env(t)
	now := time.Now()
	holdID := env.openSpendHold(t, "k3-replay", 100, now.Add(2*time.Hour))
	mustReserve(t, env.nrn, holdID, "c1", "r1", 40, now)
	if n, err := env.nrn.SettleMatured(k3After(now), 100); err != nil || n != 1 {
		t.Fatalf("settle = %d, %v", n, err)
	}
	opMint, _ := json.Marshal(ledger.TokenMint{To: env.operatorKP.Address.String(), Amount: "100000"})
	records := append([]ledger.Record{{Seq: 0, Kind: ledger.KindTokenMint, Payload: opMint}}, env.recorded...)
	state, err := ledger.Replay(records)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if state.TotalSupply != "99980" {
		t.Fatalf("replayed supply = %s, want 99980 (burn 20)", state.TotalSupply)
	}
	if got := state.Balances[bondEscrowAddress(holdID).String()]; got != "60" {
		t.Fatalf("replayed escrow = %q, want 60", got)
	}
	if got := state.Balances[spendSplitAddr("publisher").String()]; got != "10" {
		t.Fatalf("replayed publisher pool = %q, want 10", got)
	}
	if rs := state.SpendHolds[holdID].Reserved["c1"]; !rs.Paid || state.SpendHolds[holdID].Spent != "40" {
		t.Fatalf("replayed reservation = %+v spent %s, want paid, spent 40", rs, state.SpendHolds[holdID].Spent)
	}

	fresh := newBondTestEnv(t)
	if err := fresh.nrn.HydrateSpendHolds(state.SpendHolds); err != nil {
		t.Fatalf("hydrate: %v", err)
	}
	if r := reservationOf(t, fresh.nrn, holdID, "c1"); !r.Paid {
		t.Fatal("hydrate dropped the paid flag")
	}
	if n, err := fresh.nrn.SettleMatured(k3After(now).Add(time.Hour), 100); err != nil || n != 0 {
		t.Fatalf("settle after hydrate = %d, %v; want 0 (already paid)", n, err)
	}

	var last ledger.Record
	for _, r := range records {
		if r.Kind == ledger.KindSpendSettleCapture {
			last = r
		}
	}
	dup := last
	dup.Seq = uint64(len(records))
	if _, err := ledger.Replay(append(append([]ledger.Record{}, records...), dup)); err == nil {
		t.Fatal("replay accepted a second spend_settle_capture for the same reservation")
	}
}

// A forged settle record is refused by the ledger: split parts that do not sum
// to the cost, a cost that differs from the reservation, an unknown call.
func TestReplaySettleCaptureRefusesForgedRecord(t *testing.T) {
	env := newK2Env(t)
	now := time.Now()
	holdID := env.openSpendHold(t, "k3-forged", 100, now.Add(2*time.Hour))
	mustReserve(t, env.nrn, holdID, "c1", "r1", 40, now)
	if n, err := env.nrn.SettleMatured(k3After(now), 100); err != nil || n != 1 {
		t.Fatalf("settle = %d, %v", n, err)
	}
	opMint, _ := json.Marshal(ledger.TokenMint{To: env.operatorKP.Address.String(), Amount: "100000"})
	base := append([]ledger.Record{{Seq: 0, Kind: ledger.KindTokenMint, Payload: opMint}}, env.recorded...)
	idx := -1
	for i, r := range base {
		if r.Kind == ledger.KindSpendSettleCapture {
			idx = i
		}
	}
	if idx < 0 {
		t.Fatal("no spend_settle_capture recorded")
	}
	var good ledger.SpendSettleCapture
	if err := json.Unmarshal(base[idx].Payload, &good); err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func(*ledger.SpendSettleCapture){
		"parts exceed cost": func(sc *ledger.SpendSettleCapture) { sc.Publisher = "11" },
		"cost differs":      func(sc *ledger.SpendSettleCapture) { sc.Cost = "41"; sc.ExpertAdvisor = "5" },
		"unknown call":      func(sc *ledger.SpendSettleCapture) { sc.CallID = "c9" },
		"negative part":     func(sc *ledger.SpendSettleCapture) { sc.Burn = "-1"; sc.ExpertAdvisor = "25" },
	} {
		forged := good
		edit(&forged)
		raw, _ := json.Marshal(forged)
		recs := append([]ledger.Record{}, base...)
		recs[idx] = ledger.Record{Seq: recs[idx].Seq, Kind: recs[idx].Kind, Payload: raw}
		if _, err := ledger.Replay(recs); err == nil {
			t.Fatalf("%s: replay accepted a forged spend_settle_capture", name)
		}
	}
}

// A closing hold stays closing until its last reservation is paid, then the same
// settle batch makes it settled.
func TestClosingBecomesSettledAfterLastReservation(t *testing.T) {
	env := newK2Env(t)
	now := time.Now()
	holdID := env.openSpendHold(t, "k3-closing", 100, now.Add(2*time.Hour))
	mustReserve(t, env.nrn, holdID, "c1", "r1", 30, now)
	if err := env.nrn.CloseSpendHold(holdID, now); err != nil {
		t.Fatal(err)
	}
	if sh, _ := env.nrn.GetSpendHold(holdID); sh.Status != spendStatusClosing {
		t.Fatalf("status after close = %s, want closing", sh.Status)
	}
	before := len(env.recorded)
	if n, err := env.nrn.SettleMatured(k3After(now), 100); err != nil || n != 1 {
		t.Fatalf("settle = %d, %v; want 1", n, err)
	}
	if sh, _ := env.nrn.GetSpendHold(holdID); sh.Status != spendStatusSettled {
		t.Fatalf("status after settling the last reservation = %s, want settled", sh.Status)
	}
	added := env.recorded[before:]
	if len(added) != 2 || added[0].Kind != ledger.KindSpendSettleCapture || added[1].Kind != ledger.KindSpendSettle {
		t.Fatalf("settle wrote %v, want [spend_settle_capture spend_settle]", kindsOf(added))
	}
	if got := env.nrn.GetBalance(bondEscrowAddress(holdID)); got.Sign() != 0 {
		t.Fatalf("escrow after the last payout = %s, want 0", got)
	}
}

// max bounds a batch; reservations are taken in call-id order and the rest wait
// for the next pass.
func TestSettleBoundedByMax(t *testing.T) {
	env := newK2Env(t)
	now := time.Now()
	holdID := env.openSpendHold(t, "k3-max", 100, now.Add(2*time.Hour))
	for _, c := range []string{"c5", "c3", "c1", "c4", "c2"} {
		mustReserve(t, env.nrn, holdID, c, "r"+c, 10, now)
	}
	after := k3After(now)
	for i, want := range []int{2, 2, 1, 0} {
		n, err := env.nrn.SettleMatured(after, 2)
		if err != nil || n != want {
			t.Fatalf("pass %d = %d, %v; want %d", i, n, err, want)
		}
		if i == 0 {
			for c, paid := range map[string]bool{"c1": true, "c2": true, "c3": false, "c4": false, "c5": false} {
				if r := reservationOf(t, env.nrn, holdID, c); r.Paid != paid {
					t.Fatalf("after pass 0, %s paid = %v, want %v (call-id order)", c, r.Paid, paid)
				}
			}
		}
	}
}

func TestSettleMaxZeroRefused(t *testing.T) {
	env := newK2Env(t)
	for _, max := range []int{0, -1} {
		if _, err := env.nrn.SettleMatured(time.Now(), max); !errors.Is(err, ErrSettleMaxInvalid) {
			t.Fatalf("max %d: err = %v, want ErrSettleMaxInvalid", max, err)
		}
	}
}

// Settle ignores hold expiry: a reservation made before expiry still pays
// (design v2 N1).
func TestSettleAfterHoldExpiry(t *testing.T) {
	env := newK2Env(t)
	now := time.Now()
	holdID := env.openSpendHold(t, "k3-expiry", 100, now.Add(30*time.Minute))
	mustReserve(t, env.nrn, holdID, "c1", "r1", 40, now)
	if n, err := env.nrn.SettleMatured(k3After(now), 100); err != nil || n != 1 {
		t.Fatalf("settle after hold expiry = %d, %v; want 1", n, err)
	}
}

// A paid reservation cannot be disputed, even with a clock that reads inside its
// old window.
func TestDisputeAfterSettleRefused(t *testing.T) {
	env := newK2Env(t)
	now := time.Now()
	holdID := env.openSpendHold(t, "k3-paid-dispute", 100, now.Add(2*time.Hour))
	mustReserve(t, env.nrn, holdID, "c1", "r1", 40, now)
	if n, err := env.nrn.SettleMatured(k3After(now), 100); err != nil || n != 1 {
		t.Fatalf("settle = %d, %v", n, err)
	}
	before := len(env.recorded)
	if err := env.nrn.DisputeByReconciler(k2Req(holdID, "c1", "r1"), now); !errors.Is(err, ErrDisputeWindowClosed) {
		t.Fatalf("dispute of a paid reservation: err = %v, want ErrDisputeWindowClosed", err)
	}
	if len(env.recorded) != before {
		t.Fatalf("refused dispute wrote %v", kindsOf(env.recorded[before:]))
	}
	mustSpent(t, env.nrn, holdID, 40)
}

// Close pays its hold's matured reservations in the same batch as the refund
// and the status (close integration).
func TestCloseSettlesMaturedInSameBatch(t *testing.T) {
	env := newK2Env(t)
	now := time.Now()
	holdID := env.openSpendHold(t, "k3-close-mature", 100, now.Add(3*time.Hour))
	mustReserve(t, env.nrn, holdID, "c1", "r1", 40, now)
	var batches [][]ledger.BatchEntry
	env.nrn.SetRecorderBatch(func(entries []ledger.BatchEntry) error {
		batches = append(batches, entries)
		return nil
	})
	opBefore := env.nrn.GetBalance(env.operatorKP.Address).Int64()
	if err := env.nrn.CloseSpendHold(holdID, k3After(now)); err != nil {
		t.Fatalf("close: %v", err)
	}
	if len(batches) != 1 || len(batches[0]) != 3 ||
		batches[0][0].Kind != ledger.KindSpendSettleCapture || batches[0][1].Kind != ledger.KindTokenTransfer ||
		batches[0][2].Kind != ledger.KindSpendSettle {
		t.Fatalf("close wrote %d batch(es) %v, want one [spend_settle_capture token_transfer spend_settle]", len(batches), batches)
	}
	if st := batches[0][2].Payload.(ledger.SpendSettle); st.Status != ledger.SpendStatusSettled {
		t.Fatalf("close status = %s, want settled (nothing left outstanding)", st.Status)
	}
	if sh, _ := env.nrn.GetSpendHold(holdID); sh.Status != spendStatusSettled {
		t.Fatalf("status = %s, want settled", sh.Status)
	}
	if got := splitTotals(env.nrn); got.Cmp(big.NewInt(40)) != 0 {
		t.Fatalf("split pools = %s, want 40", got)
	}
	if got := env.nrn.GetBalance(env.operatorKP.Address).Int64(); got != opBefore+60 {
		t.Fatalf("operator = %d, want %d (refund 60)", got, opBefore+60)
	}
	if got := env.nrn.GetBalance(bondEscrowAddress(holdID)); got.Sign() != 0 {
		t.Fatalf("escrow = %s, want 0", got)
	}
}

// Paid reservations are not outstanding: on a closing hold with one paid and one
// open reservation, disputing the open one settles the hold.
func TestDisputeLastAfterSettleSettlesHold(t *testing.T) {
	env := newK2Env(t)
	now := time.Now()
	later := now.Add(30 * time.Minute)
	holdID := env.openSpendHold(t, "k3-paid-outstanding", 100, now.Add(3*time.Hour))
	mustReserve(t, env.nrn, holdID, "c1", "r1", 40, now)
	mustReserve(t, env.nrn, holdID, "c2", "r2", 20, later)
	if err := env.nrn.CloseSpendHold(holdID, now); err != nil {
		t.Fatal(err)
	}
	// c1 matures, c2 is still inside its window.
	if n, err := env.nrn.SettleMatured(k3After(now), 100); err != nil || n != 1 {
		t.Fatalf("settle = %d, %v; want 1 (c1)", n, err)
	}
	if sh, _ := env.nrn.GetSpendHold(holdID); sh.Status != spendStatusClosing {
		t.Fatalf("status = %s, want closing (c2 outstanding)", sh.Status)
	}
	if err := env.nrn.DisputeByReconciler(k2Req(holdID, "c2", "r2"), k3After(now)); err != nil {
		t.Fatalf("dispute c2: %v", err)
	}
	if sh, _ := env.nrn.GetSpendHold(holdID); sh.Status != spendStatusSettled {
		t.Fatalf("status after disputing the last outstanding reservation = %s, want settled", sh.Status)
	}
}
