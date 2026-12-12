package governance

import (
	"encoding/json"
	"errors"
	"math"
	"math/big"
	"testing"

	"github.com/knirvcorp/knirvoracle/internal/oracle/types"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

func testAddr(b byte) types.Address {
	var a types.Address
	a[0] = b
	return a
}

func bigStr(s string) *big.Int {
	v, ok := new(big.Int).SetString(s, 10)
	if !ok {
		panic("bad int " + s)
	}
	return v
}

func newGS(t *testing.T) *GovernanceSystem {
	t.Helper()
	return NewGovernanceSystem(zap.NewNop())
}

// The default is 1000 whole NRN at 18 decimals, never the old 6-decimal literal.
func TestDefaultMinValidatorStakeIs1000NRNAt18Decimals(t *testing.T) {
	got := DefaultNetworkParameters().MinValidatorStake
	if want := bigStr("1000000000000000000000"); got.Cmp(want) != 0 {
		t.Fatalf("default MinValidatorStake = %s, want %s", got, want)
	}
	if got.Cmp(big.NewInt(1000000000)) == 0 {
		t.Fatal("default is still the legacy 1e9 literal")
	}
}

// Whole NRN x 10^decimals through math/big: exact at 6 and 18 decimals, and no
// uint64 overflow for the largest whole value.
func TestMinValidatorStakeBaseUnitsIsExactAndOverflowFree(t *testing.T) {
	cases := []struct {
		whole    uint64
		decimals uint8
		want     string
	}{
		{1000, 6, "1000000000"},
		{1000, 18, "1000000000000000000000"},
		{1, 0, "1"},
		{math.MaxUint64, 18, "18446744073709551615000000000000000000"},
	}
	for _, c := range cases {
		if got := MinValidatorStakeBaseUnits(c.whole, c.decimals); got.String() != c.want {
			t.Errorf("%d x 10^%d = %s, want %s", c.whole, c.decimals, got, c.want)
		}
	}
}

func TestSetMinValidatorStakeNRNRejectsZero(t *testing.T) {
	gs := newGS(t)
	before := new(big.Int).Set(gs.params.MinValidatorStake)
	if err := gs.SetMinValidatorStakeNRN(0, 18); err == nil {
		t.Fatal("zero minimum accepted")
	}
	if gs.params.MinValidatorStake.Cmp(before) != 0 {
		t.Fatal("a refused call changed the minimum")
	}
}

// Boundary in BASE UNITS at 18 decimals: min-1 refused, min and min+1 accepted,
// on both RegisterValidator and UpdateValidatorStake.
func TestValidatorStakeBoundaryAtTheTokensDecimals(t *testing.T) {
	gs := newGS(t)
	if err := gs.SetMinValidatorStakeNRN(1000, 18); err != nil {
		t.Fatal(err)
	}
	min := MinValidatorStakeBaseUnits(1000, 18)
	minus := new(big.Int).Sub(min, big.NewInt(1))
	plus := new(big.Int).Add(min, big.NewInt(1))

	if _, err := gs.RegisterValidator(&ValidatorRegistration{Address: testAddr(1), StakedAmount: minus}); !errors.Is(err, ErrInsufficientStake) {
		t.Fatalf("min-1 register: err = %v, want ErrInsufficientStake", err)
	}
	// The old slip: 1e9 base units (1000 NRN at 6 decimals) must now be refused.
	if _, err := gs.RegisterValidator(&ValidatorRegistration{Address: testAddr(1), StakedAmount: big.NewInt(1000000000)}); !errors.Is(err, ErrInsufficientStake) {
		t.Fatalf("legacy 1e9 register: err = %v, want ErrInsufficientStake", err)
	}
	if _, err := gs.RegisterValidator(&ValidatorRegistration{Address: testAddr(2), StakedAmount: min}); err != nil {
		t.Fatalf("min register: %v", err)
	}
	if _, err := gs.RegisterValidator(&ValidatorRegistration{Address: testAddr(3), StakedAmount: plus}); err != nil {
		t.Fatalf("min+1 register: %v", err)
	}
	// Top-up boundary: a validator that starts small (registered under the old
	// minimum) may top up only to min or more.
	gs.params.MinValidatorStake = big.NewInt(1000000000) // legacy
	if _, err := gs.RegisterValidator(&ValidatorRegistration{Address: testAddr(4), StakedAmount: big.NewInt(5000000000)}); err != nil {
		t.Fatalf("legacy-era register: %v", err)
	}
	if err := gs.SetMinValidatorStakeNRN(1000, 18); err != nil {
		t.Fatal(err)
	}
	if err := gs.UpdateValidatorStake(testAddr(4), minus); !errors.Is(err, ErrInsufficientStake) {
		t.Fatalf("top-up to min-1: err = %v, want ErrInsufficientStake", err)
	}
	if err := gs.UpdateValidatorStake(testAddr(4), min); err != nil {
		t.Fatalf("top-up to min: %v", err)
	}
	if err := gs.UpdateValidatorStake(testAddr(4), new(big.Int).Add(min, big.NewInt(2))); err != nil {
		t.Fatalf("top-up to min+2: %v", err)
	}
}

// Existing validators and their stakes are untouched by changing the minimum.
func TestExistingValidatorsAreUntouchedWhenTheMinimumChanges(t *testing.T) {
	gs := newGS(t)
	gs.params.MinValidatorStake = big.NewInt(1000000000) // legacy state
	small := big.NewInt(5000000000)                      // 5e9 base units, far below the new minimum
	if _, err := gs.RegisterValidator(&ValidatorRegistration{Address: testAddr(9), StakedAmount: small}); err != nil {
		t.Fatal(err)
	}
	if err := gs.SetMinValidatorStakeNRN(1000, 18); err != nil {
		t.Fatal(err)
	}
	v, err := gs.GetValidator(testAddr(9))
	if err != nil || v.StakedAmount.Cmp(small) != 0 || !v.Active {
		t.Fatalf("existing validator changed: %+v err=%v", v, err)
	}
}

func hydrateWithMin(t *testing.T, gs *GovernanceSystem, min *big.Int) {
	t.Helper()
	params := DefaultNetworkParameters()
	params.MinValidatorStake = min
	raw, err := json.Marshal(snapshot{Params: params, Votes: map[string]map[string]*Vote{}})
	if err != nil {
		t.Fatal(err)
	}
	if err := gs.Hydrate(raw); err != nil {
		t.Fatal(err)
	}
}

// A snapshot persisted with the legacy 1e9 gets the configured minimum; any other
// persisted value (a governance vote) is kept; with nothing configured Hydrate
// changes nothing.
func TestHydrateReplacesOnlyTheLegacyMinimum(t *testing.T) {
	configured := MinValidatorStakeBaseUnits(1000, 18)

	gs := newGS(t)
	if err := gs.SetMinValidatorStakeNRN(1000, 18); err != nil {
		t.Fatal(err)
	}
	hydrateWithMin(t, gs, big.NewInt(1000000000))
	if gs.params.MinValidatorStake.Cmp(configured) != 0 {
		t.Fatalf("legacy value kept: %s", gs.params.MinValidatorStake)
	}

	gs = newGS(t)
	if err := gs.SetMinValidatorStakeNRN(1000, 18); err != nil {
		t.Fatal(err)
	}
	voted := bigStr("5000000000000000000")
	hydrateWithMin(t, gs, voted)
	if gs.params.MinValidatorStake.Cmp(voted) != 0 {
		t.Fatalf("a deliberate persisted value was overwritten: %s", gs.params.MinValidatorStake)
	}

	gs = newGS(t) // SetMinValidatorStakeNRN never called
	hydrateWithMin(t, gs, big.NewInt(1000000000))
	if gs.params.MinValidatorStake.Cmp(big.NewInt(1000000000)) != 0 {
		t.Fatalf("Hydrate changed the value with nothing configured: %s", gs.params.MinValidatorStake)
	}
}

func newObservedGS(t *testing.T) (*GovernanceSystem, *observer.ObservedLogs) {
	t.Helper()
	core, logs := observer.New(zapcore.InfoLevel)
	return NewGovernanceSystem(zap.New(core)), logs
}

// SUP 22:28: the legacy default migrates ONCE with old and new in the log; a
// custom persisted value is kept, warned about, and never rewritten; hydrating
// the migrated state again is idempotent (no second migration, no change).
func TestHydrateMigrationIsLoggedOnceAndRestartIsIdempotent(t *testing.T) {
	configured := MinValidatorStakeBaseUnits(1000, 18)
	gs, logs := newObservedGS(t)
	if err := gs.SetMinValidatorStakeNRN(1000, 18); err != nil {
		t.Fatal(err)
	}
	hydrateWithMin(t, gs, big.NewInt(1000000000))
	migrated := logs.FilterMessageSnippet("migrated from the legacy").All()
	if len(migrated) != 1 {
		t.Fatalf("migration log lines = %d, want 1", len(migrated))
	}
	fields := migrated[0].ContextMap()
	if fields["old"] != "1000000000" || fields["new"] != configured.String() {
		t.Fatalf("migration log old/new = %v", fields)
	}
	// Restart: the persisted state now carries the migrated value.
	gs2, logs2 := newObservedGS(t)
	if err := gs2.SetMinValidatorStakeNRN(1000, 18); err != nil {
		t.Fatal(err)
	}
	hydrateWithMin(t, gs2, new(big.Int).Set(gs.params.MinValidatorStake))
	if gs2.params.MinValidatorStake.Cmp(configured) != 0 {
		t.Fatalf("restart changed the value: %s", gs2.params.MinValidatorStake)
	}
	if logs2.Len() != 0 {
		t.Fatalf("an idempotent restart logged: %v", logs2.All())
	}
}

func TestHydrateKeepsAndWarnsOnACustomValueWithoutRewriting(t *testing.T) {
	gs, logs := newObservedGS(t)
	if err := gs.SetMinValidatorStakeNRN(1000, 18); err != nil {
		t.Fatal(err)
	}
	custom := bigStr("5000000000000000000")
	hydrateWithMin(t, gs, custom)
	if gs.params.MinValidatorStake.Cmp(custom) != 0 {
		t.Fatalf("custom value rewritten: %s", gs.params.MinValidatorStake)
	}
	if n := len(logs.FilterMessageSnippet("keeping the persisted").All()); n != 1 {
		t.Fatalf("warning lines = %d, want 1", n)
	}
	if n := len(logs.FilterMessageSnippet("migrated from the legacy").All()); n != 0 {
		t.Fatalf("a custom value was logged as migrated")
	}
}

// Fresh state (nothing hydrated): the configured default applies.
func TestFreshStateUsesTheConfiguredMinimum(t *testing.T) {
	gs := newGS(t)
	if err := gs.SetMinValidatorStakeNRN(2500, 18); err != nil {
		t.Fatal(err)
	}
	if want := "2500000000000000000000"; gs.params.MinValidatorStake.String() != want {
		t.Fatalf("fresh min = %s, want %s", gs.params.MinValidatorStake, want)
	}
}

// SUP 22:54: the minimum never blocks a DECREASE or an EXIT of an existing
// validator (F2 kept unstake/remainder below the minimum allowed); it applies to
// new registrations and to a top-up that lands below it.
func TestExistingSmallValidatorCanReduceAndExitButNewOnesBelowMinAreRefused(t *testing.T) {
	gs := newGS(t)
	gs.params.MinValidatorStake = big.NewInt(1000000000) // legacy
	if _, err := gs.RegisterValidator(&ValidatorRegistration{Address: testAddr(7), StakedAmount: big.NewInt(5000000000)}); err != nil {
		t.Fatal(err)
	}
	if err := gs.SetMinValidatorStakeNRN(1000, 18); err != nil {
		t.Fatal(err)
	}
	// Decrease below the (new) minimum: allowed.
	if err := gs.UpdateValidatorStake(testAddr(7), big.NewInt(2000000000)); err != nil {
		t.Fatalf("reduce: %v", err)
	}
	// Same value (not a rise): allowed.
	if err := gs.UpdateValidatorStake(testAddr(7), big.NewInt(2000000000)); err != nil {
		t.Fatalf("unchanged: %v", err)
	}
	// A small top-up that still lands below the minimum: refused.
	if err := gs.UpdateValidatorStake(testAddr(7), big.NewInt(3000000000)); !errors.Is(err, ErrInsufficientStake) {
		t.Fatalf("small top-up: err = %v, want ErrInsufficientStake", err)
	}
	// Down to zero (exit): allowed; the validator can also be removed.
	if err := gs.UpdateValidatorStake(testAddr(7), big.NewInt(0)); err != nil {
		t.Fatalf("exit to zero: %v", err)
	}
	if err := gs.RemoveValidator(testAddr(7)); err != nil {
		t.Fatalf("remove: %v", err)
	}
	// A NEW validator below the minimum: refused.
	if _, err := gs.RegisterValidator(&ValidatorRegistration{Address: testAddr(8), StakedAmount: big.NewInt(5000000000)}); !errors.Is(err, ErrInsufficientStake) {
		t.Fatalf("new below min: err = %v, want ErrInsufficientStake", err)
	}
}

// A negative stake is never accepted (the decrease rule must not open it).
func TestNegativeStakeIsRefused(t *testing.T) {
	gs := newGS(t)
	if err := gs.SetMinValidatorStakeNRN(1000, 18); err != nil {
		t.Fatal(err)
	}
	min := MinValidatorStakeBaseUnits(1000, 18)
	if _, err := gs.RegisterValidator(&ValidatorRegistration{Address: testAddr(5), StakedAmount: min}); err != nil {
		t.Fatal(err)
	}
	if err := gs.UpdateValidatorStake(testAddr(5), big.NewInt(-1)); !errors.Is(err, ErrInsufficientStake) {
		t.Fatalf("negative stake: err = %v, want ErrInsufficientStake", err)
	}
	if v, _ := gs.GetValidator(testAddr(5)); v.StakedAmount.Cmp(min) != 0 {
		t.Fatalf("stake changed by a refused update: %s", v.StakedAmount)
	}
}
