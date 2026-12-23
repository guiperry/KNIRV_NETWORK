package token

// T-494 (K1+K2, SUP 09:00): per-class dispute windows. Routing (connection holds)
// is configured at 1 h and skills and rentals (stem_rental holds) at 24 h. The
// values are configuration; a class with no window refuses the capture.

import (
	"errors"
	"math/big"
	"testing"
	"time"

	"github.com/knirvcorp/knirvoracle/internal/oracle/ledger"
)

const (
	classWindowRouting = time.Hour
	classWindowRental  = 24 * time.Hour
)

// TestDisputeWindowPerClassMatures: each class's reservation matures at its own
// window (routing 1 h, rental 24 h).
func TestDisputeWindowPerClassMatures(t *testing.T) {
	env := newBondTestEnv(t)
	if err := env.nrn.SetDisputeWindowForClass(ledger.SpendClassConnection, classWindowRouting); err != nil {
		t.Fatal(err)
	}
	if err := env.nrn.SetDisputeWindowForClass(ledger.SpendClassStemRental, classWindowRental); err != nil {
		t.Fatal(err)
	}
	now := time.Now()

	connHold := env.openSpendHold(t, "cw-conn", 100, now.Add(2*time.Hour))
	if err := env.nrn.CaptureWithReceipt(connHold, "c1", "r1", big.NewInt(40), now); err != nil {
		t.Fatalf("routing capture: %v", err)
	}
	sh := mustSpent(t, env.nrn, connHold, 40)
	if want := uint64(now.Unix()) + uint64(classWindowRouting/time.Second); sh.Reserved["c1"].MaturesAtUnix != want {
		t.Fatalf("routing matures_at = %d, want %d (1 h)", sh.Reserved["c1"].MaturesAtUnix, want)
	}

	rentHold := spendHoldID("cw-rent")
	hold, signed := env.signBondHold(t, rentHold, 100, now.Add(48*time.Hour))
	if err := env.nrn.SpendHoldForClass("cw-rent", rentHold, ledger.SpendClassStemRental, hold, signed, now); err != nil {
		t.Fatalf("rental hold: %v", err)
	}
	if err := env.nrn.CaptureWithReceipt(rentHold, "c2", "r2", big.NewInt(40), now); err != nil {
		t.Fatalf("rental capture: %v", err)
	}
	rs := mustSpent(t, env.nrn, rentHold, 40)
	if want := uint64(now.Unix()) + uint64(classWindowRental/time.Second); rs.Reserved["c2"].MaturesAtUnix != want {
		t.Fatalf("rental matures_at = %d, want %d (24 h)", rs.Reserved["c2"].MaturesAtUnix, want)
	}
}

// TestDisputeWindowMissingClassRefused: a class with no window refuses the
// two-phase capture (fail closed, no default window).
func TestDisputeWindowMissingClassRefused(t *testing.T) {
	env := newBondTestEnv(t)
	if err := env.nrn.SetDisputeWindowForClass(ledger.SpendClassConnection, classWindowRouting); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	rentHold := spendHoldID("cw-rent-missing")
	hold, signed := env.signBondHold(t, rentHold, 100, now.Add(48*time.Hour))
	if err := env.nrn.SpendHoldForClass("cw-rent-missing", rentHold, ledger.SpendClassStemRental, hold, signed, now); err != nil {
		t.Fatalf("rental hold: %v", err)
	}
	err := env.nrn.CaptureWithReceipt(rentHold, "c1", "r1", big.NewInt(40), now)
	if !errors.Is(err, ErrDisputeWindowInvalid) {
		t.Fatalf("capture without a rental window = %v, want ErrDisputeWindowInvalid", err)
	}
	if sh := mustSpent(t, env.nrn, rentHold, 0); len(sh.Reserved) != 0 {
		t.Fatalf("a refused capture reserved: %+v", sh.Reserved)
	}
}

// TestDisputeWindowUnknownClassRefused: only the two hold classes take a window.
func TestDisputeWindowUnknownClassRefused(t *testing.T) {
	env := newBondTestEnv(t)
	if err := env.nrn.SetDisputeWindowForClass("skills", classWindowRental); !errors.Is(err, ErrSpendClassInvalid) {
		t.Fatalf("unknown class = %v, want ErrSpendClassInvalid", err)
	}
	if len(env.nrn.spendDisputeWindows) != 0 {
		t.Fatalf("a refused class window was stored: %v", env.nrn.spendDisputeWindows)
	}
}
