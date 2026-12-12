package economics

import (
	"math/big"
	"strings"
	"testing"

	"github.com/knirvcorp/knirvoracle/internal/oracle/token"
	"go.uber.org/zap"
)

// Q506 F1: the default fee table keeps the whole-NRN values its comments state, at the
// token's own decimals (nrn.go: 18). Expected values are written here as whole-NRN
// decimal strings, independently of feeAmount, and scaled by 10^Decimals() with big.Rat.

func scaleFees(t *testing.T) (*FeeCollector, uint8) {
	t.Helper()
	nrn, err := token.NewNRN("NRN", "NRN", big.NewInt(1), big.NewInt(2), strings.Repeat("05", 32))
	if err != nil {
		t.Fatalf("NewNRN: %v", err)
	}
	return NewEconomicsEngine(nrn, zap.NewNop()).GetFeeCollector(), nrn.Decimals()
}

// wholeToUnits converts a whole-NRN decimal string ("0.0001") to base units; the
// result must be an integer at these decimals.
func wholeToUnits(t *testing.T, whole string, decimals uint8) *big.Int {
	t.Helper()
	r, ok := new(big.Rat).SetString(whole)
	if !ok {
		t.Fatalf("bad whole-NRN literal %q", whole)
	}
	scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(decimals)), nil)
	r.Mul(r, new(big.Rat).SetInt(scale))
	if !r.IsInt() {
		t.Fatalf("%s NRN is not a whole number of base units at %d decimals", whole, decimals)
	}
	return new(big.Int).Set(r.Num())
}

func TestFeeTableIsWholeNRNTimesTenToTheDecimals(t *testing.T) {
	fc, d := scaleFees(t)
	table := []struct {
		ft            FeeType
		base, min, mx string
	}{
		{FeeTypeTransfer, "0.0001", "0.00001", "1"},
		{FeeTypeCrossChain, "0.001", "0.0001", "10"},
		{FeeTypeProposal, "100", "100", "100"},
		{FeeTypeSkillInvoke, "1", "0.1", "10"},
		{FeeTypeModelTransition, "5", "1", "50"},
		{FeeTypeValidatorReward, "0", "0", "1000"},
	}
	if len(fc.feeConfigs) != len(table) {
		t.Fatalf("fee table has %d types, test pins %d: a new type needs a row here", len(fc.feeConfigs), len(table))
	}
	for _, row := range table {
		cfg, ok := fc.feeConfigs[row.ft]
		if !ok {
			t.Fatalf("%s: no fee config", row.ft)
		}
		for name, got := range map[string]*big.Int{"base": cfg.BaseFee, "min": cfg.MinFee, "max": cfg.MaxFee} {
			var whole string
			switch name {
			case "base":
				whole = row.base
			case "min":
				whole = row.min
			default:
				whole = row.mx
			}
			if want := wholeToUnits(t, whole, d); got.Cmp(want) != 0 {
				t.Errorf("%s %s = %s base units, want %s NRN = %s", row.ft, name, got, whole, want)
			}
		}
	}
}

// With an 18-decimal amount of 1 NRN, a percentage-bearing fee is its own value and is
// not cut down to MaxFee (the old 6-decimal literals made MaxFee 10^-12 NRN).
func TestNoMaxFeeClampCutsAnEighteenDecimalAmount(t *testing.T) {
	fc, d := scaleFees(t)
	oneNRN := wholeToUnits(t, "1", d)
	for _, ft := range []FeeType{FeeTypeTransfer, FeeTypeCrossChain, FeeTypeValidatorReward} {
		cfg := fc.feeConfigs[ft]
		fee := fc.CalculateFee(ft, oneNRN)
		if fee.Cmp(cfg.MaxFee) >= 0 {
			t.Errorf("%s: fee on 1 NRN = %s is cut to MaxFee %s", ft, fee, cfg.MaxFee)
		}
		if fee.Cmp(cfg.BaseFee) <= 0 {
			t.Errorf("%s: fee on 1 NRN = %s does not exceed the base fee %s (percentage part lost)", ft, fee, cfg.BaseFee)
		}
	}
	// Flat-fee types return exactly their base fee.
	for _, ft := range []FeeType{FeeTypeProposal, FeeTypeSkillInvoke, FeeTypeModelTransition} {
		if fee, base := fc.CalculateFee(ft, oneNRN), fc.feeConfigs[ft].BaseFee; fee.Cmp(base) != 0 {
			t.Errorf("%s: flat fee = %s, want base %s", ft, fee, base)
		}
	}
}

// feeAmount scales by the decimals it is given: the same table row at 6 decimals is the
// old literal, at 18 it is 10^12 times larger.
func TestFeeAmountScalesByTheDecimalsItIsGiven(t *testing.T) {
	if got := feeAmount(6, 100); got.Cmp(big.NewInt(100)) != 0 {
		t.Fatalf("feeAmount(6,100) = %s, want 100", got)
	}
	want, _ := new(big.Int).SetString("100000000000000", 10) // 0.0001 NRN at 18 decimals
	if got := feeAmount(18, 100); got.Cmp(want) != 0 {
		t.Fatalf("feeAmount(18,100) = %s, want %s", got, want)
	}
	if feeAmount(18, 0).Sign() != 0 {
		t.Fatal("feeAmount(18,0) must be zero")
	}
}
