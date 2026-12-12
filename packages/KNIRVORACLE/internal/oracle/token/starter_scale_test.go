package token

import (
	"errors"
	"math/big"
	"testing"
	"time"

	"github.com/knirvcorp/knirvoracle/internal/oracle/crypto"
	"github.com/knirvcorp/knirvoracle/internal/oracle/ledger"
	"github.com/knirvcorp/knirvoracle/internal/oracle/types"
)

// Q505: the starter allowance is 5 NRN = 5 x 10^Decimals() base units (18 decimals,
// nrn.go). These tests run the allowance path at that scale: seed, spend through a
// hold and a capture, split, close, and the fail-closed case where the owner cannot
// fund 5 NRN. The helpers newBondTestEnv, signBondHold, spendHoldID and balanceOf are
// the existing ones; hold caps pass as int64, and 5 x 10^18 fits (max 9.22 x 10^18).

// scaleNRN returns whole x 10^Decimals() for the env's token.
func scaleNRN(e *bondTestEnv, whole int64) *big.Int {
	return new(big.Int).Mul(big.NewInt(whole), new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(e.nrn.Decimals())), nil))
}

// newScaleEnv is a bond test env whose owner holds 100 NRN (at the token's decimals),
// whose hold signer is a fresh developer with no NRN, and whose starter allowance is 5 NRN.
func newScaleEnv(t *testing.T) *bondTestEnv {
	t.Helper()
	env := newBondTestEnv(t)
	dev, err := crypto.GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	env.operatorKP = dev
	hundred := scaleNRN(env, 100)
	env.nrn.balances[env.nrn.Owner()] = new(big.Int).Set(hundred)
	env.nrn.totalSupply = new(big.Int).Set(hundred)
	if err := env.nrn.SetStarterAllowance(scaleNRN(env, 5)); err != nil {
		t.Fatal(err)
	}
	return env
}

func TestStarterScaleFiveNRNIsFiveTimesTenToTheDecimals(t *testing.T) {
	env := newScaleEnv(t)
	if env.nrn.Decimals() != 18 {
		t.Fatalf("token decimals = %d, want 18 (nrn.go)", env.nrn.Decimals())
	}
	want := "5000000000000000000"
	if got := env.nrn.StarterAllowanceAmount().String(); got != want {
		t.Fatalf("configured allowance = %s, want %s", got, want)
	}
	env.seedDeveloper(t)
	if got := env.nrn.StarterAllowanceBalance(env.dev()); got.Cmp(scaleNRN(env, 5)) != 0 {
		t.Fatalf("allowance = %s, want %s", got, scaleNRN(env, 5))
	}
	if got := env.nrn.GetBalance(env.nrn.Owner()); got.Cmp(scaleNRN(env, 95)) != 0 {
		t.Fatalf("owner balance = %s, want %s (100 NRN minus the 5 NRN seed)", got, scaleNRN(env, 95))
	}
	if got := env.nrn.TotalSupply(); got.Cmp(scaleNRN(env, 100)) != 0 {
		t.Fatalf("total supply = %s, want %s (a grant mints nothing)", got, scaleNRN(env, 100))
	}
	if got := env.nrn.GetBalance(env.dev()); got.Sign() != 0 {
		t.Fatalf("developer transferable balance = %s, want 0", got)
	}
	if len(env.recorded) != 1 || env.recorded[0].Kind != ledger.KindStarterAllowance {
		t.Fatalf("recorded = %+v, want exactly one %s record", env.recorded, ledger.KindStarterAllowance)
	}
}

// A 1 NRN metered call fits inside the 5 NRN allowance: capture, the section 7 split, the cap
// and the remainder returned on close, all in 18-decimal base units.
func TestStarterScaleOneNRNCallInsideAFiveNRNAllowance(t *testing.T) {
	env := newScaleEnv(t)
	env.seedDeveloper(t)
	five, one := scaleNRN(env, 5), scaleNRN(env, 1)
	holdID := env.openStarterHold(t, "conn-scale", five.Int64(), time.Now().Add(time.Hour))

	if got := env.nrn.StarterAllowanceBalance(env.dev()); got.Sign() != 0 {
		t.Fatalf("allowance after a 5 NRN hold = %s, want 0", got)
	}
	if err := env.nrn.Capture(holdID, "call-1", one, time.Now()); err != nil {
		t.Fatalf("capture of 1 NRN: %v", err)
	}
	// 50% burn, 25% publisher, 15% host, 10% proctor of exactly 1 NRN.
	for role, whole := range map[string]string{"burn": "500000000000000000", "publisher": "250000000000000000", "host": "150000000000000000", "proctor": "100000000000000000"} {
		if got := env.nrn.GetBalance(spendSplitAddr(role)).String(); got != whole {
			t.Fatalf("%s share = %s, want %s", role, got, whole)
		}
	}
	// The cap still bounds captures: 4 NRN remain, so 4 NRN + 1 base unit is refused.
	over := new(big.Int).Add(scaleNRN(env, 4), big.NewInt(1))
	if err := env.nrn.Capture(holdID, "call-2", over, time.Now()); !errors.Is(err, ErrSpendHoldExhausted) {
		t.Fatalf("over-cap capture = %v, want ErrSpendHoldExhausted", err)
	}
	if err := env.nrn.CloseSpendHold(holdID, time.Now()); err != nil {
		t.Fatalf("close: %v", err)
	}
	if got := env.nrn.StarterAllowanceBalance(env.dev()); got.Cmp(scaleNRN(env, 4)) != 0 {
		t.Fatalf("allowance after close = %s, want %s (the uncaptured 4 NRN)", got, scaleNRN(env, 4))
	}
	if got := env.nrn.GetBalance(env.dev()); got.Sign() != 0 {
		t.Fatalf("developer transferable balance after close = %s, want 0", got)
	}
	// Supply fell only by the burn share of the one captured NRN.
	wantSupply := new(big.Int).Sub(scaleNRN(env, 100), big.NewInt(500000000000000000))
	if got := env.nrn.TotalSupply(); got.Cmp(wantSupply) != 0 {
		t.Fatalf("total supply = %s, want %s", got, wantSupply)
	}
}

// The OLD default (5000000 = 5e-12 NRN) could not pay for one 1 NRN call: this shows
// why the scale mattered, at the token's real decimals.
func TestStarterScaleOldDefaultCannotPayAOneNRNCall(t *testing.T) {
	env := newScaleEnv(t)
	if err := env.nrn.SetStarterAllowance(big.NewInt(5000000)); err != nil {
		t.Fatal(err)
	}
	env.seedDeveloper(t)
	holdID := env.openStarterHold(t, "conn-old", 5000000, time.Now().Add(time.Hour))
	if err := env.nrn.Capture(holdID, "call-1", scaleNRN(env, 1), time.Now()); !errors.Is(err, ErrSpendHoldExhausted) {
		t.Fatalf("1 NRN capture against a 5000000 base-unit hold = %v, want ErrSpendHoldExhausted", err)
	}
}

// If the owner cannot fund 5 NRN the grant fails closed: nothing is minted, moved or recorded.
func TestStarterScaleGrantFailsClosedWhenTheOwnerHasLessThanFiveNRN(t *testing.T) {
	env := newScaleEnv(t)
	short := new(big.Int).Sub(scaleNRN(env, 5), big.NewInt(1))
	env.nrn.balances[env.nrn.Owner()] = new(big.Int).Set(short)
	env.nrn.totalSupply = new(big.Int).Set(short)
	granted, err := env.nrn.GrantStarterAllowance(env.dev(), StarterTierDeveloper)
	if granted || !errors.Is(err, types.ErrInsufficientBalance) {
		t.Fatalf("grant = (%v, %v), want (false, ErrInsufficientBalance)", granted, err)
	}
	if env.nrn.StarterAllowanceGranted(env.dev()) || env.nrn.StarterAllowanceBalance(env.dev()).Sign() != 0 {
		t.Fatal("a failed grant left an allowance behind")
	}
	if got := env.nrn.GetBalance(env.nrn.Owner()); got.Cmp(short) != 0 {
		t.Fatalf("owner balance = %s, want %s unchanged", got, short)
	}
	if got := env.nrn.TotalSupply(); got.Cmp(short) != 0 {
		t.Fatalf("total supply = %s, want %s unchanged", got, short)
	}
	if len(env.recorded) != 0 {
		t.Fatalf("recorded %d records, want 0", len(env.recorded))
	}
}
