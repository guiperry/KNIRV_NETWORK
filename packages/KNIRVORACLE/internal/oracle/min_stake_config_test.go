package oracle

import (
	"math/big"
	"testing"

	"go.uber.org/zap"
)

// Q506 F2: the minimum stake is a config value in WHOLE NRN: built-in default 1000,
// env ORACLE_MIN_STAKE_NRN overrides, a bad value is refused at load, and the value
// reaches the real staking manager as whole x 10^Decimals().

func clearMinStakeEnv(t *testing.T) {
	t.Helper()
	clearBlockTimeEnv(t)
	t.Setenv("ORACLE_MIN_STAKE_NRN", "")
}

func TestMinStakeConfigDefaultIs1000WholeNRN(t *testing.T) {
	clearMinStakeEnv(t)
	cfg, err := LoadConfigFromEnv()
	if err != nil {
		t.Fatalf("LoadConfigFromEnv: %v", err)
	}
	if cfg.MinStakeNRN != 1000 {
		t.Fatalf("default MinStakeNRN = %d, want 1000", cfg.MinStakeNRN)
	}
	if got := DefaultOracleConfig().MinStakeNRN; got != 1000 {
		t.Fatalf("DefaultOracleConfig MinStakeNRN = %d, want 1000", got)
	}
}

func TestMinStakeConfigEnvOverrideWinsAndBadValuesAreRefused(t *testing.T) {
	clearMinStakeEnv(t)
	t.Setenv("ORACLE_MIN_STAKE_NRN", "25")
	cfg, err := LoadConfigFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MinStakeNRN != 25 {
		t.Fatalf("override MinStakeNRN = %d, want 25", cfg.MinStakeNRN)
	}
	// An explicit 0 is refused (it would remove the floor), as are negatives, junk and fractions.
	for _, bad := range []string{"0", "-5", "abc", "1.5", "99999999999999999999999"} {
		t.Setenv("ORACLE_MIN_STAKE_NRN", bad)
		if _, err := LoadConfigFromEnv(); err == nil {
			t.Fatalf("ORACLE_MIN_STAKE_NRN=%q was accepted", bad)
		}
	}
}

// The config value reaches the real staking manager through NewOracle (the same
// production init path newBondOracle uses): default 1000 NRN, and an override.
func TestMinStakeConfigReachesTheStakingManager(t *testing.T) {
	seedSDKCore(t)
	scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(18), nil)
	for _, tc := range []struct {
		name  string
		set   func(*OracleConfig)
		whole int64
	}{
		{"default", func(*OracleConfig) {}, 1000},
		{"override 7", func(c *OracleConfig) { c.MinStakeNRN = 7 }, 7},
		{"unset (hand-built config) keeps the built-in default", func(c *OracleConfig) { c.MinStakeNRN = 0 }, 1000},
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
			if got := o.GetEconomicsEngine().GetStakingManager().MinStake(); got.Cmp(want) != 0 {
				t.Fatalf("minimum stake = %s, want %s (%d NRN)", got, want, tc.whole)
			}
			if want.Cmp(new(big.Int).Mul(big.NewInt(tc.whole), scale)) != 0 {
				t.Fatalf("token decimals are not 18: the test's scale assumption broke")
			}
		})
	}
}
