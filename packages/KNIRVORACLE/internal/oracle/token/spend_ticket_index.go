package token

// Issued spend-ticket index (T-235 K1a, design v2-R1).
//
// IssueSpendTicket[Big] records every spend ticket the root signs, in two durable
// records on the replicated ledger:
//
//  1. spend_ticket_index, written under n.mu BEFORE the signer is called, with
//     the hold checks in the same critical section: the row is "issuing";
//  2. spend_ticket_signed, written after a successful signature: the row is
//     "issued" and keeps the sha256 of the signature bytes (never the signature).
//
// A ticket id is indexed at most once (ErrSpendTicketIDUsed), so a re-sent id is
// refused instead of signed twice. A row left "issuing" (signer failure, or a
// failure to record the mark) is never returned to the caller and can never back
// a capture: SpendTicketForCapture refuses it. Receipt-gated capture (K1) and the
// per-ticket reserved remainder (K2) build on this index; this unit adds no
// capture path and moves no money.

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"

	"github.com/knirvcorp/knirvoracle/internal/oracle/ledger"
)

// Issued spend-ticket index errors.
var (
	// ErrSpendTicketIDUsed is returned when the ticket id was already indexed by
	// this root. Ticket ids are single use; the caller must choose a new id.
	ErrSpendTicketIDUsed = errors.New("spend ticket: ticket id already used")
	// ErrSpendTicketUnknown is returned for a ticket id this root never indexed.
	ErrSpendTicketUnknown = errors.New("spend ticket: ticket id unknown")
	// ErrSpendTicketNotIssued is returned for a ticket whose signature never
	// completed (row still "issuing"). It can never back a capture.
	ErrSpendTicketNotIssued = errors.New("spend ticket: ticket was never issued (fail closed)")
)

// spendTicket is the in-memory index row of one spend ticket.
type spendTicket struct {
	TicketID        string
	HoldID          string
	ConnectionID    string
	Resource        string
	Action          string
	MaxSpend        *big.Int
	ExpiresAtUnix   uint64
	State           string
	SignatureSHA256 string
	// Captured is the total captured against this ticket by signed receipts
	// (T-235 K1); nil means zero.
	Captured *big.Int
}

// SpendTicketView is a read-only copy of an issued-ticket index row.
type SpendTicketView struct {
	TicketID        string
	HoldID          string
	ConnectionID    string
	Resource        string
	Action          string
	MaxSpend        *big.Int
	ExpiresAtUnix   uint64
	State           string
	SignatureSHA256 string
}

func (t *spendTicket) view() *SpendTicketView {
	return &SpendTicketView{
		TicketID: t.TicketID, HoldID: t.HoldID, ConnectionID: t.ConnectionID,
		Resource: t.Resource, Action: t.Action, MaxSpend: new(big.Int).Set(t.MaxSpend),
		ExpiresAtUnix: t.ExpiresAtUnix, State: t.State, SignatureSHA256: t.SignatureSHA256,
	}
}

// markSpendTicketSigned records the "issued" mark for an indexed ticket. It runs
// after the signer returned, under n.mu. The row must still be "issuing": a row
// that is missing or already issued (e.g. a concurrent hydrate) fails closed.
func (n *NRN) markSpendTicketSigned(ticketID string, signature []byte) error {
	sum := sha256.Sum256(signature)
	digest := hex.EncodeToString(sum[:])
	n.mu.Lock()
	defer n.mu.Unlock()
	t, ok := n.spendTickets[ticketID]
	if !ok || t.State != ledger.SpendTicketStateIssuing {
		return fmt.Errorf("spend ticket: signed mark: %w (%s)", ErrSpendTicketNotIssued, ticketID)
	}
	if err := n.record(ledger.KindSpendTicketSigned, ledger.SpendTicketSigned{TicketID: ticketID, SignatureSHA256: digest}); err != nil {
		return fmt.Errorf("spend ticket: signed record: %w", err)
	}
	t.State = ledger.SpendTicketStateIssued
	t.SignatureSHA256 = digest
	return nil
}

// GetSpendTicket returns a read-only view of an indexed ticket in any state.
func (n *NRN) GetSpendTicket(ticketID string) (*SpendTicketView, error) {
	n.mu.RLock()
	defer n.mu.RUnlock()
	t, ok := n.spendTickets[ticketID]
	if !ok {
		return nil, fmt.Errorf("%w (%s)", ErrSpendTicketUnknown, ticketID)
	}
	return t.view(), nil
}

// SpendTicketForCapture returns the index row a capture may be checked against:
// only an "issued" row. Unknown ids and rows still "issuing" are refused (fail
// closed). Window, receipt and remainder checks belong to the capture units
// (T-235 K1/K2), which call this first.
func (n *NRN) SpendTicketForCapture(ticketID string) (*SpendTicketView, error) {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.spendTicketForCaptureLocked(ticketID)
}

func (n *NRN) spendTicketForCaptureLocked(ticketID string) (*SpendTicketView, error) {
	t, ok := n.spendTickets[ticketID]
	if !ok {
		return nil, fmt.Errorf("%w (%s)", ErrSpendTicketUnknown, ticketID)
	}
	if t.State != ledger.SpendTicketStateIssued {
		return nil, fmt.Errorf("%w (%s is %s)", ErrSpendTicketNotIssued, ticketID, t.State)
	}
	return t.view(), nil
}

// HydrateSpendTickets replaces the in-memory issued-ticket index with the ledger
// state, so a restarted or promoted root refuses a reused ticket id and knows
// which tickets were signed.
func (n *NRN) HydrateSpendTickets(tickets map[string]ledger.SpendTicketState) error {
	restored := make(map[string]*spendTicket, len(tickets))
	for id, st := range tickets {
		if st.TicketID != id {
			return fmt.Errorf("hydrate spend ticket %q: row names ticket %q", id, st.TicketID)
		}
		maxSpend, ok := new(big.Int).SetString(st.MaxSpendBaseUnits, 10)
		if !ok || maxSpend.Sign() <= 0 {
			return fmt.Errorf("hydrate spend ticket %q max spend: not a positive decimal integer", id)
		}
		switch st.State {
		case ledger.SpendTicketStateIssuing, ledger.SpendTicketStateIssued:
		default:
			return fmt.Errorf("hydrate spend ticket %q: unknown state %q", id, st.State)
		}
		captured := new(big.Int)
		if st.CapturedBaseUnits != "" {
			c, ok := new(big.Int).SetString(st.CapturedBaseUnits, 10)
			if !ok || c.Sign() < 0 || c.Cmp(maxSpend) > 0 {
				return fmt.Errorf("hydrate spend ticket %q captured total: not within [0, max spend]", id)
			}
			captured = c
		}
		restored[id] = &spendTicket{
			TicketID: st.TicketID, HoldID: st.HoldID, ConnectionID: st.ConnectionID,
			Resource: st.Resource, Action: st.Action, MaxSpend: maxSpend,
			ExpiresAtUnix: st.ExpiresAtUnix, State: st.State, SignatureSHA256: st.SignatureSHA256,
			Captured: captured,
		}
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.spendTickets = restored
	return nil
}
