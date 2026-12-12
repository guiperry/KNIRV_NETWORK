package oracle

import (
	"math/big"
	"testing"

	"go.uber.org/zap"
)

// Q506 follow-up: the minimum VALIDATOR stake is a config value in WHOLE NRN:
// built-in default 1000 (unset), env ORACLE_MIN_VALIDATOR_STAKE_NRN overrides, an
// explicit 0, negative, fractional or junk value is REFUSED at load exactly like
// ORACLE_MIN_STAKE_NRN, and the value reaches governance as whole x 10^Decimals().

func clearMinValidatorStakeEnv(t *testing.T) {
	t.Helper()
	clearBlockTimeEnv(t)
	t.Setenv("ORACLE_MIN_STAKE_NRN", "")
	t.Setenv("ORACLE_MIN_VALIDATOR_STAKE_NRN", "")
}

func TestMinValidatorStakeConfigUnsetIs1000WholeNRN(t *testing.T) {
	clearMinValidatorStakeEnv(t)
	cfg, err := LoadConfigFromEnv()
	if err != nil {
		t.Fatalf("LoadConfigFromEnv: %v", err)
	}
	if cfg.MinValidatorStakeNRN != 1000 {
		t.Fatalf("unset MinValidatorStakeNRN = %d, want 1000", cfg.MinValidatorStakeNRN)
	}
	if got := DefaultOracleConfig().MinValidatorStakeNRN; got != 1000 {
		t.Fatalf("DefaultOracleConfig MinValidatorStakeNRN = %d, want 1000", got)
	}
}

func TestMinValidatorStakeConfigOverrideWinsAndBadValuesAreRefused(t *testing.T) {
	clearMinValidatorStakeEnv(t)
	t.Setenv("ORACLE_MIN_VALIDATOR_STAKE_NRN", "25")
	cfg, err := LoadConfigFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MinValidatorStakeNRN != 25 {
		t.Fatalf("override MinValidatorStakeNRN = %d, want 25", cfg.MinValidatorStakeNRN)
	}
	// An explicit 0 is refused (it would remove the floor; "0 = default" is NOT
	// allowed), as are negatives, junk, fractions and an overflowing value.
	for _, bad := range []string{"0", "-5", "abc", "1.5", "99999999999999999999999", " 7"} {
		t.Setenv("ORACLE_MIN_VALIDATOR_STAKE_NRN", bad)
		if _, err := LoadConfigFromEnv(); err == nil {
			t.Fatalf("ORACLE_MIN_VALIDATOR_STAKE_NRN=%q was accepted", bad)
		}
	}
}

// The config value reaches the real governance system through NewOracle.
func TestMinValidatorStakeConfigReachesGovernance(t *testing.T) {
	seedSDKCore(t)
	for _, tc := range []struct {
		name  string
		set   func(*OracleConfig)
		whole int64
	}{
		{"default", func(*OracleConfig) {}, 1000},
		{"override 7", func(c *OracleConfig) { c.MinValidatorStakeNRN = 7 }, 7},
		{"unset (hand-built config) keeps the built-in default", func(c *OracleConfig) { c.MinValidatorStakeNRN = 0 }, 1000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := newStartupTestConfig(t, t.TempDir())
			tc.set(cfg)
			o, err := NewOracle(cfg, zap.NewNop())
			if err != nil {
				t.Fatalf("new oracle: %v", err)
			}
			t.Cleanup(func() { _ = o.Stop() })
			want := new(big.Int).Mul(big.NewInt(tc.whole), new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(o.GetNRNToken().Decimals())), nil))
			if got := o.GetGovernanceSystem().GetNetworkParameters().MinValidatorStake; got.Cmp(want) != 0 {
				t.Fatalf("minimum validator stake = %s, want %s (%d NRN)", got, want, tc.whole)
			}
		})
	}
}
