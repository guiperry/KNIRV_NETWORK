// Package proctor holds the Proctor's ticket reconciliation (pivot §6.2).
//
// The Proctor records every ticket it issued and matches delivery receipts
// against them. That finds duplicates and disputes. It is reconciliation, not
// enforcement: the gateway and the resource check a ticket's root signature and
// expiry, and this package never does. It holds no key material and imports no
// signing or crypto package; a test pins that import list.
//
// Receipts reach MatchReceipt already authenticated by the caller. Nothing here
// places, captures or releases a hold: a ticket's Status is advice for the code
// that owns the ledger.
package proctor

import (
	"errors"
	"fmt"
	"math/big"
	"sort"
	"sync"
	"time"
)

// Default caps for the in-memory tables. A zero cap in Config selects these.
const (
	DefaultMaxTickets       = 4096
	DefaultMaxFindings      = 1024
	DefaultMaxUsesPerTicket = 1024
)

var (
	ErrDisputeWindow       = errors.New("proctor: dispute window must be positive (no default)")
	ErrTicketShape         = errors.New("proctor: issued ticket is missing a required field")
	ErrTicketConflict      = errors.New("proctor: ticket id already recorded with different contents")
	ErrTableFull           = errors.New("proctor: ticket table is full (fail closed)")
	ErrUnknownReceipt      = errors.New("proctor: no accepted receipt with that id on that ticket")
	ErrDisputeWindowClosed = errors.New("proctor: dispute window for that receipt has closed")
	ErrAmountShape         = errors.New("proctor: amount is not a canonical decimal string of base units")
)

// MaxAmountDigits caps a base-unit decimal string (78 digits holds 2^256), the same
// cap as the SDK delivery receipt.
const MaxAmountDigits = 78

// canonicalAmount: ASCII digits only, 1..MaxAmountDigits long, no leading zero unless
// the value is exactly "0". No sign, space or separator. (No strconv: this package's
// import allow-list is pinned.)
func canonicalAmount(s string) bool {
	if s == "" || len(s) > MaxAmountDigits {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return s == "0" || s[0] != '0'
}

// amountBig parses a canonical amount. The caller has checked canonicalAmount.
func amountBig(s string) *big.Int {
	v, _ := new(big.Int).SetString(s, 10)
	return v
}

// Status is where one issued ticket stands.
type Status string

const (
	// StatusOpen: issued, no accepted receipt yet.
	StatusOpen Status = "open"
	// StatusMatched: at least one accepted receipt; a dispute is still possible.
	StatusMatched Status = "matched"
	// StatusSettled: accepted receipts only and every window closed. Advice:
	// capture SpentNRN and release the rest of the hold.
	StatusSettled Status = "settled"
	// StatusMissingReceipt: no receipt by expiry plus the dispute window.
	// Advice: release the hold ("no receipt, no charge").
	StatusMissingReceipt Status = "missing_receipt"
	// StatusDisputed: a dispute or a receipt the ticket does not cover. Advice:
	// neither capture nor release until someone decides. It is never left
	// automatically.
	StatusDisputed Status = "disputed"
)

// FindingKind names what reconciliation found.
type FindingKind string

const (
	FindingMissingReceipt   FindingKind = "missing_receipt"
	FindingDuplicateReceipt FindingKind = "duplicate_receipt"
	FindingUnknownTicket    FindingKind = "unknown_ticket"
	FindingMalformedReceipt FindingKind = "malformed_receipt"
	FindingMismatch         FindingKind = "mismatch"
	FindingOutsideWindow    FindingKind = "outside_ticket_window"
	FindingOveruse          FindingKind = "overuse"
	FindingOverspend        FindingKind = "overspend"
	FindingLateReceipt      FindingKind = "late_receipt"
	FindingDispute          FindingKind = "dispute"
)

// IssuedTicket is what the Proctor keeps about a ticket it issued. The fields
// mirror the ticket fields of §6.2; the signature is deliberately not kept.
type IssuedTicket struct {
	TicketID     string
	ConnectionID string
	GrantID      string
	Resource     string
	Action       string
	// MaxSpendBase is the ticket maximum spend in BASE UNITS, a canonical decimal string
	// (up to 78 digits, no uint64 ceiling), as the SDK ticket and delivery receipt carry it.
	MaxSpendBase string
	MaxUses      uint32
	IssuedAt     time.Time
	ExpiresAt    time.Time
}

// Receipt is a delivery receipt the caller has already authenticated.
type Receipt struct {
	ReceiptID    string
	TicketID     string
	ConnectionID string
	Resource     string
	Action       string
	// AmountBase is the delivered amount in BASE UNITS (canonical decimal string).
	AmountBase  string
	DeliveredAt time.Time
}

// Finding is one reconciliation result that needs attention.
type Finding struct {
	Kind      FindingKind
	TicketID  string
	ReceiptID string
	Detail    string
	At        time.Time
}

// TicketState is a copy of one ticket's reconciliation state.
type TicketState struct {
	Ticket IssuedTicket
	Status Status
	Uses   uint32
	// SpentBase is the sum of the accepted receipts, in base units (decimal string).
	SpentBase string
	// ReceiptIDs lists the accepted receipts in arrival order.
	ReceiptIDs []string
}

// Config sets the dispute window and the table caps.
type Config struct {
	// DisputeWindow is required. It is how long after a ticket's expiry a
	// receipt may still arrive, and how long after a receipt is matched it may
	// still be disputed.
	DisputeWindow time.Duration
	// MaxTickets, MaxFindings and MaxUsesPerTicket bound memory. Zero selects
	// the default.
	MaxTickets       int
	MaxFindings      int
	MaxUsesPerTicket uint32
	// Sink receives the automatic disputes and the forwarded payer disputes (K5). Nil
	// means none are sent: findings are still recorded, and a payer dispute is refused.
	Sink DisputeSink
}

type acceptedReceipt struct {
	receipt   Receipt
	matchedAt time.Time
	disputed  bool
}

type entry struct {
	ticket   IssuedTicket
	status   Status
	spent    *big.Int
	order    []string
	receipts map[string]*acceptedReceipt
	lastSeen time.Time
}

// Reconciler is the Proctor's ticket and receipt table. It is safe for
// concurrent use. The table is in memory and ends with the Proctor.
type Reconciler struct {
	cfg Config

	mu       sync.Mutex
	tickets  map[string]*entry
	findings []Finding
	dropped  uint64

	// K5 dispute forwarding (dispute_sink.go).
	sent     map[string]struct{}    // ticket|receipt already accepted by the sink
	inflight map[string]struct{}    // ticket|receipt being sent now
	unsent   map[string]AutoDispute // automatic disputes the sink refused, for RetryDisputes
	// sentOrder is the FIFO of sent keys; sent is bounded to maxSent (R3).
	sentOrder []string
	maxSent   int
	// disputesDropped counts disputes lost because unsent was full or retries expired.
	disputesDropped uint64
}

// NewReconciler refuses a non-positive dispute window: the plan asks for a
// "short dispute window" without a length, so the caller must choose one.
func NewReconciler(cfg Config) (*Reconciler, error) {
	if cfg.DisputeWindow <= 0 {
		return nil, ErrDisputeWindow
	}
	if cfg.MaxTickets <= 0 {
		cfg.MaxTickets = DefaultMaxTickets
	}
	if cfg.MaxFindings <= 0 {
		cfg.MaxFindings = DefaultMaxFindings
	}
	if cfg.MaxUsesPerTicket == 0 {
		cfg.MaxUsesPerTicket = DefaultMaxUsesPerTicket
	}
	return &Reconciler{cfg: cfg, tickets: make(map[string]*entry),
		sent: make(map[string]struct{}), inflight: make(map[string]struct{}), unsent: make(map[string]AutoDispute),
		maxSent: cfg.MaxTickets * int(cfg.MaxUsesPerTicket)}, nil
}

// RecordIssued records a ticket this Proctor issued. Recording the same ticket
// again is a no-op; the same ID with different contents is refused. A full
// table is refused too, so the Proctor never issues what it cannot reconcile.
func (r *Reconciler) RecordIssued(t IssuedTicket) error {
	if t.TicketID == "" || t.ConnectionID == "" || t.Resource == "" || t.Action == "" ||
		t.MaxUses == 0 || t.IssuedAt.IsZero() || !t.ExpiresAt.After(t.IssuedAt) {
		return ErrTicketShape
	}
	if !canonicalAmount(t.MaxSpendBase) {
		return fmt.Errorf("%w: max spend %q", ErrAmountShape, t.MaxSpendBase)
	}
	if t.MaxUses > r.cfg.MaxUsesPerTicket {
		return fmt.Errorf("%w: max uses %d exceeds the cap %d", ErrTicketShape, t.MaxUses, r.cfg.MaxUsesPerTicket)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if existing, ok := r.tickets[t.TicketID]; ok {
		if sameTicket(existing.ticket, t) {
			return nil
		}
		return ErrTicketConflict
	}
	if len(r.tickets) >= r.cfg.MaxTickets {
		return ErrTableFull
	}
	r.tickets[t.TicketID] = &entry{ticket: t, status: StatusOpen, spent: new(big.Int), receipts: make(map[string]*acceptedReceipt)}
	return nil
}

// MatchReceipt matches one authenticated receipt against the issued tickets and
// returns what it found. An empty result means the receipt was accepted clean.
// A receipt that produces a finding is never counted toward Uses or SpentNRN.
//
// A finding of kind mismatch, overuse, overspend or late_receipt also raises an
// automatic dispute to the configured Sink (design R3 path b), once per receipt. The
// sink is called after the lock is released; a sink failure is kept as a
// dispute_not_forwarded finding and retried by RetryDisputes. It does not change the
// returned findings.
func (r *Reconciler) MatchReceipt(rc Receipt, now time.Time) []Finding {
	r.mu.Lock()
	out := r.matchLocked(rc, now)
	var auto *AutoDispute
	if len(out) == 1 && autoDisputeKind(out[0].Kind) {
		if e, ok := r.tickets[rc.TicketID]; ok {
			auto = &AutoDispute{TicketID: rc.TicketID, ConnectionID: e.ticket.ConnectionID, ReceiptID: rc.ReceiptID,
				Kind: out[0].Kind, Reason: out[0].Detail, At: now}
		}
	}
	r.mu.Unlock()
	if auto != nil {
		r.forwardAuto(*auto)
	}
	return out
}

// matchLocked is the reconciliation itself. The caller holds r.mu.
func (r *Reconciler) matchLocked(rc Receipt, now time.Time) []Finding {

	if rc.ReceiptID == "" || rc.TicketID == "" || rc.DeliveredAt.IsZero() {
		return r.add(Finding{Kind: FindingMalformedReceipt, TicketID: rc.TicketID, ReceiptID: rc.ReceiptID,
			Detail: "receipt id, ticket id and delivery time are required", At: now})
	}
	if !canonicalAmount(rc.AmountBase) {
		return r.add(Finding{Kind: FindingMalformedReceipt, TicketID: rc.TicketID, ReceiptID: rc.ReceiptID,
			Detail: "receipt amount is not a canonical decimal string of base units", At: now})
	}
	e, ok := r.tickets[rc.TicketID]
	if !ok {
		return r.add(Finding{Kind: FindingUnknownTicket, TicketID: rc.TicketID, ReceiptID: rc.ReceiptID,
			Detail: "this Proctor did not issue that ticket", At: now})
	}
	t := e.ticket
	if _, seen := e.receipts[rc.ReceiptID]; seen {
		// A replay changes nothing: the first copy stays counted once.
		return r.add(Finding{Kind: FindingDuplicateReceipt, TicketID: t.TicketID, ReceiptID: rc.ReceiptID,
			Detail: "receipt id already accepted for this ticket", At: now})
	}
	if e.status == StatusMissingReceipt || e.status == StatusSettled {
		was := e.status
		e.status = StatusDisputed
		return r.add(Finding{Kind: FindingLateReceipt, TicketID: t.TicketID, ReceiptID: rc.ReceiptID,
			Detail: "receipt arrived after the ticket was closed as " + string(was), At: now})
	}
	if rc.ConnectionID != t.ConnectionID || rc.Resource != t.Resource || rc.Action != t.Action {
		e.status = StatusDisputed
		return r.add(Finding{Kind: FindingMismatch, TicketID: t.TicketID, ReceiptID: rc.ReceiptID,
			Detail: "connection, resource or action differs from the issued ticket", At: now})
	}
	if rc.DeliveredAt.Before(t.IssuedAt) || rc.DeliveredAt.After(t.ExpiresAt) {
		e.status = StatusDisputed
		return r.add(Finding{Kind: FindingOutsideWindow, TicketID: t.TicketID, ReceiptID: rc.ReceiptID,
			Detail: "delivery time is outside the ticket's validity window", At: now})
	}
	if uint32(len(e.order)) >= t.MaxUses {
		e.status = StatusDisputed
		return r.add(Finding{Kind: FindingOveruse, TicketID: t.TicketID, ReceiptID: rc.ReceiptID,
			Detail: fmt.Sprintf("ticket allows %d use(s)", t.MaxUses), At: now})
	}
	amount := amountBig(rc.AmountBase)
	left := new(big.Int).Sub(amountBig(t.MaxSpendBase), e.spent)
	if amount.Cmp(left) > 0 {
		e.status = StatusDisputed
		return r.add(Finding{Kind: FindingOverspend, TicketID: t.TicketID, ReceiptID: rc.ReceiptID,
			Detail: fmt.Sprintf("amount %s exceeds the %s left of the ticket's maximum spend", rc.AmountBase, left.String()), At: now})
	}
	// A receipt presented after the ticket's expiry plus the dispute window is
	// late even if no Sweep has run to close the ticket: it must not be accepted
	// clean. Had a Sweep run, the open ticket would already be missing_receipt.
	if e.status == StatusOpen && now.After(t.ExpiresAt.Add(r.cfg.DisputeWindow)) {
		e.status = StatusDisputed
		return r.add(Finding{Kind: FindingLateReceipt, TicketID: t.TicketID, ReceiptID: rc.ReceiptID,
			Detail: "receipt arrived after the ticket's expiry plus dispute window without a sweep", At: now})
	}

	e.receipts[rc.ReceiptID] = &acceptedReceipt{receipt: rc, matchedAt: now}
	e.order = append(e.order, rc.ReceiptID)
	e.spent.Add(e.spent, amount)
	e.lastSeen = now
	if e.status == StatusOpen {
		e.status = StatusMatched
	}
	return nil
}

// Dispute records that an accepted receipt is contested. It is accepted only
// inside the dispute window that started when the receipt was matched.
// Disputing the same receipt twice is a no-op.
func (r *Reconciler) Dispute(ticketID, receiptID, reason string, now time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.tickets[ticketID]
	if !ok {
		return ErrUnknownReceipt
	}
	a, ok := e.receipts[receiptID]
	if !ok {
		return ErrUnknownReceipt
	}
	if a.disputed {
		return nil
	}
	if now.After(a.matchedAt.Add(r.cfg.DisputeWindow)) {
		return ErrDisputeWindowClosed
	}
	a.disputed = true
	e.status = StatusDisputed
	r.add(Finding{Kind: FindingDispute, TicketID: ticketID, ReceiptID: receiptID, Detail: reason, At: now})
	return nil
}

// Sweep closes what time has decided and returns the findings it raised:
//   - an open ticket with no receipt by expiry plus the dispute window becomes
//     StatusMissingReceipt and is flagged once;
//   - a matched ticket becomes StatusSettled once it has expired and the
//     dispute window of its last receipt has closed.
//
// Tickets are visited in ticket-ID order, so the result is deterministic.
func (r *Reconciler) Sweep(now time.Time) []Finding {
	r.mu.Lock()
	defer r.mu.Unlock()
	ids := make([]string, 0, len(r.tickets))
	for id := range r.tickets {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var raised []Finding
	for _, id := range ids {
		e := r.tickets[id]
		switch e.status {
		case StatusOpen:
			if now.After(e.ticket.ExpiresAt.Add(r.cfg.DisputeWindow)) {
				e.status = StatusMissingReceipt
				raised = append(raised, r.add(Finding{Kind: FindingMissingReceipt, TicketID: id,
					Detail: "no delivery receipt by expiry plus the dispute window", At: now})...)
			}
		case StatusMatched:
			if now.After(e.ticket.ExpiresAt) && now.After(e.lastSeen.Add(r.cfg.DisputeWindow)) {
				e.status = StatusSettled
			}
		}
	}
	return raised
}

// State returns a copy of one ticket's state.
func (r *Reconciler) State(ticketID string) (TicketState, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.tickets[ticketID]
	if !ok {
		return TicketState{}, false
	}
	return TicketState{
		Ticket: e.ticket, Status: e.status, Uses: uint32(len(e.order)), SpentBase: e.spent.String(),
		ReceiptIDs: append([]string(nil), e.order...),
	}, true
}

// Findings returns a copy of the kept findings, oldest first, and how many were
// dropped because the list was full.
func (r *Reconciler) Findings() (kept []Finding, dropped uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Finding(nil), r.findings...), r.dropped
}

// Forget drops every ticket of a Connection and returns how many it dropped.
// The Proctor is per Connection and ends with it; findings are kept.
func (r *Reconciler) Forget(connectionID string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for id, e := range r.tickets {
		if e.ticket.ConnectionID == connectionID {
			delete(r.tickets, id)
			n++
		}
	}
	return n
}

// add keeps f while there is room and counts it as dropped otherwise. It always
// returns f so the caller still sees it. The caller holds r.mu.
func (r *Reconciler) add(f Finding) []Finding {
	if len(r.findings) < r.cfg.MaxFindings {
		r.findings = append(r.findings, f)
	} else {
		r.dropped++
	}
	return []Finding{f}
}

func sameTicket(a, b IssuedTicket) bool {
	return a.TicketID == b.TicketID && a.ConnectionID == b.ConnectionID && a.GrantID == b.GrantID &&
		a.Resource == b.Resource && a.Action == b.Action && a.MaxSpendBase == b.MaxSpendBase &&
		a.MaxUses == b.MaxUses && a.IssuedAt.Equal(b.IssuedAt) && a.ExpiresAt.Equal(b.ExpiresAt)
}
