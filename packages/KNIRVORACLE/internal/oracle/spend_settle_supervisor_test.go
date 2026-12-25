package oracle

import (
	"context"
	"math/big"
	"testing"
	"time"

	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
	"github.com/knirvcorp/knirvoracle/internal/oracle/token"
)

// T-235 K3: the bond-supervisor pass pays matured two-phase spend reservations
// through the real Oracle (ledger-backed token). Keys are synthetic.
func TestBondSupervisorPassSettlesMatured(t *testing.T) {
	o, opKey := newBondOracle(t)
	tok := o.GetNRNToken()
	operator := opKey.Address
	if _, err := tok.Mint(operator, big.NewInt(1_000_000)); err != nil {
		t.Fatalf("mint: %v", err)
	}
	if err := tok.SetDisputeWindow(time.Second); err != nil {
		t.Fatalf("set dispute window: %v", err)
	}
	conn := "k3-supervisor"
	holdID := token.SpendHoldIDForConnection(conn)
	hold := knirvsigning.BondHold{
		HoldID:         holdID,
		Operator:       operator.String(),
		Amount:         "100",
		RootRegistryID: tok.RootRegistryID(),
		ExpiresAtUnix:  uint64(time.Now().Add(time.Hour).Unix()),
	}
	if err := tok.SpendHold(conn, holdID, hold, signBondHoldForTest(t, opKey, tok.ChainID(), hold), time.Now()); err != nil {
		t.Fatalf("spend hold: %v", err)
	}
	if err := tok.CaptureWithReceipt(holdID, "c1", "r1", big.NewInt(40), time.Now()); err != nil {
		t.Fatalf("capture: %v", err)
	}
	// The window is 1 s and settle needs now > matures_at (whole seconds).
	time.Sleep(2100 * time.Millisecond)
	o.runBondSupervisorPass(context.Background())

	sh, err := tok.GetSpendHold(holdID)
	if err != nil {
		t.Fatal(err)
	}
	if r := sh.Reserved["c1"]; !r.Paid {
		t.Fatalf("supervisor pass did not settle the matured reservation: %+v", r)
	}
	if got := tok.GetBalance(bondEscrowAddr(holdID)).Int64(); got != 60 {
		t.Fatalf("escrow after settle = %d, want 60", got)
	}
}
