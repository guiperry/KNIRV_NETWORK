package token

import (
	"context"
	"errors"
	"math/big"
	"testing"
	"time"

	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
)

const spendTicketEpoch = 4

func spendTicketSigner(t *testing.T) knirvsigning.RemoteSigner {
	t.Helper()
	signer, err := knirvsigning.NewLocalSigner(ritKey(9))
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

func spendTicketRequest(maxSpend uint64) knirvsigning.ResourceTicket {
	return knirvsigning.ResourceTicket{
		TicketID:     "tkt-spend-1",
		Resource:     "knirv://cortex/c1/stem/s1",
		Action:       "invoke",
		HolderPubKey: "02aa",
		Audience:     "gateway",
		MaxSpendNRN:  maxSpend,
		MaxUses:      1,
		RootEpoch:    99, // ignored: the root epoch argument wins
	}
}

// A ticket against an open hold verifies at the gateway, carries the root epoch
// and the hold's Connection, and is refused by a gateway whose floor is above it.
func TestIssueSpendTicketVerifiesWithRootEpoch(t *testing.T) {
	env := newBondTestEnv(t)
	holdID := env.openSpendHold(t, "conn-tkt", 1_000, time.Now().Add(time.Hour))
	signer := spendTicketSigner(t)
	now := time.Now()
	rec, err := env.nrn.IssueSpendTicket(context.Background(), signer, ritChain, spendTicketEpoch, holdID, spendTicketRequest(600), now, time.Minute)
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	if rec.Ticket.RootEpoch != spendTicketEpoch {
		t.Fatalf("root epoch = %d, want %d", rec.Ticket.RootEpoch, spendTicketEpoch)
	}
	if rec.Ticket.ConnectionID != "conn-tkt" {
		t.Fatalf("connection id = %q, want the hold's connection", rec.Ticket.ConnectionID)
	}
	roots := [][]byte{signer.PublicKey()}
	if err := knirvsigning.VerifyResourceTicket(rec, roots, ritChain, spendTicketEpoch, now); err != nil {
		t.Fatalf("gateway verify at floor: %v", err)
	}
	if err := knirvsigning.VerifyResourceTicket(rec, roots, ritChain, spendTicketEpoch+1, now); !errors.Is(err, knirvsigning.ErrTicketEpoch) {
		t.Fatalf("gateway verify above floor: %v, want ErrTicketEpoch", err)
	}
}

// Fail closed: a nil signer, a zero (unset) root epoch and an empty chain id are
// refused before anything is signed.
func TestIssueSpendTicketFailsClosedWhenRootUnset(t *testing.T) {
	env := newBondTestEnv(t)
	holdID := env.openSpendHold(t, "conn-unset", 1_000, time.Now().Add(time.Hour))
	signer := spendTicketSigner(t)
	ctx := context.Background()
	if _, err := env.nrn.IssueSpendTicket(ctx, nil, ritChain, spendTicketEpoch, holdID, spendTicketRequest(10), time.Now(), time.Minute); !errors.Is(err, ErrTicketIssuerNil) {
		t.Fatalf("nil signer: %v, want ErrTicketIssuerNil", err)
	}
	if _, err := env.nrn.IssueSpendTicket(ctx, signer, ritChain, 0, holdID, spendTicketRequest(10), time.Now(), time.Minute); !errors.Is(err, ErrSpendTicketRootEpoch) {
		t.Fatalf("zero epoch: %v, want ErrSpendTicketRootEpoch", err)
	}
	if _, err := env.nrn.IssueSpendTicket(ctx, signer, " ", spendTicketEpoch, holdID, spendTicketRequest(10), time.Now(), time.Minute); !errors.Is(err, ErrSpendTicketChainID) {
		t.Fatalf("empty chain id: %v, want ErrSpendTicketChainID", err)
	}
}

// No open hold: unknown, settled, fully captured and expired holds are refused.
func TestIssueSpendTicketRequiresOpenHold(t *testing.T) {
	env := newBondTestEnv(t)
	signer := spendTicketSigner(t)
	ctx := context.Background()
	now := time.Now()
	if _, err := env.nrn.IssueSpendTicket(ctx, signer, ritChain, spendTicketEpoch, spendHoldID("conn-none"), spendTicketRequest(1), now, time.Minute); !errors.Is(err, ErrSpendHoldUnknown) {
		t.Fatalf("unknown hold: %v, want ErrSpendHoldUnknown", err)
	}

	closed := env.openSpendHold(t, "conn-closed", 100, now.Add(time.Hour))
	if err := env.nrn.CloseSpendHold(closed, now); err != nil {
		t.Fatalf("close: %v", err)
	}
	if _, err := env.nrn.IssueSpendTicket(ctx, signer, ritChain, spendTicketEpoch, closed, spendTicketRequest(1), now, time.Minute); !errors.Is(err, ErrSpendHoldClosed) {
		t.Fatalf("settled hold: %v, want ErrSpendHoldClosed", err)
	}

	full := env.openSpendHold(t, "conn-full", 100, now.Add(time.Hour))
	if err := env.nrn.Capture(full, "call-all", big.NewInt(100), now); err != nil {
		t.Fatalf("capture: %v", err)
	}
	if _, err := env.nrn.IssueSpendTicket(ctx, signer, ritChain, spendTicketEpoch, full, spendTicketRequest(1), now, time.Minute); !errors.Is(err, ErrSpendTicketNoOpenHold) {
		t.Fatalf("fully captured hold: %v, want ErrSpendTicketNoOpenHold", err)
	}

	expiry := now.Add(time.Hour)
	live := env.openSpendHold(t, "conn-expiring", 100, expiry)
	if _, err := env.nrn.IssueSpendTicket(ctx, signer, ritChain, spendTicketEpoch, live, spendTicketRequest(1), expiry.Add(time.Second), time.Minute); !errors.Is(err, ErrSpendTicketNoOpenHold) {
		t.Fatalf("expired hold: %v, want ErrSpendTicketNoOpenHold", err)
	}
}

// Max spend above the uncaptured remainder is refused; at the remainder it passes.
func TestIssueSpendTicketRefusesMaxSpendAboveRemaining(t *testing.T) {
	env := newBondTestEnv(t)
	holdID := env.openSpendHold(t, "conn-rem", 1_000, time.Now().Add(time.Hour))
	if err := env.nrn.Capture(holdID, "call-1", big.NewInt(600), time.Now()); err != nil {
		t.Fatalf("capture: %v", err)
	}
	signer := spendTicketSigner(t)
	ctx := context.Background()
	if _, err := env.nrn.IssueSpendTicket(ctx, signer, ritChain, spendTicketEpoch, holdID, spendTicketRequest(401), time.Now(), time.Minute); !errors.Is(err, ErrSpendTicketOverHold) {
		t.Fatalf("max spend 401 of 400 left: %v, want ErrSpendTicketOverHold", err)
	}
	if _, err := env.nrn.IssueSpendTicket(ctx, signer, ritChain, spendTicketEpoch, holdID, spendTicketRequest(400), time.Now(), time.Minute); err != nil {
		t.Fatalf("max spend 400 of 400 left: %v", err)
	}
}

// The ticket is bound to the hold's Connection and never outlives the hold.
func TestIssueSpendTicketBindsConnectionAndHoldExpiry(t *testing.T) {
	env := newBondTestEnv(t)
	now := time.Now()
	holdExpiry := now.Add(2 * time.Minute)
	holdID := env.openSpendHold(t, "conn-bind", 1_000, holdExpiry)
	signer := spendTicketSigner(t)
	ctx := context.Background()

	other := spendTicketRequest(10)
	other.ConnectionID = "conn-other"
	if _, err := env.nrn.IssueSpendTicket(ctx, signer, ritChain, spendTicketEpoch, holdID, other, now, time.Minute); !errors.Is(err, ErrSpendHoldMismatch) {
		t.Fatalf("other connection: %v, want ErrSpendHoldMismatch", err)
	}

	rec, err := env.nrn.IssueSpendTicket(ctx, signer, ritChain, spendTicketEpoch, holdID, spendTicketRequest(10), now, knirvsigning.MaxResourceTicketLifetime)
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	if rec.Ticket.ExpiresAtUnix != holdExpiry.Unix() {
		t.Fatalf("ticket expiry = %d, want the hold expiry %d", rec.Ticket.ExpiresAtUnix, holdExpiry.Unix())
	}
}

// Malformed requests are refused as ErrSpendTicketShape.
func TestIssueSpendTicketRejectsBadRequest(t *testing.T) {
	env := newBondTestEnv(t)
	holdID := env.openSpendHold(t, "conn-shape", 1_000, time.Now().Add(time.Hour))
	signer := spendTicketSigner(t)
	ctx := context.Background()
	mutate := map[string]func(*knirvsigning.ResourceTicket){
		"no ticket id":  func(r *knirvsigning.ResourceTicket) { r.TicketID = "" },
		"no resource":   func(r *knirvsigning.ResourceTicket) { r.Resource = "" },
		"no action":     func(r *knirvsigning.ResourceTicket) { r.Action = "" },
		"no holder key": func(r *knirvsigning.ResourceTicket) { r.HolderPubKey = "" },
		"no audience":   func(r *knirvsigning.ResourceTicket) { r.Audience = "" },
		"zero spend":    func(r *knirvsigning.ResourceTicket) { r.MaxSpendNRN = 0 },
		"zero uses":     func(r *knirvsigning.ResourceTicket) { r.MaxUses = 0 },
	}
	for name, m := range mutate {
		req := spendTicketRequest(10)
		m(&req)
		if _, err := env.nrn.IssueSpendTicket(ctx, signer, ritChain, spendTicketEpoch, holdID, req, time.Now(), time.Minute); !errors.Is(err, ErrSpendTicketShape) {
			t.Errorf("%s: %v, want ErrSpendTicketShape", name, err)
		}
	}
	for _, ttl := range []time.Duration{0, -time.Second, knirvsigning.MaxResourceTicketLifetime + time.Second} {
		if _, err := env.nrn.IssueSpendTicket(ctx, signer, ritChain, spendTicketEpoch, holdID, spendTicketRequest(10), time.Now(), ttl); !errors.Is(err, ErrSpendTicketShape) {
			t.Errorf("ttl %s: %v, want ErrSpendTicketShape", ttl, err)
		}
	}
	if _, err := env.nrn.IssueSpendTicket(ctx, signer, ritChain, spendTicketEpoch, "", spendTicketRequest(10), time.Now(), time.Minute); !errors.Is(err, ErrSpendTicketShape) {
		t.Errorf("no hold id: %v, want ErrSpendTicketShape", err)
	}
}
