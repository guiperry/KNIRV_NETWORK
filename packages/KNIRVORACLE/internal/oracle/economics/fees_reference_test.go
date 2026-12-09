package economics

import (
	"math/big"
	"strings"
	"testing"

	"github.com/knirvcorp/knirvoracle/internal/oracle/token"
	"github.com/knirvcorp/knirvoracle/internal/oracle/types"
	"go.uber.org/zap"
)

// A rental-hour charge settles as exactly one collector entry carrying the
// caller's reference; a debit that fails leaves no entry (pivot §11 M4).
func TestDVERentalHourFeeCarriesReferenceAndFailedChargeLeavesNoEntry(t *testing.T) {
	nrn, err := token.NewNRN("NRN", "NRN", big.NewInt(10_000_000_000), big.NewInt(20_000_000_000), strings.Repeat("03", 32))
	if err != nil {
		t.Fatal(err)
	}
	fc := NewEconomicsEngine(nrn, zap.NewNop()).GetFeeCollector()

	ref := "rental-1:start:1767225600"
	receipt, err := fc.CollectFeeWithReference(nrn.Owner(), FeeTypeDVERentalHour, big.NewInt(1_000_000), ref)
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	if receipt.Reference != ref || receipt.FeeType != FeeTypeDVERentalHour {
		t.Fatalf("receipt = %+v, want reference %q and fee type %q", receipt, ref, FeeTypeDVERentalHour)
	}
	if history := fc.GetFeeHistory(0); len(history) != 1 || history[0].Reference != ref {
		t.Fatalf("history after one charge = %+v, want one entry with reference %q", history, ref)
	}

	// Unfunded payer: the debit is rejected before any receipt is appended.
	if _, err := fc.CollectFeeWithReference(types.Address{0x01}, FeeTypeDVERentalHour, big.NewInt(1_000_000), "rental-2:start:1"); err == nil {
		t.Fatal("expected unfunded payer to be rejected")
	}
	if n := len(fc.GetFeeHistory(0)); n != 1 {
		t.Fatalf("history after failed charge has %d entries, want 1", n)
	}
}
