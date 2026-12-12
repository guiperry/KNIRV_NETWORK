package proctor

// The Proctor service (pivot §6.1, §6.2, M2-2b). One Proctor serves one
// Connection and ends with it; KNIRVSERVER owns the lifecycle.
//
// What it does: check a request against the grant's scope, spending cap and
// expiry, and, when the request passes, emit two RECORDS: a hold request (for the
// code that owns the ledger) and a root-ticket request (for the root, which alone
// signs). It is deterministic and fails closed: anything out of scope, expired,
// over the cap, or not understood is refused.
//
// What it does not do:
//   - It never checks a ticket. There is no ticket-verify method on purpose
//     (pivot §6.2 :172-178: the gateway and the resource check a root signature
//     and expiry; the Proctor is the payee and must not judge validity). A test
//     pins the method names and this package's import list.
//   - It holds no key material and signs nothing; it places no hold and asks no
//     root. The records are data for the caller.
//   - Advice never authorises. Request.Advice is carried into the records as
//     information only; Check ignores it when deciding.
//
// The grant and hold facts come from the caller through GrantRef and the small
// Facts interface below, so this package imports nothing from the connection
// package. The caller adapts that package's Connection into a GrantRef after the
// grant has been verified there.
//
// WIRING HARD LINES (for the unit that mounts this package; V M2-2b N1, N3):
//  1. Check trusts the caller-presented GrantRef. The wiring unit MUST obtain the
//     GrantRef from the verified Connection/store, never from the request. Check
//     takes scope, cap and expiry from the GrantRef it is given, not from Facts;
//     Facts is read only once, by ProctorFor, to bind the ids.
//  2. The grant does not bound a ticket's MaxUses, and the TTL is only clamped to
//     the grant's expiry. A rule that caps MaxUses (and the ticket lifetime) belongs
//     in the wiring unit or the root's ticket route, not here.
// Tests named TestWiringRule... pin both behaviours, so a change must update this list.

import (
	"errors"
	"fmt"
	"math/big"
	"sort"
	"sync"
	"time"
)

// DefaultMaxRequests bounds the request records one Service keeps. A zero
// ServiceConfig.MaxRequests selects it.
const DefaultMaxRequests = 4096

// NRNDecimals is the number of decimals of NRN: 1 NRN = 10^NRNDecimals base units.
// Source of truth: KNIRVORACLE internal/oracle/token/nrn.go (decimals: 18), which
// this module cannot import (internal, other module); a test reads that file and
// fails if the two differ.
const NRNDecimals = 18

// UNITS (Q506 T2). Every "NRN" amount in this package is a WHOLE-NRN uint64: the
// grant cap (GrantRef.CapNRN), Request.MaxSpendNRN, HoldRequest.AmountNRN and
// TicketRequest.MaxSpendNRN. The cap check is done in BASE UNITS with big.Int, so
// nothing is ever computed as uint64 * 10^18. The records also carry the exact
// base-unit amount as a decimal string (AmountBaseUnits, MaxSpendBaseUnits): that
// is what the Oracle's ticket request takes as max_spend_base_units.

// NRNToBaseUnits converts whole NRN to base units without overflow.
func NRNToBaseUnits(whole uint64) *big.Int {
	return new(big.Int).Mul(new(big.Int).SetUint64(whole), baseUnitsPerNRN())
}

func baseUnitsPerNRN() *big.Int {
	return new(big.Int).Exp(big.NewInt(10), big.NewInt(NRNDecimals), nil)
}

var (
	ErrNoFacts          = errors.New("proctor: a grant facts source is required")
	ErrNoServerID       = errors.New("proctor: a server id is required")
	ErrUnknownConn      = errors.New("proctor: unknown connection")
	ErrNoProctorID      = errors.New("proctor: the connection has no proctor id")
	ErrProctorIDReused  = errors.New("proctor: another connection already uses that proctor id")
	ErrClosed           = errors.New("proctor: this connection's proctor is closed")
	ErrGrantMismatch    = errors.New("proctor: grant does not belong to this connection")
	ErrBadRequest       = errors.New("proctor: request is missing a required field")
	ErrWrongStem        = errors.New("proctor: request is not from the grant's stem")
	ErrGrantNoExpiry    = errors.New("proctor: grant has no expiry (fail closed)")
	ErrGrantExpired     = errors.New("proctor: grant expired")
	ErrOutOfScope       = errors.New("proctor: resource or action is outside the grant's scope")
	ErrNoCap            = errors.New("proctor: grant has no spending cap, so it allows no spend")
	ErrOverCap          = errors.New("proctor: request would exceed the grant's spending cap")
	ErrRequestConflict  = errors.New("proctor: request id already recorded with different contents")
	ErrRequestTableFull = errors.New("proctor: request table is full (fail closed)")
	ErrCommitStore      = errors.New("proctor: the committed-spend store failed (fail closed)")
	ErrUnknownRequest   = errors.New("proctor: no such recorded request")
	ErrTicketed         = errors.New("proctor: the request reached the broker; it cannot be released")
	ErrReleaseUnderflow = errors.New("proctor: release would take the committed spend below zero (fail closed)")
)

// GrantRef is the verified grant and hold facts one Connection's Proctor needs.
// The caller fills it from a grant it has already verified; this package never
// verifies a grant. CapNRN nil means the grant carries no cap.
//
// It MUST be built from the verified Connection/store, never from a request:
// Check believes whatever GrantRef it is handed.
type GrantRef struct {
	GrantID      string
	ConnectionID string
	ProctorID    string // from the Connection's Proctor row; one per Connection
	CortexID     string
	StemID       string
	// HoldID names the NRN hold backing the Connection ("" until one is placed).
	HoldID    string
	ExpiresAt time.Time
	// CapNRN is the grant's spending cap in WHOLE NRN (nil = no cap).
	CapNRN *uint64
	// Resources and Actions are the exact values the grant allows. There are no
	// wildcards: an empty list allows nothing.
	Resources []string
	Actions   []string
}

// Facts looks up the grant facts of a connection. ok is false for an unknown or
// disconnected connection.
type Facts interface {
	GrantRefFor(connectionID string) (GrantRef, bool)
}

// Request is one Stem's ask for a ticket-backed session.
type Request struct {
	RequestID    string
	ConnectionID string
	StemID       string
	Resource     string
	Action       string
	// MaxSpendNRN is the requested spend in WHOLE NRN.
	MaxSpendNRN uint64
	MaxUses     uint32
	// TTL is how long the ticket should live; it is clamped to the grant's expiry.
	TTL time.Duration
	// Advice is a model's or caller's recommendation. It is recorded, never used to decide.
	Advice string
}

// HoldRequest asks the ledger owner to hold AmountNRN (WHOLE NRN) for the
// connection. AmountBaseUnits is the same amount in base units as a decimal
// string (AmountNRN x 10^NRNDecimals, exact).
type HoldRequest struct {
	RequestID       string
	ProctorID       string
	ConnectionID    string
	GrantID         string
	HoldID          string
	AmountNRN       uint64
	AmountBaseUnits string
	ExpiresAt       time.Time
}

// TicketRequest asks the root to sign a ticket. It is a record, not a ticket.
// MaxSpendNRN is WHOLE NRN; MaxSpendBaseUnits is the same amount in base units as
// a decimal string (exact), the value for the Oracle's max_spend_base_units.
type TicketRequest struct {
	RequestID         string
	ProctorID         string
	ConnectionID      string
	GrantID           string
	CortexID          string
	StemID            string
	Resource          string
	Action            string
	MaxSpendNRN       uint64
	MaxSpendBaseUnits string
	MaxUses           uint32
	ExpiresAt         time.Time
	Advice            string
}

// Decision is what an allowed Check produced.
type Decision struct {
	Hold   HoldRequest
	Ticket TicketRequest
}

// CommitStore keeps each connection's committed spend, in BASE UNITS, outside this
// process (Q508 X5), so a restart cannot re-open the cap. It is optional: with none,
// the total lives in memory only, as before. Check only ever raises the stored value;
// the Proctor saves BEFORE it records a request, and refuses the request if the save
// fails. The one lowering write is Release (T-233 S2a): it saves the total minus one
// un-ticketed request BEFORE it drops that request. A store that refuses a lower
// value makes Release fail closed: nothing changes and the charge stands.
type CommitStore interface {
	LoadCommitted(connectionID string) (*big.Int, error)
	SaveCommitted(connectionID string, total *big.Int) error
}

// CommitReleaser is an OPTIONAL CommitStore extension (T-233 S2b) for a store that
// keeps SaveCommitted grow-only: Release then calls ReleaseCommitted with the
// request id, the request's recorded amount (base units) and the new total, instead
// of SaveCommitted. The store must lower its value by exactly amount, keyed by
// requestID (a repeat is a no-op), and refuse if the result is not total.
type CommitReleaser interface {
	ReleaseCommitted(connectionID, requestID string, amount, total *big.Int) error
}

// ServiceConfig configures a Service.
type ServiceConfig struct {
	Commits     CommitStore // optional; see CommitStore
	ServerID    string
	Facts       Facts
	MaxRequests int // 0 selects DefaultMaxRequests
}

// Service hands out one Proctor per Connection.
type Service struct {
	mu          sync.Mutex
	serverID    string
	facts       Facts
	commits     CommitStore
	maxRequests int
	byConn      map[string]*Proctor
	idOwner     map[string]string // proctor id -> connection id
	total       int               // request records across all proctors
}

// NewService returns an empty Service.
func NewService(cfg ServiceConfig) (*Service, error) {
	if cfg.Facts == nil {
		return nil, ErrNoFacts
	}
	if cfg.ServerID == "" {
		return nil, ErrNoServerID
	}
	max := cfg.MaxRequests
	if max <= 0 {
		max = DefaultMaxRequests
	}
	return &Service{
		serverID: cfg.ServerID, facts: cfg.Facts, commits: cfg.Commits, maxRequests: max,
		byConn: map[string]*Proctor{}, idOwner: map[string]string{},
	}, nil
}

// ProctorFor returns the Proctor of a connection, creating it on first use. The
// same connection always gets the same Proctor; two connections never share one,
// even on one Stem. An unknown connection, or one whose proctor id is empty or
// already used by another connection, is refused.
func (s *Service) ProctorFor(connectionID string) (*Proctor, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p, ok := s.byConn[connectionID]; ok {
		return p, nil
	}
	g, ok := s.facts.GrantRefFor(connectionID)
	if !ok || connectionID == "" || g.ConnectionID != connectionID {
		return nil, ErrUnknownConn
	}
	if g.ProctorID == "" {
		return nil, ErrNoProctorID
	}
	if owner, used := s.idOwner[g.ProctorID]; used && owner != connectionID {
		return nil, ErrProctorIDReused
	}
	committed := new(big.Int)
	if s.commits != nil {
		// Restore what this connection already committed (Q508 X5). An unreadable or
		// nonsensical value refuses the connection: never start from zero by guess.
		stored, err := s.commits.LoadCommitted(connectionID)
		if err != nil {
			return nil, fmt.Errorf("%w: load: %v", ErrCommitStore, err)
		}
		if stored != nil {
			if stored.Sign() < 0 {
				return nil, fmt.Errorf("%w: load: negative amount", ErrCommitStore)
			}
			committed.Set(stored)
		}
	}
	p := &Proctor{svc: s, id: g.ProctorID, connectionID: connectionID, requests: map[string]Decision{}, committed: committed,
		ticketed: map[string]bool{}, released: map[string]bool{}}
	s.byConn[connectionID] = p
	s.idOwner[g.ProctorID] = connectionID
	return p, nil
}

// Proctor is the Proctor of one Connection.
type Proctor struct {
	svc          *Service
	id           string
	connectionID string

	// guarded by svc.mu
	closed    bool
	committed *big.Int // BASE UNITS already requested under this connection's cap
	requests  map[string]Decision
	ticketed  map[string]bool // request ids whose Decision went to the broker (MarkTicketed)
	released  map[string]bool // request ids released at least once (a repeat Release is a no-op)
}

// ID is the Proctor's id.
func (p *Proctor) ID() string { return p.id }

// ConnectionID is the one connection this Proctor serves.
func (p *Proctor) ConnectionID() string { return p.connectionID }

// Close stops the Proctor accepting requests (the Connection ended). Records
// already produced are kept. Closing twice is harmless.
func (p *Proctor) Close() {
	p.svc.mu.Lock()
	p.closed = true
	p.svc.mu.Unlock()
}

// Check decides one request against the presented grant facts (which the caller
// must have taken from the verified Connection/store, never from the request) and, when it
// passes, returns the hold request and the root-ticket request records. It never
// reads the clock: now is the caller's. A refused request changes nothing.
//
// The order is fixed and every step fails closed: closed, grant belongs here,
// request shape and stem, grant expiry, scope, cap. A repeat of an already
// recorded request id with the same contents returns the same records and does
// not count against the cap again; the same id with other contents is refused.
func (p *Proctor) Check(g GrantRef, req Request, now time.Time) (Decision, error) {
	s := p.svc
	s.mu.Lock()
	defer s.mu.Unlock()
	if p.closed {
		return Decision{}, ErrClosed
	}
	if g.GrantID == "" || g.ConnectionID != p.connectionID || g.ProctorID != p.id {
		return Decision{}, ErrGrantMismatch
	}
	if req.RequestID == "" || req.StemID == "" || req.Resource == "" || req.Action == "" ||
		req.MaxUses == 0 || req.TTL <= 0 || req.ConnectionID != p.connectionID {
		return Decision{}, ErrBadRequest
	}
	if req.StemID != g.StemID || g.StemID == "" {
		return Decision{}, ErrWrongStem
	}
	if g.ExpiresAt.IsZero() {
		return Decision{}, ErrGrantNoExpiry
	}
	if !now.Before(g.ExpiresAt) {
		return Decision{}, ErrGrantExpired
	}
	if !contains(g.Resources, req.Resource) || !contains(g.Actions, req.Action) {
		return Decision{}, ErrOutOfScope
	}
	expires := now.Add(req.TTL)
	if expires.After(g.ExpiresAt) {
		expires = g.ExpiresAt
	}
	ask := NRNToBaseUnits(req.MaxSpendNRN)
	dec := Decision{
		Hold: HoldRequest{
			RequestID: req.RequestID, ProctorID: p.id, ConnectionID: p.connectionID, GrantID: g.GrantID,
			HoldID: g.HoldID, AmountNRN: req.MaxSpendNRN, AmountBaseUnits: ask.String(), ExpiresAt: expires,
		},
		Ticket: TicketRequest{
			RequestID: req.RequestID, ProctorID: p.id, ConnectionID: p.connectionID, GrantID: g.GrantID,
			CortexID: g.CortexID, StemID: g.StemID, Resource: req.Resource, Action: req.Action,
			MaxSpendNRN: req.MaxSpendNRN, MaxSpendBaseUnits: ask.String(), MaxUses: req.MaxUses, ExpiresAt: expires, Advice: req.Advice,
		},
	}
	if prev, seen := p.requests[req.RequestID]; seen {
		// A retry: same contents answers the same records (the expiry is the first
		// attempt's), other contents is a conflict. Nothing is counted twice.
		if prev.Ticket.sameAsk(dec.Ticket) {
			return prev, nil
		}
		return Decision{}, ErrRequestConflict
	}
	if req.MaxSpendNRN > 0 {
		if g.CapNRN == nil {
			return Decision{}, ErrNoCap
		}
		capBase := NRNToBaseUnits(*g.CapNRN)
		if ask.Cmp(capBase) > 0 || new(big.Int).Add(p.committed, ask).Cmp(capBase) > 0 {
			return Decision{}, ErrOverCap
		}
	}
	if s.total >= s.maxRequests {
		return Decision{}, ErrRequestTableFull
	}
	next := new(big.Int).Add(p.committed, ask)
	if s.commits != nil && ask.Sign() > 0 {
		// Persist BEFORE recording: if the write fails nothing is counted or issued.
		if err := s.commits.SaveCommitted(p.connectionID, next); err != nil {
			return Decision{}, fmt.Errorf("%w: save: %v", ErrCommitStore, err)
		}
	}
	p.committed = next
	p.requests[req.RequestID] = dec
	s.total++
	return dec, nil
}

// MarkTicketed records that a request's Decision went to the broker (a ticket may
// exist). The caller MUST mark a request BEFORE it hands the Decision on, and must
// not hand it on if marking fails. A ticketed request can never be released. An
// unknown request is refused; marking twice is harmless.
func (p *Proctor) MarkTicketed(requestID string) error {
	p.svc.mu.Lock()
	defer p.svc.mu.Unlock()
	if _, ok := p.requests[requestID]; !ok {
		return ErrUnknownRequest
	}
	p.ticketed[requestID] = true
	return nil
}

// Release undoes one recorded request that never reached the broker (T-233 S2a:
// nothing is charged when recording the Decision fails). It lowers the committed
// spend by exactly that request's amount, saves the lowered total through the
// CommitStore FIRST (so the release survives a restart), then drops the request
// record and frees its table slot. It fails closed and changes nothing when the
// request was ticketed, is unknown, would take the total below zero, or the store
// refuses the write. Releasing an already released request is a no-op. A closed
// Proctor can still release.
func (p *Proctor) Release(requestID string) error {
	s := p.svc
	s.mu.Lock()
	defer s.mu.Unlock()
	dec, ok := p.requests[requestID]
	if !ok {
		if p.released[requestID] {
			return nil
		}
		return ErrUnknownRequest
	}
	if p.ticketed[requestID] {
		return ErrTicketed
	}
	ask := NRNToBaseUnits(dec.Hold.AmountNRN)
	next := new(big.Int).Sub(p.committed, ask)
	if next.Sign() < 0 {
		return ErrReleaseUnderflow
	}
	if s.commits != nil && ask.Sign() > 0 {
		// Persist BEFORE dropping: if the write fails the request and its charge stay.
		var err error
		if r, ok := s.commits.(CommitReleaser); ok {
			err = r.ReleaseCommitted(p.connectionID, requestID, ask, next)
		} else {
			err = s.commits.SaveCommitted(p.connectionID, next)
		}
		if err != nil {
			return fmt.Errorf("%w: release: %v", ErrCommitStore, err)
		}
	}
	p.committed = next
	delete(p.requests, requestID)
	p.released[requestID] = true
	s.total--
	return nil
}

// CommittedNRN is how much this connection's requests have asked to spend so far,
// in WHOLE NRN. Requests are whole NRN and each is within the cap, so the sum is
// an exact whole number that fits a uint64.
func (p *Proctor) CommittedNRN() uint64 {
	p.svc.mu.Lock()
	defer p.svc.mu.Unlock()
	if p.committed == nil {
		return 0
	}
	return new(big.Int).Quo(p.committed, baseUnitsPerNRN()).Uint64()
}

// CommittedBaseUnits is the same total in base units (a copy).
func (p *Proctor) CommittedBaseUnits() *big.Int {
	p.svc.mu.Lock()
	defer p.svc.mu.Unlock()
	if p.committed == nil {
		return new(big.Int)
	}
	return new(big.Int).Set(p.committed)
}

// Requests returns this connection's recorded decisions in request id order.
func (p *Proctor) Requests() []Decision {
	p.svc.mu.Lock()
	defer p.svc.mu.Unlock()
	ids := make([]string, 0, len(p.requests))
	for id := range p.requests {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]Decision, 0, len(ids))
	for _, id := range ids {
		out = append(out, p.requests[id])
	}
	return out
}

// sameAsk reports whether two ticket requests ask for the same thing. The expiry
// and advice are left out: a retry later in time or with other advice is a retry.
func (a TicketRequest) sameAsk(b TicketRequest) bool {
	return a.RequestID == b.RequestID && a.ProctorID == b.ProctorID && a.ConnectionID == b.ConnectionID &&
		a.GrantID == b.GrantID && a.CortexID == b.CortexID && a.StemID == b.StemID &&
		a.Resource == b.Resource && a.Action == b.Action &&
		a.MaxSpendNRN == b.MaxSpendNRN && a.MaxUses == b.MaxUses
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// String names a Proctor for logs.
func (p *Proctor) String() string { return fmt.Sprintf("proctor(%s/%s)", p.id, p.connectionID) }
