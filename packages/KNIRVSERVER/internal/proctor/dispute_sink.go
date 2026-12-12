package proctor

import (
	"errors"
	"fmt"
	"sort"
	"time"
)

// Dispute forwarding (T-235 K5, design R3 + v2-R4). The Proctor is TRANSPORT only: the
// Oracle decides every dispute (it checks the payer's signature and the reservation).
// This file holds no key material and imports no signing package: a payer dispute is an
// opaque signed envelope that is forwarded byte for byte.

var (
	ErrNoDisputeSink       = errors.New("proctor: no dispute sink is configured")
	ErrNoSignedEnvelope    = errors.New("proctor: a payer dispute needs the signed envelope")
	ErrDisputeNotForwarded = errors.New("proctor: the dispute was not accepted by the sink")
)

// FindingDisputeNotForwarded is raised when the sink refused an automatic dispute.
const FindingDisputeNotForwarded FindingKind = "dispute_not_forwarded"

// AutoDispute is the Reconciler's own dispute (path b). It travels on the internal
// service token only: it can lower the Proctor's own pay, never anyone else's.
type AutoDispute struct {
	TicketID     string
	ConnectionID string
	ReceiptID    string
	Kind         FindingKind // mismatch, overuse, overspend or late_receipt
	Reason       string
	At           time.Time
}

// PayerDispute is a dispute signed by the hold's payer (paths a and c). Signed is the
// payer's SDK message envelope exactly as received; the Oracle verifies it.
type PayerDispute struct {
	TicketID     string
	ConnectionID string
	ReceiptID    string
	Signed       []byte
}

// DisputeSink delivers disputes to the Oracle. KS wiring implements it over the internal
// route /oracle/v3/spend/dispute (kind "reconciler" and kind "payer").
type DisputeSink interface {
	ReconcilerDispute(AutoDispute) error
	PayerDispute(PayerDispute) error
}

func autoDisputeKind(k FindingKind) bool {
	switch k {
	case FindingMismatch, FindingOveruse, FindingOverspend, FindingLateReceipt:
		return true
	}
	return false
}

func disputeKey(ticketID, receiptID string) string { return ticketID + "|" + receiptID }

// forwardAuto sends one automatic dispute once. A concurrent send of the same receipt, or
// one already accepted, is skipped. A refusal keeps the dispute for RetryDisputes.
func (r *Reconciler) forwardAuto(d AutoDispute) {
	sink := r.cfg.Sink
	if sink == nil {
		return
	}
	key := disputeKey(d.TicketID, d.ReceiptID)
	r.mu.Lock()
	if _, ok := r.sent[key]; ok {
		r.mu.Unlock()
		return
	}
	if _, ok := r.inflight[key]; ok {
		r.mu.Unlock()
		return
	}
	r.inflight[key] = struct{}{}
	r.mu.Unlock()

	err := sink.ReconcilerDispute(d)

	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.inflight, key)
	if err == nil {
		r.markSentLocked(key)
		delete(r.unsent, key)
		return
	}
	if _, kept := r.unsent[key]; !kept {
		if len(r.unsent) < r.cfg.MaxFindings {
			r.unsent[key] = d
		} else {
			r.disputesDropped++ // lost: a lost dispute favours the provider, so ops must be able to see it
		}
	}
	r.add(Finding{Kind: FindingDisputeNotForwarded, TicketID: d.TicketID, ReceiptID: d.ReceiptID,
		Detail: "automatic " + string(d.Kind) + " dispute refused by the sink: " + err.Error(), At: d.At})
}

// markSentLocked records a key the sink accepted and keeps the set bounded: past maxSent
// the oldest key is forgotten. A forgotten key can at worst be sent once more; the Oracle
// treats a repeated dispute of one receipt as a no-op (v2-R4). The caller holds r.mu.
func (r *Reconciler) markSentLocked(key string) {
	if _, ok := r.sent[key]; ok {
		return
	}
	r.sent[key] = struct{}{}
	r.sentOrder = append(r.sentOrder, key)
	for len(r.sentOrder) > r.maxSent {
		delete(r.sent, r.sentOrder[0])
		r.sentOrder = r.sentOrder[1:]
	}
}

// DisputesDropped is how many automatic disputes were lost because the retry table was
// full. A non-zero value means the Oracle was unreachable for long enough to lose
// disputes; ops should alert on it.
func (r *Reconciler) DisputesDropped() uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.disputesDropped
}

// RetryDisputes sends the automatic disputes the sink refused earlier, in ticket and
// receipt order. It returns how many are still unsent.
func (r *Reconciler) RetryDisputes() int {
	r.mu.Lock()
	keys := make([]string, 0, len(r.unsent))
	for k := range r.unsent {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	pending := make([]AutoDispute, 0, len(keys))
	for _, k := range keys {
		pending = append(pending, r.unsent[k])
	}
	r.mu.Unlock()
	for _, d := range pending {
		r.forwardAuto(d)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.unsent)
}

// ForwardPayerDispute carries a payer-signed dispute to the Oracle, unchanged. It never
// looks inside the envelope and never decides the window: the Oracle checks its own
// reservation's matures_at (v2-R4), and this Proctor's match time is a different anchor.
// Order: the receipt must be an accepted receipt of the ticket; the envelope is then sent
// (a COPY, byte for byte, with the ticket's ConnectionID); only when the sink accepts it
// is the receipt marked disputed here, without a local window check. A refusal changes
// nothing local. A receipt already disputed, or one being forwarded right now, is a no-op:
// nothing is sent twice. The sink is called in the caller's goroutine, so the KS wiring's
// sink needs its own short timeout.
func (r *Reconciler) ForwardPayerDispute(ticketID, receiptID string, signed []byte, now time.Time) error {
	sink := r.cfg.Sink
	if sink == nil {
		return ErrNoDisputeSink
	}
	if len(signed) == 0 {
		return ErrNoSignedEnvelope
	}
	key := "payer|" + disputeKey(ticketID, receiptID)
	r.mu.Lock()
	e, ok := r.tickets[ticketID]
	if !ok {
		r.mu.Unlock()
		return ErrUnknownReceipt
	}
	a, ok := e.receipts[receiptID]
	if !ok {
		r.mu.Unlock()
		return ErrUnknownReceipt
	}
	if a.disputed {
		r.mu.Unlock()
		return nil
	}
	if _, busy := r.inflight[key]; busy {
		r.mu.Unlock()
		return nil
	}
	r.inflight[key] = struct{}{}
	connectionID := e.ticket.ConnectionID
	r.mu.Unlock()

	err := sink.PayerDispute(PayerDispute{TicketID: ticketID, ConnectionID: connectionID, ReceiptID: receiptID,
		Signed: append([]byte(nil), signed...)})

	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.inflight, key)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrDisputeNotForwarded, err)
	}
	// The Oracle accepted it: record that here. No window check: the Oracle decided.
	if e, ok := r.tickets[ticketID]; ok {
		if a, ok := e.receipts[receiptID]; ok && !a.disputed {
			a.disputed = true
			e.status = StatusDisputed
			r.add(Finding{Kind: FindingDispute, TicketID: ticketID, ReceiptID: receiptID,
				Detail: "payer dispute accepted by the Oracle", At: now})
		}
	}
	return nil
}
