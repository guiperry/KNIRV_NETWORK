package economics

import (
	"math/big"
	"strings"
	"testing"

	"github.com/knirvcorp/knirvoracle/internal/oracle/token"
	"go.uber.org/zap"
)

// Q506 F2: the minimum stake is 1000 WHOLE NRN, converted with the token's own
// Decimals() (nrn.go sets 18) in math/big. The old literal 1000000000 was
// 10^-9 NRN at 18 decimals, so effectively no minimum.

// minStakeToken builds an NRN token whose owner holds 10000 NRN (supply) and whose
// max supply is 20000 NRN, both computed from the token's decimals.
func minStakeToken(t *testing.T) *token.NRN {
	t.Helper()
	scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(18), nil)
	supply := new(big.Int).Mul(big.NewInt(10000), scale)
	maxSupply := new(big.Int).Mul(big.NewInt(20000), scale)
	nrn, err := token.NewNRN("NRN", "NRN", supply, maxSupply, strings.Repeat("01", 32))
	if err != nil {
		t.Fatal(err)
	}
	if nrn.Decimals() != 18 {
		t.Fatalf("test assumes the 18-decimal token of nrn.go, got %d", nrn.Decimals())
	}
	return nrn
}

// whole returns n x 10^Decimals() of the token.
func whole(nrn *token.NRN, n int64) *big.Int {
	return new(big.Int).Mul(big.NewInt(n), new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(nrn.Decimals())), nil))
}

func TestDefaultMinStakeIs1000NRNAtTheTokensDecimals(t *testing.T) {
	nrn := minStakeToken(t)
	sm := NewEconomicsEngine(nrn, zap.NewNop()).GetStakingManager()
	if got, want := sm.MinStake(), whole(nrn, 1000); got.Cmp(want) != 0 {
		t.Fatalf("default minimum = %s, want %s (1000 NRN)", got, want)
	}
	if sm.MinStake().String() != "1000000000000000000000" {
		t.Fatalf("1000 NRN at 18 decimals = %s, want 1000000000000000000000", sm.MinStake())
	}
	if sm.MinStake().Cmp(big.NewInt(1000000000)) == 0 {
		t.Fatal("the minimum is still the old literal 1000000000")
	}
	if DefaultMinStakeNRN != 1000 {
		t.Fatalf("DefaultMinStakeNRN = %d, want 1000", DefaultMinStakeNRN)
	}
	if got := sm.GetStakingStats()["min_stake"]; got != sm.MinStake().String() {
		t.Fatalf("stats min_stake = %v, want %s", got, sm.MinStake())
	}
}

// Below, at and above the minimum, at the 18-decimal scale. A refused stake moves
// nothing: no stake, no escrow, balance and total staked unchanged.
func TestStakeBelowAtAboveTheMinimum(t *testing.T) {
	for _, tc := range []struct {
		name    string
		amount  func(nrn *token.NRN) *big.Int
		wantErr bool
	}{
		{"1 NRN", func(n *token.NRN) *big.Int { return whole(n, 1) }, true},
		{"old literal 1e9 base units", func(*token.NRN) *big.Int { return big.NewInt(1_000_000_000) }, true},
		{"1000 NRN minus 1 base unit", func(n *token.NRN) *big.Int { return new(big.Int).Sub(whole(n, 1000), big.NewInt(1)) }, true},
		{"exactly 1000 NRN", func(n *token.NRN) *big.Int { return whole(n, 1000) }, false},
		{"1000 NRN plus 1 base unit", func(n *token.NRN) *big.Int { return new(big.Int).Add(whole(n, 1000), big.NewInt(1)) }, false},
		{"2000 NRN", func(n *token.NRN) *big.Int { return whole(n, 2000) }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			nrn := minStakeToken(t)
			sm := NewEconomicsEngine(nrn, zap.NewNop()).GetStakingManager()
			owner := nrn.Owner()
			before := nrn.GetBalance(owner)
			amount := tc.amount(nrn)
			_, err := sm.Stake(owner, amount)
			if tc.wantErr {
				if err == nil || !strings.Contains(err.Error(), "below minimum") {
					t.Fatalf("stake %s: err = %v, want a below-minimum refusal", amount, err)
				}
				if got := nrn.GetBalance(owner); got.Cmp(before) != 0 {
					t.Fatalf("a refused stake moved NRN: balance %s -> %s", before, got)
				}
				if stats := sm.GetStakingStats(); stats["total_staked"] != "0" {
					t.Fatalf("a refused stake changed total staked: %v", stats["total_staked"])
				}
				return
			}
			if err != nil {
				t.Fatalf("stake %s: %v", amount, err)
			}
			if got := nrn.GetBalance(owner); new(big.Int).Sub(before, got).Cmp(amount) != 0 {
				t.Fatalf("balance %s -> %s, want exactly %s locked", before, got, amount)
			}
		})
	}
}

// The minimum comes from Decimals() and a whole-NRN setter; zero is refused and the
// minimum is left alone.
func TestSetMinStakeNRNUsesDecimalsAndRefusesZero(t *testing.T) {
	nrn := minStakeToken(t)
	sm := NewEconomicsEngine(nrn, zap.NewNop()).GetStakingManager()
	if err := sm.SetMinStakeNRN(0); err == nil {
		t.Fatal("a zero minimum was accepted")
	}
	if sm.MinStake().Cmp(whole(nrn, 1000)) != 0 {
		t.Fatalf("a refused SetMinStakeNRN(0) changed the minimum to %s", sm.MinStake())
	}
	if err := sm.SetMinStakeNRN(5); err != nil {
		t.Fatal(err)
	}
	if sm.MinStake().Cmp(whole(nrn, 5)) != 0 || sm.MinStake().String() != "5000000000000000000" {
		t.Fatalf("5 NRN minimum = %s, want 5000000000000000000", sm.MinStake())
	}
	if _, err := sm.Stake(nrn.Owner(), new(big.Int).Sub(whole(nrn, 5), big.NewInt(1))); err == nil {
		t.Fatal("5 NRN minus 1 base unit was accepted under a 5 NRN minimum")
	}
	if _, err := sm.Stake(nrn.Owner(), whole(nrn, 5)); err != nil {
		t.Fatalf("exactly 5 NRN: %v", err)
	}
	// A whole-NRN value near the top of uint64 converts without overflow.
	if err := sm.SetMinStakeNRN(^uint64(0)); err != nil {
		t.Fatal(err)
	}
	want := new(big.Int).Mul(new(big.Int).SetUint64(^uint64(0)), new(big.Int).Exp(big.NewInt(10), big.NewInt(18), nil))
	if sm.MinStake().Cmp(want) != 0 {
		t.Fatalf("max uint64 NRN minimum = %s, want %s", sm.MinStake(), want)
	}
}

// Raising the minimum never touches an existing stake: it stays active with its
// amount, can be unstaked partly (the remainder may be below the new minimum), and
// only NEW stakes and top-ups must meet the minimum.
func TestRaisingTheMinimumLeavesExistingStakesValid(t *testing.T) {
	nrn := minStakeToken(t)
	sm := NewEconomicsEngine(nrn, zap.NewNop()).GetStakingManager()
	owner := nrn.Owner()
	tiny := big.NewInt(2_000_000_000)
	// A stake made under the OLD tiny minimum (the live situation).
	if err := sm.SetMinStake(big.NewInt(1_000_000_000)); err != nil {
		t.Fatal(err)
	}
	if _, err := sm.Stake(owner, tiny); err != nil {
		t.Fatalf("old-scale stake: %v", err)
	}
	// The new default takes over.
	if err := sm.SetMinStakeNRN(DefaultMinStakeNRN); err != nil {
		t.Fatal(err)
	}
	st, err := sm.GetStake(owner)
	if err != nil {
		t.Fatalf("existing stake lookup: %v", err)
	}
	if st.Amount.Cmp(tiny) != 0 || st.Status != StakeStatusActive {
		t.Fatalf("existing stake changed: amount %s status %v", st.Amount, st.Status)
	}
	if got := sm.GetStakingStats()["total_staked"]; got != tiny.String() {
		t.Fatalf("total staked = %v, want %s", got, tiny)
	}
	// It can still be (partly) unstaked: no forced unstake, no minimum check there.
	if err := sm.Unstake(owner, big.NewInt(1_000_000_000)); err != nil {
		t.Fatalf("partial unstake of an old-scale stake: %v", err)
	}
	// A top-up below the new minimum is refused (the minimum applies to every Stake call) ...
	if _, err := sm.Stake(owner, big.NewInt(1)); err == nil {
		t.Fatal("a 1 base-unit top-up was accepted under a 1000 NRN minimum")
	}
	// ... and a top-up of at least the minimum is accepted on top of the old stake.
	if _, err := sm.Stake(owner, whole(nrn, 1000)); err != nil {
		t.Fatalf("1000 NRN top-up: %v", err)
	}
}
