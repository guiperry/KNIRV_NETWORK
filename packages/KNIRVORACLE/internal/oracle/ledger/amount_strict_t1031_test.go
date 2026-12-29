package ledger

// T-1031 (AT7.6c): token_transfer, token_fee and the spend_capture burn must
// refuse negative, non-decimal and overflowing amounts before any state moves.
// Empty is refused (OQ-1409), zero stays a no-op, and valid historic amounts keep the state root.

import (
	"strings"
	"testing"
)

// goldenT1031Root is the StateRoot of replayFixtureT1031 on HEAD (pinned from a
// red run of this test on the pre-T-1031 tree; see the T-1031 report).
const goldenT1031Root = "ff04bc06be8ef4fdbeda952d6987db4c5fa192a8f8ee64c834f8c3548c228047"

var badT1031 = map[string]string{
	"negative":        "-5",
	"exponent":        "1e12",
	"hex":             "0x10",
	"decimal_point":   "5.0",
	"leading_plus":    "+5",
	"leading_space":   " 5",
	"trailing_junk":   "12a",
	"word":            "abc",
	"overflow_79_dig": strings.Repeat("9", 79),
}

// t1031State: owner holds 1000, escrow holds 500, cap 1500.
func t1031State(t *testing.T) *State {
	t.Helper()
	s, err := Replay([]Record{
		genesisRec(t, "1000", "1500"),
		mustRec(t, 2, KindTokenTransfer, TokenTransfer{From: "owner", To: "escrow", Amount: "500", SetNonce: false}),
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestTransferRefusesBadAmountsAndLeavesStateUnchanged(t *testing.T) {
	for name, amt := range badT1031 {
		t.Run(name, func(t *testing.T) {
			s := t1031State(t)
			ts, bal, n := snapshot(s)
			err := Apply(s, mustRec(t, 3, KindTokenTransfer, TokenTransfer{From: "owner", To: "alice", Amount: amt, SetNonce: true}))
			if err == nil {
				t.Fatalf("transfer amount %q accepted", amt)
			}
			if ts2, bal2, n2 := snapshot(s); ts2 != ts || bal2 != bal || n2 != n {
				t.Fatalf("refused transfer changed state: supply %s->%s balances %q->%q", ts, ts2, bal, bal2)
			}
		})
	}
}

func TestFeeRefusesBadBurnOrRewardAndLeavesStateUnchanged(t *testing.T) {
	for name, amt := range badT1031 {
		for _, field := range []string{"burn", "reward"} {
			t.Run(field+"_"+name, func(t *testing.T) {
				s := t1031State(t)
				ts, bal, n := snapshot(s)
				f := TokenFee{From: "owner", RewardPool: "pool", Burn: "1", Reward: "1"}
				if field == "burn" {
					f.Burn = amt
				} else {
					f.Reward = amt
				}
				if err := Apply(s, mustRec(t, 3, KindTokenFee, f)); err == nil {
					t.Fatalf("fee %s %q accepted", field, amt)
				}
				if ts2, bal2, n2 := snapshot(s); ts2 != ts || bal2 != bal || n2 != n {
					t.Fatalf("refused fee changed state")
				}
			})
		}
	}
}

func TestSpendCaptureBurnRefusesBadAmountAndLeavesStateUnchanged(t *testing.T) {
	for name, amt := range badT1031 {
		t.Run(name, func(t *testing.T) {
			s := t1031State(t)
			if err := Apply(s, mustRec(t, 3, KindSpendHold, SpendHold{HoldID: "h1", Cap: "100", EscrowAddr: "escrow", Status: SpendStatusPending})); err != nil {
				t.Fatal(err)
			}
			ts, bal, n := snapshot(s)
			escrow := s.Balances["escrow"]
			err := Apply(s, mustRec(t, 4, KindSpendCapture, SpendCapture{HoldID: "h1", CallID: "c1", Cost: "10", EscrowAddr: "escrow", Burn: amt, BurnAddr: "burnaddr"}))
			if err == nil {
				t.Fatalf("spend_capture burn %q accepted", amt)
			}
			if ts2, bal2, n2 := snapshot(s); ts2 != ts || bal2 != bal || n2 != n || s.Balances["escrow"] != escrow {
				t.Fatalf("refused capture changed state")
			}
		})
	}
}

// Empty and zero burn/transfer/fee fields stay no-ops (existing logs carry them).
// Zero burn/transfer/fee fields stay no-ops (green on HEAD and after the fix).
func TestZeroAmountsStayNoOp(t *testing.T) {
	s := t1031State(t)
	if err := Apply(s, mustRec(t, 3, KindTokenTransfer, TokenTransfer{From: "owner", To: "alice", Amount: "0"})); err != nil {
		t.Fatalf("zero transfer refused: %v", err)
	}
	if err := Apply(s, mustRec(t, 4, KindTokenFee, TokenFee{From: "owner", RewardPool: "pool", Burn: "0", Reward: "0"})); err != nil {
		t.Fatalf("zero fee refused: %v", err)
	}
	if s.TotalSupply != "1000" {
		t.Fatalf("zero amounts changed supply: %s", s.TotalSupply)
	}
}

// OQ-1409 ruling: an empty amount is refused on transfer, fee (burn and reward)
// and spend_capture burn, with state unchanged.
// Each case sets up its state first, then takes the snapshot, then makes the one
// refused live write. The snapshot is taken right before the refused Apply, so
// setup writes cannot count as a state change caused by the refusal (rev4 fix).
func TestEmptyAmountsRefusedAndLeaveStateUnchanged(t *testing.T) {
	cases := map[string]struct {
		setup func(*testing.T, *State)
		bad   Record
	}{
		"transfer": {
			setup: func(t *testing.T, s *State) {},
			bad:   mustRec(t, 3, KindTokenTransfer, TokenTransfer{From: "owner", To: "alice", Amount: ""}),
		},
		"fee_burn": {
			setup: func(t *testing.T, s *State) {},
			bad:   mustRec(t, 3, KindTokenFee, TokenFee{From: "owner", RewardPool: "pool", Burn: "", Reward: "1"}),
		},
		"fee_reward": {
			setup: func(t *testing.T, s *State) {},
			bad:   mustRec(t, 3, KindTokenFee, TokenFee{From: "owner", RewardPool: "pool", Burn: "1", Reward: ""}),
		},
		"capture_burn": {
			setup: func(t *testing.T, s *State) {
				extMustApply(t, s, mustRec(t, 3, KindTokenTransfer, TokenTransfer{From: "owner", To: "esc", Amount: "100"}))
				extMustApply(t, s, mustRec(t, 4, KindSpendHold, SpendHold{HoldID: "h1", Operator: "owner", Cap: "100", EscrowAddr: "esc", Status: SpendStatusPending}))
			},
			bad: mustRec(t, 5, KindSpendCapture, SpendCapture{HoldID: "h1", CallID: "c1", Cost: "100", EscrowAddr: "esc", Burn: "", BurnAddr: "burnsink"}),
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			s := t1031State(t)
			c.setup(t, s)
			ts, bal, n := snapshot(s)
			esc := balOf(s, "esc")
			if err := Apply(s, c.bad); err == nil {
				t.Fatalf("live empty %s amount accepted", name)
			}
			if ts2, bal2, n2 := snapshot(s); ts2 != ts || bal2 != bal || n2 != n || balOf(s, "esc") != esc {
				t.Fatalf("refused empty %s changed state: supply %s->%s balances %q->%q", name, ts, ts2, bal, bal2)
			}
		})
	}
}

// Replay keeps HEAD's lenient reading of historic empty fields: an empty amount
// is zero, so a record written before T-1031 replays to the same state as before.
// Live writes (Apply) refuse the same record (test above).
func TestReplayEmptyAmountIsZero(t *testing.T) {
	cases := map[string]Record{
		"transfer":   mustRec(t, 2, KindTokenTransfer, TokenTransfer{From: "owner", To: "alice", Amount: "", SetNonce: true}),
		"fee_burn":   mustRec(t, 2, KindTokenFee, TokenFee{From: "owner", RewardPool: "pool", Burn: "", Reward: "0"}),
		"fee_reward": mustRec(t, 2, KindTokenFee, TokenFee{From: "owner", RewardPool: "pool", Burn: "0", Reward: ""}),
	}
	for name, rec := range cases {
		t.Run(name, func(t *testing.T) {
			s, err := Replay([]Record{genesisRec(t, "1000", "1500"), rec})
			if err != nil {
				t.Fatalf("replay of historic empty %s refused: %v", name, err)
			}
			if s.TotalSupply != "1000" || balOf(s, "owner") != "1000" || balOf(s, "alice") != "0" || balOf(s, "pool") != "0" {
				t.Fatalf("replayed empty %s not a zero no-op: supply=%s owner=%s alice=%s pool=%s",
					name, s.TotalSupply, balOf(s, "owner"), balOf(s, "alice"), balOf(s, "pool"))
			}
		})
	}
	// Historic empty capture burn: replays as a zero burn (no escrow move).
	s, err := Replay([]Record{
		genesisRec(t, "1000", "1500"),
		mustRec(t, 2, KindTokenTransfer, TokenTransfer{From: "owner", To: "esc", Amount: "100"}),
		mustRec(t, 3, KindSpendHold, SpendHold{HoldID: "h1", Operator: "owner", Cap: "100", EscrowAddr: "esc", Status: SpendStatusPending}),
		mustRec(t, 4, KindSpendCapture, SpendCapture{HoldID: "h1", CallID: "c1", Cost: "100", EscrowAddr: "esc", Burn: "", BurnAddr: "burnsink"}),
	})
	if err != nil {
		t.Fatalf("replay of historic empty capture burn refused: %v", err)
	}
	// Escrow keeps its 100 (funded by the transfer above); the empty burn moves nothing.
	if s.TotalSupply != "1000" || balOf(s, "esc") != "100" || balOf(s, "burnsink") != "0" {
		t.Fatalf("replayed empty capture burn moved state: supply=%s esc=%s burnsink=%s",
			s.TotalSupply, balOf(s, "esc"), balOf(s, "burnsink"))
	}
}

// replayFixtureT1031 holds only valid historic amounts (digits, leading zeros,
// zero). Its root must not change under T-1031; empty fields are refused (OQ-1409).
func replayFixtureT1031(t *testing.T) *State {
	t.Helper()
	s, err := Replay([]Record{
		genesisRec(t, "1000", "1500"),
		mustRec(t, 2, KindTokenTransfer, TokenTransfer{From: "owner", To: "escrow", Amount: "500"}),
		mustRec(t, 3, KindTokenTransfer, TokenTransfer{From: "owner", To: "alice", Amount: "007", SetNonce: true}),
		mustRec(t, 4, KindTokenTransfer, TokenTransfer{From: "alice", To: "bob", Amount: "0", SetNonce: true}),
		mustRec(t, 5, KindTokenFee, TokenFee{From: "alice", RewardPool: "pool", Burn: "2", Reward: "3"}),
		mustRec(t, 7, KindSpendHold, SpendHold{HoldID: "h1", Cap: "100", EscrowAddr: "escrow", Status: SpendStatusPending}),
		mustRec(t, 8, KindSpendCapture, SpendCapture{HoldID: "h1", CallID: "c1", Cost: "10", EscrowAddr: "escrow", Burn: "4", BurnAddr: "burnaddr"}),
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestValidHistoricAmountsReplayRootUnchanged(t *testing.T) {
	root, err := StateRoot(replayFixtureT1031(t))
	if err != nil {
		t.Fatal(err)
	}
	if goldenT1031Root == "" {
		t.Fatalf("golden root not pinned; HEAD root is %s", root)
	}
	if root != goldenT1031Root {
		t.Fatalf("state root changed: got %s want %s", root, goldenT1031Root)
	}
}

// goldenT1031NonCanonicalRoot is the StateRoot of replayNonCanonicalT1031 on HEAD
// (pinned from HEAD code; HEAD reads these unparsable historic amounts leniently).
const goldenT1031NonCanonicalRoot = "14d3d410991f3906935b0febe4dce448d3d064709db0c81087ab46e7009710c6"

// replayNonCanonicalT1031 holds historic non-empty amounts that are not plain
// unsigned decimals. They were written before T-1031 and must replay to HEAD's
// state, not abort replay.
func replayNonCanonicalT1031(t *testing.T) *State {
	t.Helper()
	s, err := Replay([]Record{
		genesisRec(t, "1000", "1500"),
		mustRec(t, 2, KindTokenTransfer, TokenTransfer{From: "owner", To: "alice", Amount: "5.0", SetNonce: true}),
		mustRec(t, 3, KindTokenTransfer, TokenTransfer{From: "owner", To: "bob", Amount: "+5", SetNonce: true}),
		mustRec(t, 4, KindTokenFee, TokenFee{From: "owner", RewardPool: "pool", Burn: "1e3", Reward: "0x10"}),
		mustRec(t, 5, KindSpendHold, SpendHold{HoldID: "h1", Cap: "100", EscrowAddr: "escrow", Status: SpendStatusPending}),
		mustRec(t, 6, KindSpendCapture, SpendCapture{HoldID: "h1", CallID: "c1", Cost: "10", EscrowAddr: "escrow", Burn: "12a", BurnAddr: "burnaddr"}),
	})
	if err != nil {
		t.Fatalf("replay of historic non-canonical amounts refused: %v", err)
	}
	return s
}

func TestReplayNonCanonicalHistoricAmountsReplayToHeadRoot(t *testing.T) {
	root, err := StateRoot(replayNonCanonicalT1031(t))
	if err != nil {
		t.Fatal(err)
	}
	if goldenT1031NonCanonicalRoot == "" {
		t.Fatalf("golden root not pinned; HEAD root is %s", root)
	}
	if root != goldenT1031NonCanonicalRoot {
		t.Fatalf("state root changed: got %s want %s", root, goldenT1031NonCanonicalRoot)
	}
}

// Live refusals must not echo the raw amount into the error text.
func TestLiveAmountErrorsDoNotEchoRawAmount(t *testing.T) {
	const secret = "SECRETamt77"
	for _, kind := range []string{"transfer", "fee", "capture", "mint", "burn"} {
		t.Run(kind, func(t *testing.T) {
			s := guardState(t)
			var r Record
			switch kind {
			case "transfer":
				r = mustRec(t, 2, KindTokenTransfer, TokenTransfer{From: "owner", To: "alice", Amount: secret, SetNonce: true})
			case "fee":
				r = mustRec(t, 2, KindTokenFee, TokenFee{From: "owner", RewardPool: "pool", Burn: secret, Reward: "0"})
			case "mint":
				r = mustRec(t, 2, KindTokenMint, TokenMint{To: "alice", Amount: secret})
			case "burn":
				r = mustRec(t, 2, KindTokenBurn, TokenBurn{From: "owner", Amount: secret})
			case "capture":
				r = mustRec(t, 2, KindSpendCapture, SpendCapture{HoldID: "missing", CallID: "c1", Cost: "1", Burn: secret, BurnAddr: "burnsink"})
			}
			err := Apply(s, r)
			if err == nil {
				t.Fatalf("%s with bad amount accepted", kind)
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("%s error echoes raw amount: %v", kind, err)
			}
		})
	}
}
