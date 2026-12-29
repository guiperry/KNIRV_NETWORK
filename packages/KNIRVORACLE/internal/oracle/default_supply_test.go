package oracle

import (
	"math/big"
	"testing"
)

// Q506 S1: the default supply is 1000 / 1 trillion WHOLE NRN at the token's decimals (the old
// literals were those whole amounts read at 6 decimals). The env overrides still win.

func wholeAtTokenDecimals(t *testing.T, whole int64) *big.Int {
	t.Helper()
	d := scaleTestToken(t).Decimals()
	scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(d)), nil)
	return new(big.Int).Mul(big.NewInt(whole), scale)
}

func TestDefaultSupplyIsWholeNRNAtTheTokensDecimals(t *testing.T) {
	cfg := DefaultOracleConfig()
	if want := wholeAtTokenDecimals(t, 1000); cfg.InitialSupply.Cmp(want) != 0 {
		t.Fatalf("initial supply = %s, want 1000 NRN = %s", cfg.InitialSupply, want)
	}
	if want := wholeAtTokenDecimals(t, 1_000_000_000_000); cfg.MaxSupply.Cmp(want) != 0 {
		t.Fatalf("max supply = %s, want 1 trillion NRN = %s", cfg.MaxSupply, want)
	}
	if cfg.InitialSupply.Cmp(cfg.MaxSupply) >= 0 {
		t.Fatal("initial supply must stay below the max supply")
	}
	if cfg.InitialSupply.String() == "1000000000" || cfg.MaxSupply.String() == "10000000000" {
		t.Fatal("the default is still the old 6-decimal literal")
	}
}

// Each call returns its own big.Int values: mutating one config cannot change the next.
func TestDefaultSupplyIsNotShared(t *testing.T) {
	a := DefaultOracleConfig()
	a.InitialSupply.SetInt64(7)
	a.MaxSupply.SetInt64(8)
	b := DefaultOracleConfig()
	if b.InitialSupply.Cmp(big.NewInt(7)) == 0 || b.MaxSupply.Cmp(big.NewInt(8)) == 0 {
		t.Fatal("DefaultOracleConfig returned a shared supply value")
	}
}

func TestLoadConfigDefaultsToTheWholeNRNSupply(t *testing.T) {
	clearStarterEnv(t)
	t.Setenv("ORACLE_INITIAL_SUPPLY", "")
	t.Setenv("ORACLE_MAX_SUPPLY", "")
	cfg, err := LoadConfigFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.InitialSupply.Cmp(wholeAtTokenDecimals(t, 1000)) != 0 || cfg.MaxSupply.Cmp(wholeAtTokenDecimals(t, 1_000_000_000_000)) != 0 {
		t.Fatalf("env-free supply = %s / %s, want 1000 / 1 trillion NRN", cfg.InitialSupply, cfg.MaxSupply)
	}
}

// The env override is raw base units and still wins; a bad value is still refused.
func TestSupplyEnvOverrideStillWins(t *testing.T) {
	clearStarterEnv(t)
	t.Setenv("ORACLE_INITIAL_SUPPLY", "777")
	t.Setenv("ORACLE_MAX_SUPPLY", "888")
	cfg, err := LoadConfigFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.InitialSupply.String() != "777" || cfg.MaxSupply.String() != "888" {
		t.Fatalf("override = %s / %s, want 777 / 888", cfg.InitialSupply, cfg.MaxSupply)
	}
	t.Setenv("ORACLE_INITIAL_SUPPLY", "not-a-number")
	if _, err := LoadConfigFromEnv(); err == nil {
		t.Fatal("a non-numeric ORACLE_INITIAL_SUPPLY must be refused")
	}
}
