package ledger

// T-1016 (AT7.6b): token_mint and token_burn must refuse negative, non-decimal,
// overflowing and over-cap amounts, leave state unchanged on refusal, and keep
// zero amounts as a documented no-op (existing logs may carry them).

import (
	"strings"
	"testing"
)

// guardState returns a replayed state: owner holds 1000, total 1000, cap 1500.
func guardState(t *testing.T) *State {
	t.Helper()
	s, err := Replay([]Record{genesisRec(t, "1000", "1500")})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// balOf reads a balance with the ledger's own absent-means-zero rule.
func balOf(s *State, addr string) string {
	if v := s.Balances[addr]; v != "" {
		return v
	}
	return "0"
}

func snapshot(s *State) (string, string, int) {
	return s.TotalSupply, balOf(s, "alice") + "|" + balOf(s, "owner"), len(s.Balances)
}

func TestMintRefusesBadAmountsAndLeavesStateUnchanged(t *testing.T) {
	bad := map[string]string{
		"negative":        "-5",
		"negative_large":  "-500",
		"exponent":        "1e12",
		"hex":             "0x10",
		"decimal_point":   "5.0",
		"leading_plus":    "+5",
		"leading_space":   " 5",
		"trailing_junk":   "12a",
		"empty":           "",
		"word":            "abc",
		"overflow_79_dig": strings.Repeat("9", 79),
	}
	for name, amt := range bad {
		t.Run(name, func(t *testing.T) {
			s := guardState(t)
			ts, bal, n := snapshot(s)
			err := Apply(s, mustRec(t, 2, KindTokenMint, TokenMint{To: "alice", Amount: amt}))
			if err == nil {
				t.Fatalf("mint amount %q accepted; TotalSupply=%s", amt, s.TotalSupply)
			}
			if ts2, bal2, n2 := snapshot(s); ts2 != ts || bal2 != bal || n2 != n {
				t.Fatalf("refused mint changed state: supply %s->%s balances %q->%q", ts, ts2, bal, bal2)
			}
		})
	}
}

func TestBurnRefusesBadAmountsAndLeavesStateUnchanged(t *testing.T) {
	bad := map[string]string{
		"negative":        "-5",
		"exponent":        "1e3",
		"hex":             "0x10",
		"decimal_point":   "1.5",
		"trailing_junk":   "3x",
		"empty":           "",
		"overflow_79_dig": strings.Repeat("9", 79),
	}
	for name, amt := range bad {
		t.Run(name, func(t *testing.T) {
			s := guardState(t)
			ts, bal, n := snapshot(s)
			err := Apply(s, mustRec(t, 2, KindTokenBurn, TokenBurn{From: "owner", Amount: amt, Reason: "test"}))
			if err == nil {
				t.Fatalf("burn amount %q accepted; TotalSupply=%s", amt, s.TotalSupply)
			}
			if ts2, bal2, n2 := snapshot(s); ts2 != ts || bal2 != bal || n2 != n {
				t.Fatalf("refused burn changed state: supply %s->%s balances %q->%q", ts, ts2, bal, bal2)
			}
		})
	}
}

func TestMintRefusesOverCap(t *testing.T) {
	s := guardState(t)
	if err := Apply(s, mustRec(t, 2, KindTokenMint, TokenMint{To: "alice", Amount: "501"})); err == nil {
		t.Fatalf("mint past cap 1500 accepted; TotalSupply=%s", s.TotalSupply)
	}
	if s.TotalSupply != "1000" {
		t.Fatalf("refused over-cap mint moved supply to %s", s.TotalSupply)
	}
}

func TestMintAtExactCapAccepted(t *testing.T) {
	s := guardState(t)
	if err := Apply(s, mustRec(t, 2, KindTokenMint, TokenMint{To: "alice", Amount: "500"})); err != nil {
		t.Fatalf("mint to exact cap refused: %v", err)
	}
	if s.TotalSupply != "1500" {
		t.Fatalf("TotalSupply=%s want 1500", s.TotalSupply)
	}
}

func TestBurnCannotExceedSupply(t *testing.T) {
	s := guardState(t)
	// Balance inflated beyond total supply: the supply check must refuse the burn.
	s.Balances["alice"] = "5000"
	if err := Apply(s, mustRec(t, 2, KindTokenBurn, TokenBurn{From: "alice", Amount: "2000", Reason: "test"})); err == nil {
		t.Fatalf("burn above total supply accepted; TotalSupply=%s", s.TotalSupply)
	}
	if s.TotalSupply != "1000" || s.Balances["alice"] != "5000" {
		t.Fatalf("refused burn changed state: supply=%s alice=%s", s.TotalSupply, s.Balances["alice"])
	}
}

func TestZeroMintAndBurnAreNoOp(t *testing.T) {
	s := guardState(t)
	ts, bal, _ := snapshot(s)
	if err := Apply(s, mustRec(t, 2, KindTokenMint, TokenMint{To: "alice", Amount: "0"})); err != nil {
		t.Fatalf("zero mint refused: %v", err)
	}
	if err := Apply(s, mustRec(t, 3, KindTokenBurn, TokenBurn{From: "owner", Amount: "0", Reason: "test"})); err != nil {
		t.Fatalf("zero burn refused: %v", err)
	}
	if ts2, bal2, _ := snapshot(s); ts2 != ts || bal2 != bal {
		t.Fatalf("zero amounts changed state: supply %s->%s balances %q->%q", ts, ts2, bal, bal2)
	}
}

func TestValidMintBurnReplayIdentical(t *testing.T) {
	recs := []Record{
		genesisRec(t, "1000", "1500"),
		mustRec(t, 2, KindTokenMint, TokenMint{To: "alice", Amount: "300"}),
		mustRec(t, 3, KindTokenBurn, TokenBurn{From: "alice", Amount: "100", Reason: "test"}),
	}
	s, err := Replay(recs)
	if err != nil {
		t.Fatal(err)
	}
	if s.TotalSupply != "1200" || s.Balances["alice"] != "200" || s.Balances["owner"] != "1000" {
		t.Fatalf("golden mismatch: supply=%s alice=%s owner=%s", s.TotalSupply, s.Balances["alice"], s.Balances["owner"])
	}
}
