package token

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"testing"
	"time"

	"github.com/knirvcorp/knirvoracle/internal/oracle/ledger"
	"github.com/knirvcorp/knirvoracle/internal/oracle/types"
)

// M5-4a: a root promoted from the replicated ledger knows the same spend holds as the
// source and cannot be made to overspend them.
//
// IN-PROCESS PROOF, NOT A REAL OUTAGE (owner decision O-6 A). No process is stopped,
// no network or follower sync runs and no root epoch is asserted (Q459b). It proves:
// the durable ledger records of a source Oracle, replayed into a deterministic
// ledger.State and loaded into a FRESH NRN the way Oracle.hydrateLedgerState does
// (Hydrate then HydrateSpendHolds), give a node whose per-Connection holds, balances
// and capture decisions equal the source's.

// promotedHolds names the four holds of the source node: open (no capture), partially
// captured, fully captured and closed (settled).
type promotedHolds struct {
	open, partial, full, closed string
}

func buildPromotedSource(t *testing.T, now time.Time) (*bondTestEnv, promotedHolds) {
	t.Helper()
	src := newBondTestEnv(t)
	exp := now.Add(time.Hour)
	h := promotedHolds{
		open:    src.openSpendHold(t, "conn-promo-open", 100, exp),
		partial: src.openSpendHold(t, "conn-promo-partial", 100, exp),
		full:    src.openSpendHold(t, "conn-promo-full", 60, exp),
		closed:  src.openSpendHold(t, "conn-promo-closed", 100, exp),
	}
	// partially captured: one plain capture and one receipt-gated capture (65 of 100)
	if err := src.nrn.Capture(h.partial, "call-1", big.NewInt(40), now); err != nil {
		t.Fatalf("partial capture 1: %v", err)
	}
	if err := src.nrn.CaptureWithReceipt(h.partial, "call-2", "rcpt-promo-0001", big.NewInt(25), now); err != nil {
		t.Fatalf("partial capture 2: %v", err)
	}
	// fully captured (60 of 60)
	if err := src.nrn.Capture(h.full, "call-1", big.NewInt(60), now); err != nil {
		t.Fatalf("full capture: %v", err)
	}
	// closed: capture 30, then settle (the remainder 70 goes back to the operator)
	if err := src.nrn.Capture(h.closed, "call-1", big.NewInt(30), now); err != nil {
		t.Fatalf("closed capture: %v", err)
	}
	if err := src.nrn.CloseSpendHold(h.closed, now); err != nil {
		t.Fatalf("close: %v", err)
	}
	return src, h
}

// promoteFromRecords replays records and loads the state into a fresh NRN exactly in the
// order of Oracle.hydrateLedgerState (Hydrate, then HydrateSpendHolds). The fresh node
// has its own keys and an empty recorder list; nothing is copied from the source object.
func promoteFromRecords(t *testing.T, src *bondTestEnv, records []ledger.Record) *bondTestEnv {
	t.Helper()
	state, err := ledger.Replay(records)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	total := big.NewInt(0)
	if state.TotalSupply != "" {
		var ok bool
		if total, ok = new(big.Int).SetString(state.TotalSupply, 10); !ok {
			t.Fatalf("total supply %q is not a decimal integer", state.TotalSupply)
		}
	}
	balances := make(map[string]*big.Int, len(state.Balances))
	for addr, raw := range state.Balances {
		amount, ok := new(big.Int).SetString(raw, 10)
		if !ok {
			t.Fatalf("balance for %s = %q is not a decimal integer", addr, raw)
		}
		balances[addr] = amount
	}
	dst := newBondTestEnv(t)
	owner := src.ownerKP.Address.String()
	if err := dst.nrn.Hydrate(src.nrn.ChainID(), owner, total, balances, state.Nonces, state.Registered, state.Bonds); err != nil {
		t.Fatalf("hydrate: %v", err)
	}
	if err := dst.nrn.HydrateSpendHolds(state.SpendHolds); err != nil {
		t.Fatalf("hydrate spend holds: %v", err)
	}
	return dst
}

// sourceRecords is the source's durable ledger: the operator's initial funding (not
// recorded by the test env, prepended as TestSpendFailoverReplay does) plus every
// record the source wrote.
func sourceRecords(t *testing.T, src *bondTestEnv) []ledger.Record {
	t.Helper()
	opMint, err := json.Marshal(ledger.TokenMint{To: src.operatorKP.Address.String(), Amount: "100000"})
	if err != nil {
		t.Fatal(err)
	}
	return append([]ledger.Record{{Seq: 0, Kind: ledger.KindTokenMint, Payload: opMint}}, src.recorded...)
}

// viewMismatch returns "" when two hold views are equal, else what differs.
func viewMismatch(a, b *SpendHoldView) string {
	switch {
	case a.HoldID != b.HoldID:
		return fmt.Sprintf("hold id %q vs %q", a.HoldID, b.HoldID)
	case a.ConnectionID != b.ConnectionID:
		return fmt.Sprintf("connection %q vs %q", a.ConnectionID, b.ConnectionID)
	case a.Operator != b.Operator:
		return fmt.Sprintf("operator %s vs %s", a.Operator, b.Operator)
	case a.Cap.Cmp(b.Cap) != 0:
		return fmt.Sprintf("cap %s vs %s", a.Cap, b.Cap)
	case a.Spent.Cmp(b.Spent) != 0:
		return fmt.Sprintf("spent %s vs %s", a.Spent, b.Spent)
	case a.RootRegistryID != b.RootRegistryID:
		return fmt.Sprintf("root registry %q vs %q", a.RootRegistryID, b.RootRegistryID)
	case a.ExpiresAtUnix != b.ExpiresAtUnix:
		return fmt.Sprintf("expiry %d vs %d", a.ExpiresAtUnix, b.ExpiresAtUnix)
	case a.Status != b.Status:
		return fmt.Sprintf("status %q vs %q", a.Status, b.Status)
	case len(a.Captures) != len(b.Captures):
		return fmt.Sprintf("%d captures vs %d", len(a.Captures), len(b.Captures))
	}
	for call, cost := range a.Captures {
		other, ok := b.Captures[call]
		if !ok || cost.Cmp(other) != 0 {
			return fmt.Sprintf("capture %q = %s vs %v", call, cost, other)
		}
	}
	return ""
}

// holdMismatches compares every named hold on both nodes and returns the differences.
func holdMismatches(src, dst *bondTestEnv, h promotedHolds) []string {
	var out []string
	for name, id := range map[string]string{"open": h.open, "partial": h.partial, "full": h.full, "closed": h.closed} {
		a, errA := src.nrn.GetSpendHold(id)
		b, errB := dst.nrn.GetSpendHold(id)
		if errA != nil || errB != nil {
			out = append(out, fmt.Sprintf("%s: get source=%v promoted=%v", name, errA, errB))
			continue
		}
		if d := viewMismatch(a, b); d != "" {
			out = append(out, name+": "+d)
		}
	}
	return out
}

// balanceMismatches compares the balances that the holds move: the operator, each hold's
// escrow and the four split destinations.
func balanceMismatches(src, dst *bondTestEnv, h promotedHolds) []string {
	addrs := map[string]types.Address{"operator": src.operatorKP.Address}
	for name, id := range map[string]string{"escrow-open": h.open, "escrow-partial": h.partial, "escrow-full": h.full, "escrow-closed": h.closed} {
		addrs[name] = src.nrn.spendHolds[id].EscrowAddr
	}
	for _, role := range []string{"burn", "publisher", "host", "proctor"} {
		addrs["split-"+role] = spendSplitAddr(role)
	}
	var out []string
	for name, addr := range addrs {
		if a, b := src.nrn.GetBalance(addr), dst.nrn.GetBalance(addr); a.Cmp(b) != 0 {
			out = append(out, fmt.Sprintf("%s balance %s vs %s", name, a, b))
		}
	}
	return out
}

// The promoted node's holds, balances and capture decisions equal the source's.
func TestPromotedRootHoldsMatchSourceLedger(t *testing.T) {
	now := time.Now()
	src, h := buildPromotedSource(t, now)
	dst := promoteFromRecords(t, src, sourceRecords(t, src))

	// 1. Every hold view equals the source's (open, partially captured, fully captured, closed).
	if diff := holdMismatches(src, dst, h); len(diff) != 0 {
		t.Fatalf("promoted holds differ from the source: %v", diff)
	}
	// 2. The money the holds moved matches too.
	if diff := balanceMismatches(src, dst, h); len(diff) != 0 {
		t.Fatalf("promoted balances differ from the source: %v", diff)
	}
	// 3. Spot values, so equality of two wrong things cannot pass.
	if v, _ := dst.nrn.GetSpendHold(h.partial); v.Spent.Cmp(big.NewInt(65)) != 0 || len(v.Captures) != 2 {
		t.Fatalf("partial hold on the promoted node: spent %s captures %d, want 65 and 2", v.Spent, len(v.Captures))
	}
	if v, _ := dst.nrn.GetSpendHold(h.closed); v.Status != spendStatusSettled || v.Spent.Cmp(big.NewInt(30)) != 0 {
		t.Fatalf("closed hold on the promoted node: status %q spent %s, want settled and 30", v.Status, v.Spent)
	}
	// 4. The receipt bound on the source is still bound on the promoted node: a repeat is
	// idempotent and the same receipt for another call is refused.
	if err := dst.nrn.CaptureWithReceipt(h.partial, "call-2", "rcpt-promo-0001", big.NewInt(25), now); err != nil {
		t.Fatalf("idempotent receipt repeat on the promoted node: %v", err)
	}
	if err := dst.nrn.CaptureWithReceipt(h.partial, "call-9", "rcpt-promo-0001", big.NewInt(1), now); !errors.Is(err, ErrSpendReceiptReused) {
		t.Fatalf("reused receipt on the promoted node = %v, want ErrSpendReceiptReused", err)
	}
	if v, _ := dst.nrn.GetSpendHold(h.partial); v.Spent.Cmp(big.NewInt(65)) != 0 {
		t.Fatalf("a receipt repeat changed Spent to %s, want 65", v.Spent)
	}
}

// No overspend on the promoted node: a capture beyond a hold's cap is refused and
// changes nothing, a closed hold refuses captures, and the promoted node takes the
// same decision as the source for every probe.
func TestPromotedRootRefusesOverCapCapture(t *testing.T) {
	now := time.Now()
	src, h := buildPromotedSource(t, now)
	dst := promoteFromRecords(t, src, sourceRecords(t, src))

	probes := []struct {
		name   string
		hold   string
		call   string
		cost   int64
		wantIs error // nil = must succeed
	}{
		{"partial over cap by one", h.partial, "call-over", 36, ErrSpendHoldExhausted},
		{"partial exactly to cap", h.partial, "call-fit", 35, nil},
		{"partial after reaching cap", h.partial, "call-after", 1, ErrSpendHoldExhausted},
		{"full hold any capture", h.full, "call-extra", 1, ErrSpendHoldExhausted},
		{"closed hold", h.closed, "call-late", 1, ErrSpendHoldClosed},
		{"open hold over cap", h.open, "call-big", 101, ErrSpendHoldExhausted},
		{"open hold within cap", h.open, "call-ok", 100, nil},
		{"open hold after reaching cap", h.open, "call-more", 1, ErrSpendHoldExhausted},
	}
	for _, p := range probes {
		errSrc := src.nrn.Capture(p.hold, p.call, big.NewInt(p.cost), now)
		errDst := dst.nrn.Capture(p.hold, p.call, big.NewInt(p.cost), now)
		if p.wantIs == nil {
			if errSrc != nil || errDst != nil {
				t.Fatalf("%s: source=%v promoted=%v, want both to succeed", p.name, errSrc, errDst)
			}
			continue
		}
		if !errors.Is(errSrc, p.wantIs) || !errors.Is(errDst, p.wantIs) {
			t.Fatalf("%s: source=%v promoted=%v, want both %v", p.name, errSrc, errDst, p.wantIs)
		}
	}
	// A refused capture changed nothing on the promoted node, and no hold exceeds its cap.
	for name, id := range map[string]string{"open": h.open, "partial": h.partial, "full": h.full, "closed": h.closed} {
		v, err := dst.nrn.GetSpendHold(id)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if v.Spent.Cmp(v.Cap) > 0 {
			t.Fatalf("%s: promoted Spent %s exceeds Cap %s", name, v.Spent, v.Cap)
		}
	}
	// After the same successful captures the two nodes still agree.
	if diff := holdMismatches(src, dst, h); len(diff) != 0 {
		t.Fatalf("holds diverged after identical captures: %v", diff)
	}
	if diff := balanceMismatches(src, dst, h); len(diff) != 0 {
		t.Fatalf("balances diverged after identical captures: %v", diff)
	}
}

// Sensitivity check for the comparison itself: a promoted node built from a ledger
// that LACKS the source's last record must be reported as different. Without this a
// comparison that always says "equal" would pass the tests above.
func TestPromotedRootComparisonDetectsMissingRecord(t *testing.T) {
	now := time.Now()
	src, h := buildPromotedSource(t, now)
	records := sourceRecords(t, src)
	dst := promoteFromRecords(t, src, records[:len(records)-1])
	if len(holdMismatches(src, dst, h)) == 0 && len(balanceMismatches(src, dst, h)) == 0 {
		t.Fatal("a promoted node missing the last ledger record compared equal to the source")
	}
}
