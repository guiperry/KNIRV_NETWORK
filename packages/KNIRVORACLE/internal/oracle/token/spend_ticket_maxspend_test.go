package token

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
)

// countingSigner counts every signing call so a test can prove that a refused
// ticket request never reached the root signer.
type countingSigner struct {
	knirvsigning.RemoteSigner
	signs int
}

func (c *countingSigner) SignDirect(ctx context.Context, req knirvsigning.SignRequest) (knirvsigning.SignedTransaction, error) {
	c.signs++
	return c.RemoteSigner.SignDirect(ctx, req)
}

func (c *countingSigner) SignMessage(ctx context.Context, env knirvsigning.MessageEnvelope) (knirvsigning.SignedMessage, error) {
	c.signs++
	return c.RemoteSigner.SignMessage(ctx, env)
}

func newCountingSigner(t *testing.T) *countingSigner {
	t.Helper()
	return &countingSigner{RemoteSigner: spendTicketSigner(t)}
}

// M3-3 (b): once the gateway refuses a ticket whose MaxSpendNRN is 0, an Oracle
// that signed one would hand out a ticket that every Admit rejects. The issuer
// must therefore refuse a zero max spend itself, before the hold is read and
// before anything is signed.
func TestIssueSpendTicketRefusesZeroMaxSpend(t *testing.T) {
	env := newBondTestEnv(t)
	holdID := env.openSpendHold(t, "conn-zero-spend", 1_000, time.Now().Add(time.Hour))
	signer := newCountingSigner(t)
	ctx := context.Background()

	req := spendTicketRequest(0)
	if _, err := env.nrn.IssueSpendTicket(ctx, signer, ritChain, spendTicketEpoch, holdID, req, time.Now(), time.Minute); !errors.Is(err, ErrSpendTicketShape) {
		t.Fatalf("zero max spend on an open hold: %v, want ErrSpendTicketShape", err)
	}
	// Validation comes before the hold lookup: an unknown hold with a zero max
	// spend is a shape error, not "hold unknown".
	if _, err := env.nrn.IssueSpendTicket(ctx, signer, ritChain, spendTicketEpoch, spendHoldID("conn-none"), req, time.Now(), time.Minute); !errors.Is(err, ErrSpendTicketShape) {
		t.Fatalf("zero max spend on an unknown hold: %v, want ErrSpendTicketShape", err)
	}
	if signer.signs != 0 {
		t.Fatalf("root signer was called %d times for a refused zero-max-spend request", signer.signs)
	}
}

// A ticket with zero max uses is unusable; the issuer refuses it the same way.
func TestIssueSpendTicketRefusesZeroMaxUses(t *testing.T) {
	env := newBondTestEnv(t)
	holdID := env.openSpendHold(t, "conn-zero-uses", 1_000, time.Now().Add(time.Hour))
	signer := newCountingSigner(t)
	ctx := context.Background()

	req := spendTicketRequest(10)
	req.MaxUses = 0
	if _, err := env.nrn.IssueSpendTicket(ctx, signer, ritChain, spendTicketEpoch, holdID, req, time.Now(), time.Minute); !errors.Is(err, ErrSpendTicketShape) {
		t.Fatalf("zero max uses on an open hold: %v, want ErrSpendTicketShape", err)
	}
	if _, err := env.nrn.IssueSpendTicket(ctx, signer, ritChain, spendTicketEpoch, spendHoldID("conn-none"), req, time.Now(), time.Minute); !errors.Is(err, ErrSpendTicketShape) {
		t.Fatalf("zero max uses on an unknown hold: %v, want ErrSpendTicketShape", err)
	}
	if signer.signs != 0 {
		t.Fatalf("root signer was called %d times for a refused zero-max-uses request", signer.signs)
	}
}

// Every ticket the issuer signs carries MaxSpendNRN > 0, MaxUses > 0 and a max
// spend within the hold's remainder. The issuer refuses (it never silently caps)
// a request above the remainder, and the signer is not called for it.
func TestIssueSpendTicketAlwaysSignsPositiveMaxSpendWithinRemainder(t *testing.T) {
	env := newBondTestEnv(t)
	holdID := env.openSpendHold(t, "conn-positive", 1_000, time.Now().Add(time.Hour))
	signer := newCountingSigner(t)
	ctx := context.Background()
	now := time.Now()
	roots := [][]byte{signer.PublicKey()}

	for i, maxSpend := range []uint64{1, 500, 1_000} {
		// T-235 K1a: ticket ids are single use, so each ticket gets its own id.
		req := spendTicketRequest(maxSpend)
		req.TicketID = fmt.Sprintf("tkt-positive-%d", i)
		rec, err := env.nrn.IssueSpendTicket(ctx, signer, ritChain, spendTicketEpoch, holdID, req, now, time.Minute)
		if err != nil {
			t.Fatalf("max spend %d: %v", maxSpend, err)
		}
		if rec.Ticket.MaxSpendNRN == 0 || rec.Ticket.MaxSpendNRN != maxSpend || rec.Ticket.MaxSpendNRN > 1_000 {
			t.Fatalf("issued ticket max spend = %d, want %d (> 0 and <= the 1000 remainder)", rec.Ticket.MaxSpendNRN, maxSpend)
		}
		if rec.Ticket.MaxUses == 0 {
			t.Fatal("issued ticket has zero max uses")
		}
		if err := knirvsigning.VerifyResourceTicket(rec, roots, ritChain, spendTicketEpoch, now); err != nil {
			t.Fatalf("issued ticket does not verify: %v", err)
		}
		if signer.signs != i+1 {
			t.Fatalf("signer calls = %d after %d tickets, want one signature per ticket", signer.signs, i+1)
		}
	}

	before := signer.signs
	if _, err := env.nrn.IssueSpendTicket(ctx, signer, ritChain, spendTicketEpoch, holdID, spendTicketRequest(1_001), now, time.Minute); !errors.Is(err, ErrSpendTicketOverHold) {
		t.Fatalf("max spend above the remainder: %v, want ErrSpendTicketOverHold (refused, not capped)", err)
	}
	if signer.signs != before {
		t.Fatal("root signer was called for a request above the hold remainder")
	}
}
