package oracle

import (
	"math/big"
	"strings"
	"testing"

	"github.com/knirvcorp/knirvoracle/internal/oracle/token"
)

// Q505: the developer starter allowance (P-14: 5 NRN) is 5 x 10^decimals base units,
// where the decimals are the token's (nrn.go sets 18). The old default 5000000 was
// 5 x 10^-12 NRN.

// scaleTestToken builds a real NRN token with a synthetic, throwaway owner key.
func scaleTestToken(t *testing.T) *token.NRN {
	t.Helper()
	n, err := token.NewNRN("NRN", "NRN", big.NewInt(1), big.NewInt(2), strings.Repeat("11", 32))
	if err != nil {
		t.Fatalf("NewNRN: %v", err)
	}
	return n
}

func clearStarterEnv(t *testing.T) {
	t.Helper()
	clearBlockTimeEnv(t)
	t.Setenv("ORACLE_STARTER_ALLOWANCE_BASE_UNITS", "")
}

// The constant used by the default is the token's own decimals.
func TestStarterScaleDecimalsMatchTheToken(t *testing.T) {
	if got := scaleTestToken(t).Decimals(); int(got) != nrnDecimals {
		t.Fatalf("token decimals = %d, config nrnDecimals = %d: the starter allowance default would be off by 10^%d", got, nrnDecimals, int(got)-nrnDecimals)
	}
}

func TestStarterAllowanceDefaultIsFiveNRNAtTheTokensDecimals(t *testing.T) {
	clearStarterEnv(t)
	cfg, err := LoadConfigFromEnv()
	if err != nil {
		t.Fatalf("LoadConfigFromEnv: %v", err)
	}
	decimals := scaleTestToken(t).Decimals()
	want := new(big.Int).Mul(big.NewInt(5), new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(decimals)), nil))
	if cfg.StarterAllowanceBaseUnits == nil || cfg.StarterAllowanceBaseUnits.Cmp(want) != 0 {
		t.Fatalf("default starter allowance = %v, want %s (5 NRN at %d decimals)", cfg.StarterAllowanceBaseUnits, want, decimals)
	}
	if want.String() != "5000000000000000000" {
		t.Fatalf("5 NRN = %s base units, want 5000000000000000000", want)
	}
	if cfg.StarterAllowanceBaseUnits.Cmp(big.NewInt(5000000)) == 0 {
		t.Fatal("the default is still the old 6-decimal value 5000000")
	}
}

func TestNRNBaseUnitsScalesByTheDecimals(t *testing.T) {
	for whole, want := range map[int64]string{0: "0", 1: "1000000000000000000", 5: "5000000000000000000", 100: "100000000000000000000"} {
		if got := nrnBaseUnits(whole).String(); got != want {
			t.Fatalf("nrnBaseUnits(%d) = %s, want %s", whole, got, want)
		}
	}
}

// The env override is raw base units and still wins; a bad value is still refused.
func TestStarterAllowanceEnvOverrideStillWins(t *testing.T) {
	clearStarterEnv(t)
	t.Setenv("ORACLE_STARTER_ALLOWANCE_BASE_UNITS", "123456789")
	cfg, err := LoadConfigFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.StarterAllowanceBaseUnits.String() != "123456789" {
		t.Fatalf("override = %v, want 123456789", cfg.StarterAllowanceBaseUnits)
	}
	for _, bad := range []string{"0", "-5", "abc", "1.5"} {
		t.Setenv("ORACLE_STARTER_ALLOWANCE_BASE_UNITS", bad)
		if _, err := LoadConfigFromEnv(); err == nil {
			t.Fatalf("override %q was accepted", bad)
		}
	}
}
