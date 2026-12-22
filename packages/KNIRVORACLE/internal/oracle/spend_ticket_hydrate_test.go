package oracle

// T-235 K1a: the Oracle restores the issued spend-ticket index from its ledger
// state, so a restarted or promoted root refuses a reused id and knows which
// tickets it signed.

import (
	"errors"
	"testing"
	"time"

	"github.com/knirvcorp/knirvoracle/internal/oracle/crypto"
	"github.com/knirvcorp/knirvoracle/internal/oracle/ledger"
	"github.com/knirvcorp/knirvoracle/internal/oracle/token"
)

func TestHydrateLedgerStateRestoresSpendTickets(t *testing.T) {
	cfg, _ := testOracleConfig(t)
	o := startOracle(t, cfg)

	operator, err := crypto.GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	escrow, err := crypto.GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	o.ledgerMu.Lock()
	if o.state == nil {
		o.ledgerMu.Unlock()
		t.Fatal("oracle has no ledger state")
	}
	state := o.state.Clone()
	o.ledgerMu.Unlock()
	expiry := uint64(time.Now().Add(time.Hour).Unix())
	state.SpendHolds["spend:conn-h"] = ledger.SpendState{
		HoldID: "spend:conn-h", ConnectionID: "conn-h", Operator: operator.Address.String(),
		Cap: "100", Spent: "0", ExpiresAtUnix: expiry, EscrowAddr: escrow.Address.String(),
		Status: ledger.SpendStatusPending, Captures: map[string]string{},
	}
	state.SpendTickets = map[string]ledger.SpendTicketState{
		"tkt-h-issued":  {TicketID: "tkt-h-issued", HoldID: "spend:conn-h", ConnectionID: "conn-h", MaxSpendBaseUnits: "10", ExpiresAtUnix: expiry, State: ledger.SpendTicketStateIssued, SignatureSHA256: "ab"},
		"tkt-h-issuing": {TicketID: "tkt-h-issuing", HoldID: "spend:conn-h", ConnectionID: "conn-h", MaxSpendBaseUnits: "10", ExpiresAtUnix: expiry, State: ledger.SpendTicketStateIssuing},
	}
	if err := o.hydrateLedgerState(state); err != nil {
		t.Fatalf("hydrate: %v", err)
	}
	nrn := o.GetNRNToken()
	if _, err := nrn.SpendTicketForCapture("tkt-h-issued"); err != nil {
		t.Fatalf("restarted root lost the issued ticket: %v", err)
	}
	if _, err := nrn.SpendTicketForCapture("tkt-h-issuing"); !errors.Is(err, token.ErrSpendTicketNotIssued) {
		t.Fatalf("restarted root: issuing row %v, want ErrSpendTicketNotIssued", err)
	}
}
