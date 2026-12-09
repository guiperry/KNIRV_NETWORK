package token

// Root-side issuance of resource tickets (M3 / Q384). The root key (or a promoted
// bootnode key) signs through the knirvsigning.RemoteSigner seam, the same one the
// replication and bond paths use, so no raw private key is held here. The gateway
// verifies the result locally with signing.VerifyResourceTicket.

import (
	"context"
	"errors"
	"fmt"
	"time"

	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
)

// ErrTicketIssuerNil is returned when no root signer is supplied.
var ErrTicketIssuerNil = errors.New("resource ticket: nil root signer")

// IssueResourceTicket validates the ticket window and shape, then has the root
// signer sign the canonical envelope. issuedAt is the issuer's clock; the window is
// fixed by the caller's ticket (ExpiresAtUnix must be set, lifetime capped).
func IssueResourceTicket(ctx context.Context, signer knirvsigning.RemoteSigner, chainID string, t knirvsigning.ResourceTicket, issuedAt, expiresAt time.Time) (knirvsigning.ResourceTicketRecord, error) {
	if signer == nil {
		return knirvsigning.ResourceTicketRecord{}, ErrTicketIssuerNil
	}
	t = knirvsigning.NewResourceTicket(t, issuedAt, expiresAt)
	env, err := knirvsigning.ResourceTicketEnvelope(chainID, t)
	if err != nil {
		return knirvsigning.ResourceTicketRecord{}, err
	}
	signed, err := signer.SignMessage(ctx, env)
	if err != nil {
		return knirvsigning.ResourceTicketRecord{}, fmt.Errorf("resource ticket: root sign: %w", err)
	}
	return knirvsigning.ResourceTicketRecord{Ticket: t, Signed: signed}, nil
}
