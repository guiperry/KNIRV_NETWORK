package token

// Spend-backed resource tickets (M4b). The root signs a resource ticket only
// against an open per-Connection spend hold, and only for a max spend the hold
// can still cover. The ticket is bound to the hold's Connection and carries the
// root epoch the caller supplies (Q459b: the Oracle's replication / root-signer
// epoch). Signing goes through IssueResourceTicket and the RemoteSigner seam;
// there is no second signing path.
//
// The hold check is a point-in-time read. It does not reserve the ticket's max
// spend: Capture stays the only enforcement of the no-overspend guarantee (under
// n.mu), so a ticket can never move more than the hold still holds.

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
)

// Spend-ticket errors.
var (
	// ErrSpendTicketRootEpoch is returned when the root epoch is zero (unset).
	ErrSpendTicketRootEpoch = errors.New("spend ticket: root epoch unset (fail closed)")
	// ErrSpendTicketChainID is returned when no chain id is configured.
	ErrSpendTicketChainID = errors.New("spend ticket: chain id unset (fail closed)")
	// ErrSpendTicketNoOpenHold is returned when the hold is fully captured or expired.
	ErrSpendTicketNoOpenHold = errors.New("spend ticket: no open spend hold")
	// ErrSpendTicketOverHold is returned when max spend exceeds the uncaptured remainder.
	ErrSpendTicketOverHold = errors.New("spend ticket: max spend exceeds the remaining hold")
	// ErrSpendTicketShape is returned for a malformed ticket request.
	ErrSpendTicketShape = errors.New("spend ticket: invalid ticket request")
)

// IssueSpendTicket has the root signer sign a resource ticket backed by the open
// spend hold holdID. The request supplies the ticket's subject fields; the
// schema, connection id, root epoch and time window are set here. The ticket
// lives for ttl (at most signing.MaxResourceTicketLifetime) and never past the
// hold's own expiry. Fail closed: nil signer, zero root epoch and an empty chain
// id are refused before the hold is read.
func (n *NRN) IssueSpendTicket(ctx context.Context, signer knirvsigning.RemoteSigner, chainID string, rootEpoch uint64, holdID string, req knirvsigning.ResourceTicket, now time.Time, ttl time.Duration) (knirvsigning.ResourceTicketRecord, error) {
	var none knirvsigning.ResourceTicketRecord
	if signer == nil {
		return none, ErrTicketIssuerNil
	}
	if rootEpoch == 0 {
		return none, ErrSpendTicketRootEpoch
	}
	if strings.TrimSpace(chainID) == "" {
		return none, ErrSpendTicketChainID
	}
	if err := checkSpendTicketRequest(holdID, req, ttl); err != nil {
		return none, err
	}

	n.mu.RLock()
	sh, ok := n.spendHolds[holdID]
	if !ok {
		n.mu.RUnlock()
		return none, fmt.Errorf("spend ticket: %w (%s)", ErrSpendHoldUnknown, holdID)
	}
	status := sh.Status
	connectionID := sh.ConnectionID
	holdExpiry := sh.ExpiresAtUnix
	remaining := new(big.Int).Sub(sh.Cap, sh.Spent)
	n.mu.RUnlock()

	switch status {
	case spendStatusPending, spendStatusCapturedPartial:
	case spendStatusSettled, spendStatusClosing:
		return none, fmt.Errorf("spend ticket: %w", ErrSpendHoldClosed)
	default:
		return none, fmt.Errorf("spend ticket: %w (hold %q is %s)", ErrSpendTicketNoOpenHold, holdID, status)
	}
	nowUnix := uint64(now.Unix())
	if holdExpiry != 0 && nowUnix >= holdExpiry {
		return none, fmt.Errorf("spend ticket: %w (hold %q expired)", ErrSpendTicketNoOpenHold, holdID)
	}
	if remaining.Cmp(new(big.Int).SetUint64(req.MaxSpendNRN)) < 0 {
		return none, fmt.Errorf("spend ticket: %w (hold %q has %s left)", ErrSpendTicketOverHold, holdID, remaining.String())
	}
	if req.ConnectionID != "" && req.ConnectionID != connectionID {
		return none, fmt.Errorf("spend ticket: %w (connection %q)", ErrSpendHoldMismatch, req.ConnectionID)
	}

	req.ConnectionID = connectionID
	req.RootEpoch = rootEpoch
	expiresAt := now.Add(ttl)
	if holdExpiry != 0 && uint64(expiresAt.Unix()) > holdExpiry {
		expiresAt = time.Unix(int64(holdExpiry), 0)
	}
	return IssueResourceTicket(ctx, signer, chainID, req, now, expiresAt)
}

// checkSpendTicketRequest validates the caller-supplied ticket fields.
func checkSpendTicketRequest(holdID string, req knirvsigning.ResourceTicket, ttl time.Duration) error {
	switch {
	case holdID == "":
		return fmt.Errorf("%w: hold id is required", ErrSpendTicketShape)
	case strings.TrimSpace(req.TicketID) == "":
		return fmt.Errorf("%w: ticket id is required", ErrSpendTicketShape)
	case strings.TrimSpace(req.Resource) == "":
		return fmt.Errorf("%w: resource is required", ErrSpendTicketShape)
	case strings.TrimSpace(req.Action) == "":
		return fmt.Errorf("%w: action is required", ErrSpendTicketShape)
	case strings.TrimSpace(req.HolderPubKey) == "":
		return fmt.Errorf("%w: holder public key is required", ErrSpendTicketShape)
	case strings.TrimSpace(req.Audience) == "":
		return fmt.Errorf("%w: audience is required", ErrSpendTicketShape)
	case req.MaxSpendNRN == 0:
		return fmt.Errorf("%w: max spend must be positive", ErrSpendTicketShape)
	case req.MaxUses == 0:
		return fmt.Errorf("%w: max uses must be positive", ErrSpendTicketShape)
	case ttl <= 0 || ttl > knirvsigning.MaxResourceTicketLifetime:
		return fmt.Errorf("%w: ttl must be in (0, %s]", ErrSpendTicketShape, knirvsigning.MaxResourceTicketLifetime)
	}
	return nil
}
