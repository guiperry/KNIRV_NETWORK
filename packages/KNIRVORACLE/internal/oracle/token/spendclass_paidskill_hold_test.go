package token

// T-734 test gap fill (t35, scratch): paid_skill hold path, re-open mismatch,
// window coverage via SetDisputeWindow, and the constant's wire value.

import (
	"errors"
	"math/big"
	"testing"
	"time"

	"github.com/knirvcorp/knirvoracle/internal/oracle/ledger"
)

// paid_skill holds mature at the configured paid_skill window.
func TestPaidSkillHoldMaturesAtClassWindow(t *testing.T) {
	env := newBondTestEnv(t)
	if err := env.nrn.SetDisputeWindowForClass(ledger.SpendClassPaidSkill, classWindowRental); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	holdID := spendHoldID("ps-mature")
	hold, signed := env.signBondHold(t, holdID, 100, now.Add(48*time.Hour))
	if err := env.nrn.SpendHoldForClass("ps-mature", holdID, ledger.SpendClassPaidSkill, hold, signed, now); err != nil {
		t.Fatalf("paid_skill hold: %v", err)
	}
	if err := env.nrn.CaptureWithReceipt(holdID, "ps1", "pr1", big.NewInt(40), now); err != nil {
		t.Fatalf("paid_skill capture: %v", err)
	}
	sh := mustSpent(t, env.nrn, holdID, 40)
	if want := uint64(now.Unix()) + uint64(classWindowRental/time.Second); sh.Reserved["ps1"].MaturesAtUnix != want {
		t.Fatalf("paid_skill matures_at = %d, want %d (24 h)", sh.Reserved["ps1"].MaturesAtUnix, want)
	}
}

// No paid_skill window: capture refused, nothing reserved (fail closed).
func TestPaidSkillHoldMissingWindowRefused(t *testing.T) {
	env := newBondTestEnv(t)
	// Two-phase capture is only active once some class has a window (spendhold.go:339),
	// so configure connection only; paid_skill stays unconfigured.
	if err := env.nrn.SetDisputeWindowForClass(ledger.SpendClassConnection, classWindowRouting); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	holdID := spendHoldID("ps-nowin")
	hold, signed := env.signBondHold(t, holdID, 100, now.Add(48*time.Hour))
	if err := env.nrn.SpendHoldForClass("ps-nowin", holdID, ledger.SpendClassPaidSkill, hold, signed, now); err != nil {
		t.Fatalf("paid_skill hold: %v", err)
	}
	err := env.nrn.CaptureWithReceipt(holdID, "ps1", "pr1", big.NewInt(40), now)
	if !errors.Is(err, ErrDisputeWindowInvalid) {
		t.Fatalf("capture without paid_skill window = %v, want ErrDisputeWindowInvalid", err)
	}
	if sh := mustSpent(t, env.nrn, holdID, 0); len(sh.Reserved) != 0 {
		t.Fatalf("refused capture reserved: %+v", sh.Reserved)
	}
}

// The unknown-class spelling used in the card's failure path is refused.
func TestPaidSkillHoldUnknownSpellingRefused(t *testing.T) {
	env := newBondTestEnv(t)
	now := time.Now()
	holdID := spendHoldID("ps-bad")
	hold, signed := env.signBondHold(t, holdID, 100, now.Add(time.Hour))
	if err := env.nrn.SpendHoldForClass("ps-bad", holdID, "paid-skill", hold, signed, now); !errors.Is(err, ErrSpendClassInvalid) {
		t.Fatalf("hyphen spelling = %v, want ErrSpendClassInvalid", err)
	}
}

// A hold opened as paid_skill cannot be re-opened as connection (or back);
// refused, and no money moves.
func TestPaidSkillReopenWithOtherClassRefused(t *testing.T) {
	env := newBondTestEnv(t)
	expiry := time.Now().Add(time.Hour)
	holdID := spendHoldID("ps-reopen")
	hold, signed := env.signBondHold(t, holdID, 100, expiry)
	if err := env.nrn.SpendHoldForClass("ps-reopen", holdID, ledger.SpendClassPaidSkill, hold, signed, time.Now()); err != nil {
		t.Fatalf("open paid_skill: %v", err)
	}
	bal := env.nrn.GetBalance(env.operatorKP.Address).Int64()
	if err := env.nrn.SpendHoldForClass("ps-reopen", holdID, ledger.SpendClassConnection, hold, signed, time.Now()); !errors.Is(err, ErrSpendHoldMismatch) {
		t.Fatalf("re-open as connection = %v, want ErrSpendHoldMismatch", err)
	}
	if got := env.nrn.GetBalance(env.operatorKP.Address).Int64(); got != bal {
		t.Fatalf("refused re-open moved money: %d, was %d", got, bal)
	}
}

// SetDisputeWindow (the startup path) must now also configure paid_skill.
func TestSetDisputeWindowCoversPaidSkill(t *testing.T) {
	env := newBondTestEnv(t)
	if err := env.nrn.SetDisputeWindow(classWindowRental); err != nil {
		t.Fatalf("SetDisputeWindow: %v", err)
	}
	if env.nrn.spendDisputeWindows[ledger.SpendClassPaidSkill] == 0 {
		t.Fatalf("SetDisputeWindow did not set paid_skill")
	}
	if env.nrn.spendDisputeWindows[ledger.SpendClassStemRental] == 0 || env.nrn.spendDisputeWindows[ledger.SpendClassConnection] == 0 {
		t.Fatalf("SetDisputeWindow dropped an existing class: %v", env.nrn.spendDisputeWindows)
	}
}

// Wire value is frozen: stored records and API payloads use these strings.
func TestSpendClassWireValues(t *testing.T) {
	if ledger.SpendClassPaidSkill != "paid_skill" {
		t.Fatalf("SpendClassPaidSkill = %q, want paid_skill", ledger.SpendClassPaidSkill)
	}
	if ledger.SpendClassStemRental != "stem_rental" || ledger.SpendClassConnection != "connection" {
		t.Fatalf("existing class values changed")
	}
}
