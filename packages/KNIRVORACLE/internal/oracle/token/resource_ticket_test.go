package token

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
)

const ritChain = "knirv-test-1"

func ritKey(b byte) []byte { return bytes.Repeat([]byte{b}, 32) }

func ritTicket() knirvsigning.ResourceTicket {
	return knirvsigning.ResourceTicket{
		TicketID:     "tkt-issue-1",
		Resource:     "knirv://cortex/c1/stem/s1",
		Action:       "invoke",
		ConnectionID: "conn-1",
		HolderPubKey: "02aa",
		Audience:     "gateway",
		MaxUses:      1,
		RootEpoch:    3,
	}
}

func TestIssueResourceTicketVerifiesAtGateway(t *testing.T) {
	signer, err := knirvsigning.NewLocalSigner(ritKey(0x33))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0)
	rec, err := IssueResourceTicket(context.Background(), signer, ritChain, ritTicket(), now, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("IssueResourceTicket: %v", err)
	}
	if err := knirvsigning.VerifyResourceTicket(rec, [][]byte{signer.PublicKey()}, ritChain, 0, now); err != nil {
		t.Fatalf("issued ticket does not verify: %v", err)
	}
	if rec.Ticket.ConnectionID != "conn-1" {
		t.Fatalf("issued ticket connection_id = %q, want conn-1", rec.Ticket.ConnectionID)
	}
}

func TestIssueResourceTicketRefusesNoExpiry(t *testing.T) {
	signer, err := knirvsigning.NewLocalSigner(ritKey(0x33))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0)
	// A zero expiry is refused by the shape check before anything is signed.
	if _, err := IssueResourceTicket(context.Background(), signer, ritChain, ritTicket(), now, time.Unix(0, 0)); !errors.Is(err, knirvsigning.ErrTicketNoExpiry) {
		t.Fatalf("expiry at epoch 0: got %v, want ErrTicketNoExpiry", err)
	}
}

func TestIssueResourceTicketRefusesNilSigner(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	if _, err := IssueResourceTicket(context.Background(), nil, ritChain, ritTicket(), now, now.Add(time.Minute)); !errors.Is(err, ErrTicketIssuerNil) {
		t.Fatalf("nil signer: got %v, want ErrTicketIssuerNil", err)
	}
}
