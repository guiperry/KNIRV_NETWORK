package ledger

// T-1031 (AT7.6c) test sub-piece by t2v: strict amount parsing on the fee,
// transfer and contract-burn (spend_capture burn) paths. Tests first: the bad-
// amount cases are expected RED on HEAD and GREEN once the strict parser is wired.
// Zero and valid historic amounts must stay green on HEAD (replay unchanged).

import (
	"strings"
	"testing"
)

// extBadAmounts: every case must be refused with state unchanged.
var extBadAmounts = map[string]string{
	"negative":        "-5",
	"negative_large":  "-500",
	"leading_plus":    "+5",
	"exponent":        "1e3",
	"decimal_point":   "5.0",
	"hex":             "0x10",
	"word":            "abc",
	"trailing_junk":   "12a",
	"leading_space":   " 5",
	"overflow_79_dig": strings.Repeat("9", 79),
}

func TestExtTransferRefusesBadAmountsAndLeavesStateUnchanged(t *testing.T) {
	for name, amt := range extBadAmounts {
		t.Run(name, func(t *testing.T) {
			s := guardState(t) // owner 1000, total 1000
			ts, bal, n := snapshot(s)
			err := Apply(s, mustRec(t, 2, KindTokenTransfer, TokenTransfer{From: "owner", To: "alice", Amount: amt, SetNonce: true}))
			if err == nil {
				t.Fatalf("transfer amount %q accepted; alice=%s owner=%s", amt, balOf(s, "alice"), balOf(s, "owner"))
			}
			if ts2, bal2, n2 := snapshot(s); ts2 != ts || bal2 != bal || n2 != n {
				t.Fatalf("refused transfer changed state: supply %s->%s balances %q->%q", ts, ts2, bal, bal2)
			}
		})
	}
}

// A negative transfer must not mint: alice holds 0, a "-500" transfer from alice
// would credit alice and debit owner on HEAD.
func TestExtNegativeTransferCannotMint(t *testing.T) {
	s := guardState(t)
	err := Apply(s, mustRec(t, 2, KindTokenTransfer, TokenTransfer{From: "alice", To: "owner", Amount: "-500", SetNonce: true}))
	if err == nil {
		t.Fatalf("negative transfer accepted: alice=%s owner=%s", balOf(s, "alice"), balOf(s, "owner"))
	}
	if s.TotalSupply != "1000" || balOf(s, "owner") != "1000" || balOf(s, "alice") != "0" {
		t.Fatalf("state moved: supply=%s owner=%s alice=%s", s.TotalSupply, balOf(s, "owner"), balOf(s, "alice"))
	}
}

func TestExtFeeRefusesBadAmountsAndLeavesStateUnchanged(t *testing.T) {
	cases := map[string]TokenFee{
		"negative_burn":   {From: "owner", RewardPool: "pool", Burn: "-5", Reward: "1"},
		"negative_reward": {From: "owner", RewardPool: "pool", Burn: "1", Reward: "-5"},
		"exponent_burn":   {From: "owner", RewardPool: "pool", Burn: "1e3", Reward: "1"},
		"word_reward":     {From: "owner", RewardPool: "pool", Burn: "1", Reward: "abc"},
		"decimal_burn":    {From: "owner", RewardPool: "pool", Burn: "2.5", Reward: "1"},
		"overflow_reward": {From: "owner", RewardPool: "pool", Burn: "1", Reward: strings.Repeat("9", 79)},
	}
	for name, f := range cases {
		t.Run(name, func(t *testing.T) {
			s := guardState(t)
			ts, bal, n := snapshot(s)
			err := Apply(s, mustRec(t, 2, KindTokenFee, f))
			if err == nil {
				t.Fatalf("fee %+v accepted: supply=%s pool=%s", f, s.TotalSupply, balOf(s, "pool"))
			}
			if ts2, bal2, n2 := snapshot(s); ts2 != ts || bal2 != bal || n2 != n || balOf(s, "pool") != "0" {
				t.Fatalf("refused fee changed state: supply %s->%s balances %q->%q", ts, ts2, bal, bal2)
			}
		})
	}
}

// Contract burn = spend_capture burn leg. Escrow "esc" is funded with 100 by a
// valid transfer, then a capture burns from it.
func TestExtSpendCaptureBurnRefusesBadAmountsAndLeavesStateUnchanged(t *testing.T) {
	for name, amt := range map[string]string{
		"negative": "-5", "exponent": "1e2", "word": "abc", "decimal": "2.5",
		"overflow_79_dig": strings.Repeat("9", 79),
	} {
		t.Run(name, func(t *testing.T) {
			s := guardState(t)
			extMustApply(t, s, mustRec(t, 2, KindTokenTransfer, TokenTransfer{From: "owner", To: "esc", Amount: "100", SetNonce: false}))
			extMustApply(t, s, mustRec(t, 3, KindSpendHold, SpendHold{HoldID: "h1", Operator: "owner", Cap: "100", EscrowAddr: "esc", Status: SpendStatusPending}))
			ts, bal, n := snapshot(s)
			esc := balOf(s, "esc")
			err := Apply(s, mustRec(t, 4, KindSpendCapture, SpendCapture{HoldID: "h1", CallID: "c1", Cost: "100", EscrowAddr: "esc", Burn: amt, BurnAddr: "burnsink"}))
			if err == nil {
				t.Fatalf("spend_capture burn %q accepted: supply=%s esc=%s", amt, s.TotalSupply, balOf(s, "esc"))
			}
			if ts2, bal2, n2 := snapshot(s); ts2 != ts || bal2 != bal || n2 != n || balOf(s, "esc") != esc {
				t.Fatalf("refused capture changed state: supply %s->%s balances %q->%q", ts, ts2, bal, bal2)
			}
		})
	}
}

// Zero amounts stay a no-op on the existing write path (green on HEAD).
func TestExtZeroAmountsOnFeeTransferCaptureAreNoOp(t *testing.T) {
	s := guardState(t)
	extMustApply(t, s, mustRec(t, 2, KindTokenTransfer, TokenTransfer{From: "owner", To: "alice", Amount: "0", SetNonce: true}))
	extMustApply(t, s, mustRec(t, 3, KindTokenFee, TokenFee{From: "owner", RewardPool: "pool", Burn: "0", Reward: "0"}))
	if s.TotalSupply != "1000" || balOf(s, "owner") != "1000" || balOf(s, "alice") != "0" || balOf(s, "pool") != "0" {
		t.Fatalf("zero amounts moved state: supply=%s owner=%s alice=%s pool=%s",
			s.TotalSupply, balOf(s, "owner"), balOf(s, "alice"), balOf(s, "pool"))
	}
}

// Replay safety: valid historic amounts give exact, hand-computed balances (green on HEAD).
// mint alice 100 (total 1100); transfer owner->alice 25; fee alice burn 20 reward 30 to pool.
func TestExtValidAmountsReplayIdentical(t *testing.T) {
	recs := []Record{
		genesisRec(t, "1000", "1500"),
		mustRec(t, 2, KindTokenMint, TokenMint{To: "alice", Amount: "100"}),
		mustRec(t, 3, KindTokenTransfer, TokenTransfer{From: "owner", To: "alice", Amount: "25", SetNonce: true}),
		mustRec(t, 4, KindTokenFee, TokenFee{From: "alice", RewardPool: "pool", Burn: "20", Reward: "30"}),
	}
	s, err := Replay(recs)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"owner": "975", "alice": "75", "pool": "30"}
	for addr, v := range want {
		if got := balOf(s, addr); got != v {
			t.Fatalf("%s = %s, want %s", addr, got, v)
		}
	}
	if s.TotalSupply != "1080" {
		t.Fatalf("TotalSupply = %s, want 1080", s.TotalSupply)
	}
}

func extMustApply(t *testing.T, s *State, r Record) {
	t.Helper()
	if err := Apply(s, r); err != nil {
		t.Fatal(err)
	}
}
