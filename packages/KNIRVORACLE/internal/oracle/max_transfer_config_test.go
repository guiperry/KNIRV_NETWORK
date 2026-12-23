package oracle

import (
	"math/big"
	"testing"

	"go.uber.org/zap"
)

// Q506 diff 3: the maximum transfer amount is a config value in WHOLE NRN:
// built-in default 1,000,000 (unset), env ORACLE_MAX_TRANSFER_NRN overrides, an
// explicit 0, negative, fractional or junk value is REFUSED at load exactly like
// ORACLE_MIN_STAKE_NRN, and the value reaches governance as whole x 10^Decimals().

func clearMaxTransferEnv(t *testing.T) {
	t.Helper()
	clearBlockTimeEnv(t)
	t.Setenv("ORACLE_MIN_STAKE_NRN", "")
	t.Setenv("ORACLE_MIN_VALIDATOR_STAKE_NRN", "")
	t.Setenv("ORACLE_PROPOSAL_DEPOSIT_NRN", "")
	t.Setenv("ORACLE_MAX_TRANSFER_NRN", "")
}

func TestMaxTransferConfigUnsetIs1MWholeNRN(t *testing.T) {
	clearMaxTransferEnv(t)
	cfg, err := LoadConfigFromEnv()
	if err != nil {
		t.Fatalf("LoadConfigFromEnv: %v", err)
	}
	if cfg.MaxTransferNRN != 1000000 {
		t.Fatalf("unset MaxTransferNRN = %d, want 1000000", cfg.MaxTransferNRN)
	}
	if got := DefaultOracleConfig().MaxTransferNRN; got != 1000000 {
		t.Fatalf("DefaultOracleConfig MaxTransferNRN = %d, want 1000000", got)
	}
}

func TestMaxTransferConfigOverrideWinsAndBadValuesAreRefused(t *testing.T) {
	clearMaxTransferEnv(t)
	t.Setenv("ORACLE_MAX_TRANSFER_NRN", "250")
	cfg, err := LoadConfigFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MaxTransferNRN != 250 {
		t.Fatalf("override MaxTransferNRN = %d, want 250", cfg.MaxTransferNRN)
	}
	for _, bad := range []string{"0", "-5", "abc", "1.5", "99999999999999999999999", " 7"} {
		t.Setenv("ORACLE_MAX_TRANSFER_NRN", bad)
		if _, err := LoadConfigFromEnv(); err == nil {
			t.Fatalf("ORACLE_MAX_TRANSFER_NRN=%q was accepted", bad)
		}
	}
}

// The config value reaches the real governance system through NewOracle.
func TestMaxTransferConfigReachesGovernance(t *testing.T) {
	t.Setenv("KNIRV_SDK_DATA_DIR", "/tmp/knirvseed")
	for _, tc := range []struct {
		name  string
		set   func(*OracleConfig)
		whole int64
	}{
		{"default", func(*OracleConfig) {}, 1000000},
		{"override 7", func(c *OracleConfig) { c.MaxTransferNRN = 7 }, 7},
		{"unset (hand-built config) keeps the built-in default", func(c *OracleConfig) { c.MaxTransferNRN = 0 }, 1000000},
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
			if got := o.GetGovernanceSystem().GetNetworkParameters().MaxTransferAmount; got.Cmp(want) != 0 {
				t.Fatalf("max transfer = %s, want %s (%d NRN)", got, want, tc.whole)
			}
		})
	}
}
