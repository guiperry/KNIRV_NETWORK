package token

// T-734 (OQ-1223 A): paid_skill is a real spend class. A dispute window can be
// set for it, and an unknown class still fails closed.

import (
	"errors"
	"testing"

	"github.com/knirvcorp/knirvoracle/internal/oracle/ledger"
)

func TestPaidSkillClassAcceptsDisputeWindow(t *testing.T) {
	env := newBondTestEnv(t)
	if err := env.nrn.SetDisputeWindowForClass(ledger.SpendClassPaidSkill, classWindowRental); err != nil {
		t.Fatalf("paid_skill window refused: %v", err)
	}
	if got := env.nrn.spendDisputeWindows[ledger.SpendClassPaidSkill]; got == 0 {
		t.Fatalf("paid_skill window not stored")
	}
}

func TestPaidSkillClassStillRejectsUnknown(t *testing.T) {
	env := newBondTestEnv(t)
	if err := env.nrn.SetDisputeWindowForClass("paid-skill", classWindowRental); !errors.Is(err, ErrSpendClassInvalid) {
		t.Fatalf("unknown class = %v, want ErrSpendClassInvalid", err)
	}
}
