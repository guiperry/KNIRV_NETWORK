package ledger

// T-1016 (AT7.6b) extra guards, authored by t35 as a test-only patch.
// Covers failure paths the first guard file does not: non-ASCII digits,
// whitespace-only input, the 78-digit boundary, and leading zeros (a canonical
// form question, pinned here so a change is deliberate).

import (
	"strings"
	"testing"
)

func TestMintAndBurnRefuseNonASCIIDigits(t *testing.T) {
	bad := map[string]string{
		// Arabic-Indic digits 3 4.
		"arabic_indic": "\u0663\u0664",

		// Fullwidth 500.
		"fullwidth": "\uff15\uff10\uff10",

		"nbsp_suffix": "5\u00a0",

		"zero_width": "5\u200b",

		"combining_mark": "5\u0301",
	}
	for name, amt := range bad {
		t.Run("mint_"+name, func(t *testing.T) {
			s := guardState(t)
			ts, bal, n := snapshot(s)
			if err := Apply(s, mustRec(t, 2, KindTokenMint, TokenMint{To: "alice", Amount: amt})); err == nil {
				t.Fatalf("mint amount %q accepted", amt)
			}
			if ts2, bal2, n2 := snapshot(s); ts2 != ts || bal2 != bal || n2 != n {
				t.Fatalf("refused mint changed state")
			}
		})
		t.Run("burn_"+name, func(t *testing.T) {
			s := guardState(t)
			ts, bal, n := snapshot(s)
			if err := Apply(s, mustRec(t, 2, KindTokenBurn, TokenBurn{From: "owner", Amount: amt, Reason: "test"})); err == nil {
				t.Fatalf("burn amount %q accepted", amt)
			}
			if ts2, bal2, n2 := snapshot(s); ts2 != ts || bal2 != bal || n2 != n {
				t.Fatalf("refused burn changed state")
			}
		})
	}
}

func TestMintRefusesWhitespaceOnly(t *testing.T) {
	for _, amt := range []string{"   ", "\t", "\n", "5\n", "\t5"} {
		s := guardState(t)
		ts, bal, n := snapshot(s)
		if err := Apply(s, mustRec(t, 2, KindTokenMint, TokenMint{To: "alice", Amount: amt})); err == nil {
			t.Fatalf("mint amount %q accepted", amt)
		}
		if ts2, bal2, n2 := snapshot(s); ts2 != ts || bal2 != bal || n2 != n {
			t.Fatalf("refused mint %q changed state", amt)
		}
	}
}

// 78 digits is the parser limit. A 78-digit value far above the cap must be
// refused by the cap check, not by the parser, and must leave state unchanged.
func TestMintAtMaxDigitsAboveCapRefused(t *testing.T) {
	s := guardState(t)
	ts, bal, n := snapshot(s)
	amt := strings.Repeat("9", maxAmountDigits)
	err := Apply(s, mustRec(t, 2, KindTokenMint, TokenMint{To: "alice", Amount: amt}))
	if err == nil {
		t.Fatal("78-digit mint above cap accepted")
	}
	if !strings.Contains(err.Error(), "cap") {
		t.Fatalf("want cap error, got: %v", err)
	}
	if ts2, bal2, n2 := snapshot(s); ts2 != ts || bal2 != bal || n2 != n {
		t.Fatal("refused max-digit mint changed state")
	}
}

// One digit over the limit is refused by the parser before any arithmetic.
func TestMintOneOverMaxDigitsRefused(t *testing.T) {
	s := guardState(t)
	amt := strings.Repeat("1", maxAmountDigits+1)
	if err := Apply(s, mustRec(t, 2, KindTokenMint, TokenMint{To: "alice", Amount: amt})); err == nil {
		t.Fatal("79-digit mint accepted")
	}
}

// Canonical-form pin: leading zeros are valid decimal and parse to the same
// integer. "007" must mint exactly 7. If the policy changes to refuse leading
// zeros, this test is the one to change, deliberately.
func TestMintLeadingZerosParseAsDecimal(t *testing.T) {
	s := guardState(t)
	if err := Apply(s, mustRec(t, 2, KindTokenMint, TokenMint{To: "alice", Amount: "007"})); err != nil {
		t.Fatalf("leading-zero mint refused: %v", err)
	}
	if s.TotalSupply != "1007" || s.Balances["alice"] != "7" {
		t.Fatalf("supply=%s alice=%s, want 1007 and 7", s.TotalSupply, s.Balances["alice"])
	}
}
