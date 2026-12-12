// Package connection binds one Cortex to one Stem under one grant (a
// Connection, artificial_identity_pivot.md §2) and assigns a Proctor to each
// Connection (§6.2, P-5, D-17 amendment): KNIRVSERVER owns the lifecycle, and a
// Proctor owns only its own Connection. One Stem used by two Cortexes therefore
// gets two Connections and two Proctors.
//
// The package does not choose a grant encoding. The caller supplies a
// GrantVerifier that checks the owner signature and returns the grant's signed
// fields; without one the service cannot be built (fail closed).
//
// M2-2a: the Connection table lives in a Store (store.go). The default is
// in-memory; FileStore (store_durable.go) survives a restart, so a grant still
// binds once and a pair still holds one active connection afterwards.
//
// Naming follows Q389: new identifiers and JSON keys use stem_*. No dve_*
// identifier is renamed or removed here.
package connection

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"sync"
	"time"
)

// Connection status values.
const (
	StatusActive       = "active"
	StatusDisconnected = "disconnected"
)

var (
	ErrNoVerifier        = errors.New("connection: a grant verifier is required")
	ErrNoServerID        = errors.New("connection: a server id is required")
	ErrBadRequest        = errors.New("connection: cortex_id, stem_id and grant are required")
	ErrGrantRejected     = errors.New("connection: grant rejected by the verifier")
	ErrGrantMismatch     = errors.New("connection: grant does not name this cortex and stem")
	ErrGrantNoExpiry     = errors.New("connection: grant has no expiry")
	ErrGrantExpired      = errors.New("connection: grant expired")
	ErrGrantAlreadyBound = errors.New("connection: grant was already bound to a connection")
	ErrPairAlreadyBound  = errors.New("connection: this cortex and stem already have an active connection")
	ErrUnknownConnection = errors.New("connection: unknown connection")
	ErrStemMismatch      = errors.New("connection: request is not from this connection's stem")
	ErrDisconnected      = errors.New("connection: disconnected")
	ErrBadHoldID         = errors.New("connection: hold id is too long or has control characters")
	ErrBadScope          = errors.New("connection: the verified grant scope has an empty or oversized entry")
	ErrScopeChanged      = errors.New("connection: the presented grant differs from the verified scope of this connection")
	ErrCommittedLower    = errors.New("connection: committed amount can only grow")
	ErrBadCommitted      = errors.New("connection: committed amount is not a non-negative decimal")
	ErrBadRelease        = errors.New("connection: a release needs a valid request id, a positive amount and the expected result")
	ErrReleaseConflict   = errors.New("connection: request already released with a different amount")
	ErrReleaseUnderflow  = errors.New("connection: release would take the committed amount below zero")
	ErrReleaseMismatch   = errors.New("connection: release does not lead to the caller's expected committed amount")
	ErrReleaseLogFull    = errors.New("connection: the release log of this connection is full (fail closed)")
)

// MaxCommitReleases bounds the release log one Connection keeps.
const MaxCommitReleases = 4096

// maxScopeEntries and maxScopeEntryLen bound the verified scope lists a
// Connection carries.
const (
	maxScopeEntries  = 256
	maxScopeEntryLen = 512
)

// maxHoldIDLen bounds the hold id a bind may carry.
const maxHoldIDLen = 256

// GrantRef holds the fields of a verified grant that a Connection depends on.
type GrantRef struct {
	// Resources and Actions are the EXACT lists the verifier found in the signed
	// grant (no wildcards; an empty list allows nothing). Bind stores them with the
	// Connection (Q508 X1) so a later request does not need the grant again.
	Resources []string
	Actions   []string

	GrantID        string
	CortexID       string
	StemID         string
	ExpiresAtUnix  uint64
	SpendingCapNRN *uint64 // WHOLE NRN (1 NRN = 10^18 base units), not base units; nil = no cap
}

// GrantVerifier checks a presented grant (owner signature, encoding, signer)
// and returns its signed fields. It must return an error for any grant it
// cannot fully verify.
type GrantVerifier interface {
	VerifyGrant(presented []byte, now time.Time) (GrantRef, error)
}

// AllowanceReleaser releases a Connection's unused allowance on disconnect
// (§6.2). It must be idempotent: Disconnect may call it again after a failure.
type AllowanceReleaser interface {
	ReleaseAllowance(connectionID string) error
}

// HoldReleaser is an optional extension of AllowanceReleaser. When the releaser
// implements it and the Connection has a HoldID, Disconnect calls ReleaseHold
// (naming the spend hold to close) instead of ReleaseAllowance. It must be
// idempotent too.
type HoldReleaser interface {
	ReleaseHold(connectionID, holdID string) error
}

// ProctorAssignment is the Proctor row for one Connection. It is keyed by
// connection ID, not by Stem or DVE ID.
type ProctorAssignment struct {
	ConnectionID   string `json:"connection_id"`
	ProctorID      string `json:"proctor_id"`
	ServerID       string `json:"server_id"`
	AssignedAtUnix int64  `json:"assigned_at"`
	ReleasedAtUnix int64  `json:"released_at,omitempty"`
}

// Connection is one Cortex bound to one Stem under one grant. HoldID names the
// spend hold that funds it, as given at Bind (empty when none was named); Service
// records it as given and does not ask the ledger whether the hold exists.
type Connection struct {
	ConnectionID       string            `json:"connection_id"`
	CortexID           string            `json:"cortex_id"`
	StemID             string            `json:"stem_id"`
	GrantID            string            `json:"grant_id"`
	GrantExpiresAtUnix uint64            `json:"grant_expires_at"`
	SpendingCapNRN     *uint64           `json:"spending_cap_nrn,omitempty"` // WHOLE NRN, not base units
	Status             string            `json:"status"`
	BoundAtUnix        int64             `json:"bound_at"`
	DisconnectedAtUnix int64             `json:"disconnected_at,omitempty"`
	AllowanceReleased  bool              `json:"allowance_released"`
	HoldID             string            `json:"hold_id,omitempty"`
	Proctor            ProctorAssignment `json:"proctor"`
	// Resources and Actions are the verified scope, persisted at Bind (Q508 X1).
	// GrantHash is the hex SHA-256 of the presented grant bytes that were verified.
	// All three are fixed for the life of the Connection. A row written before this
	// field existed has none of them: it then never matches a presented grant and
	// ScopeFor refuses (fail closed).
	Resources []string `json:"resources,omitempty"`
	Actions   []string `json:"actions,omitempty"`
	GrantHash string   `json:"grant_hash,omitempty"`
	// CommittedBaseUnits is the Proctor's committed spend in BASE UNITS as a decimal
	// string ("" = 0). It only grows (Q508 X5): a restart cannot re-open the cap.
	CommittedBaseUnits string `json:"committed_base_units,omitempty"`
	// CommitReleases is the append-only audit log of committed-spend releases
	// (T-233 S2b): one record per released request id. It is the ONLY way the
	// committed amount may go down: a lower amount must come with exactly one new
	// record whose amount equals the drop (the store enforces this).
	CommitReleases []CommitRelease `json:"commit_releases,omitempty"`
}

// CommitRelease records one release of committed spend: the request it undid,
// which release of that request id it is (Occurrence 1, 2, ...: a request id may
// be asked again after a release and released again), the amount (base units),
// the committed amount before and after, and when.
type CommitRelease struct {
	RequestID       string `json:"request_id"`
	Occurrence      int    `json:"occurrence"`
	AmountBaseUnits string `json:"amount_base_units"`
	BeforeBaseUnits string `json:"before_base_units"`
	AfterBaseUnits  string `json:"after_base_units"`
	ReleasedAtUnix  int64  `json:"released_at"`
}

// BindRequest asks to bind a Cortex to a Stem under the presented grant.
type BindRequest struct {
	CortexID string
	StemID   string
	Grant    []byte
	// HoldID optionally names the spend hold for this Connection. It is stored on
	// the Connection and later handed to a HoldReleaser at Disconnect.
	HoldID string
}

// Service is the connection table of one KNIRVSERVER, kept in a Store. With the
// default MemoryStore a restart empties it, so every earlier Connection is then
// unknown and refused; with a FileStore the table survives a restart. A store
// error is never ignored: the request is refused (fail closed).
type Service struct {
	mu       sync.Mutex
	serverID string
	verifier GrantVerifier
	releaser AllowanceReleaser
	newID    func() (string, error)
	store    Store
}

// NewService builds the service over an in-memory store. serverID names this
// KNIRVSERVER in each Proctor assignment. releaser may be nil when no ledger
// hold is wired yet.
func NewService(serverID string, verifier GrantVerifier, releaser AllowanceReleaser) (*Service, error) {
	return NewServiceWithStore(serverID, verifier, releaser, NewMemoryStore())
}

// NewServiceWithStore builds the service over store (for example a FileStore).
// A nil store is refused.
func NewServiceWithStore(serverID string, verifier GrantVerifier, releaser AllowanceReleaser, store Store) (*Service, error) {
	if serverID == "" {
		return nil, ErrNoServerID
	}
	if verifier == nil {
		return nil, ErrNoVerifier
	}
	if store == nil {
		return nil, ErrNoStore
	}
	return &Service{
		serverID: serverID,
		verifier: verifier,
		releaser: releaser,
		newID:    randomConnectionID,
		store:    store,
	}, nil
}

func storeErr(err error) error {
	if errors.Is(err, ErrStore) || errors.Is(err, ErrCorruptStore) {
		return err
	}
	return fmt.Errorf("%w: %v", ErrStore, err)
}

func validHoldID(h string) bool {
	if len(h) > maxHoldIDLen {
		return false
	}
	for _, r := range h {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func randomConnectionID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("connection: random id: %w", err)
	}
	return "conn-" + hex.EncodeToString(b[:]), nil
}

// ProctorIDFor derives the Proctor ID for a Connection on a server. Distinct
// connection IDs give distinct Proctor IDs.
func ProctorIDFor(serverID, connectionID string) string {
	sum := sha256.Sum256([]byte("knirv.proctor.v1\x00" + serverID + "\x00" + connectionID))
	return "proctor-" + hex.EncodeToString(sum[:16])
}

func pairKey(cortexID, stemID string) string {
	return cortexID + "\x00" + stemID
}

func grantExpired(expiresAtUnix uint64, now time.Time) bool {
	return now.Unix() < 0 || expiresAtUnix <= uint64(now.Unix())
}

func clone(c *Connection) Connection {
	out := *c
	out.Resources = append([]string(nil), c.Resources...)
	out.Actions = append([]string(nil), c.Actions...)
	out.CommitReleases = append([]CommitRelease(nil), c.CommitReleases...)
	if c.SpendingCapNRN != nil {
		capNRN := *c.SpendingCapNRN
		out.SpendingCapNRN = &capNRN
	}
	return out
}

// Bind verifies the grant, creates the Connection and assigns its Proctor.
// A grant binds once, and a Cortex and Stem pair holds at most one active
// Connection.
func (s *Service) Bind(req BindRequest, now time.Time) (Connection, error) {
	if req.CortexID == "" || req.StemID == "" || len(req.Grant) == 0 {
		return Connection{}, ErrBadRequest
	}
	if !validHoldID(req.HoldID) {
		return Connection{}, ErrBadHoldID
	}
	ref, err := s.verifier.VerifyGrant(req.Grant, now)
	if err != nil {
		return Connection{}, fmt.Errorf("%w: %v", ErrGrantRejected, err)
	}
	if !validScope(ref.Resources) || !validScope(ref.Actions) {
		return Connection{}, ErrBadScope
	}
	if ref.GrantID == "" {
		return Connection{}, fmt.Errorf("%w: empty grant id", ErrGrantRejected)
	}
	if ref.CortexID != req.CortexID || ref.StemID != req.StemID {
		return Connection{}, ErrGrantMismatch
	}
	if ref.ExpiresAtUnix == 0 {
		return Connection{}, ErrGrantNoExpiry
	}
	if grantExpired(ref.ExpiresAtUnix, now) {
		return Connection{}, ErrGrantExpired
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if _, used, err := s.store.ByGrant(ref.GrantID); err != nil {
		return Connection{}, storeErr(err)
	} else if used {
		return Connection{}, ErrGrantAlreadyBound
	}
	if _, bound, err := s.store.ByPair(ref.CortexID, ref.StemID); err != nil {
		return Connection{}, storeErr(err)
	} else if bound {
		return Connection{}, ErrPairAlreadyBound
	}
	id, err := s.newID()
	if err != nil {
		return Connection{}, err
	}
	if id == "" {
		return Connection{}, fmt.Errorf("connection: connection id %q is empty or already in use", id)
	}
	if _, clash, err := s.store.Get(id); err != nil {
		return Connection{}, storeErr(err)
	} else if clash {
		return Connection{}, fmt.Errorf("connection: connection id %q is empty or already in use", id)
	}
	c := &Connection{
		ConnectionID:       id,
		CortexID:           ref.CortexID,
		StemID:             ref.StemID,
		GrantID:            ref.GrantID,
		GrantExpiresAtUnix: ref.ExpiresAtUnix,
		Status:             StatusActive,
		BoundAtUnix:        now.Unix(),
		HoldID:             req.HoldID,
		Resources:          append([]string(nil), ref.Resources...),
		Actions:            append([]string(nil), ref.Actions...),
		GrantHash:          grantHash(req.Grant),
		Proctor: ProctorAssignment{
			ConnectionID:   id,
			ProctorID:      ProctorIDFor(s.serverID, id),
			ServerID:       s.serverID,
			AssignedAtUnix: now.Unix(),
		},
	}
	if ref.SpendingCapNRN != nil {
		capNRN := *ref.SpendingCapNRN
		c.SpendingCapNRN = &capNRN
	}
	// The store re-checks the grant and the pair atomically with the write, so the
	// rules hold even if another process shares the store.
	if err := s.store.Put(*c); err != nil {
		if errors.Is(err, ErrGrantAlreadyBound) || errors.Is(err, ErrPairAlreadyBound) {
			return Connection{}, err
		}
		return Connection{}, storeErr(err)
	}
	return clone(c), nil
}

// grantHash is the hex SHA-256 of the presented grant bytes.
func grantHash(presented []byte) string {
	sum := sha256.Sum256(presented)
	return hex.EncodeToString(sum[:])
}

// validScope reports whether a verified scope list is acceptable: bounded, and
// no empty or oversized entry (an empty entry would read as "allow everything"
// to a careless matcher). An empty list is valid and allows nothing.
func validScope(list []string) bool {
	if len(list) > maxScopeEntries {
		return false
	}
	for _, e := range list {
		if e == "" || len(e) > maxScopeEntryLen {
			return false
		}
	}
	return true
}

func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// parseCommitted reads CommittedBaseUnits: "" is zero, otherwise a canonical
// non-negative decimal (digits only, no sign, no leading zero, at most 78 digits).
func parseCommitted(s string) (*big.Int, error) {
	if s == "" {
		return new(big.Int), nil
	}
	if len(s) > 78 || (len(s) > 1 && s[0] == '0') {
		return nil, ErrBadCommitted
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return nil, ErrBadCommitted
		}
	}
	v, ok := new(big.Int).SetString(s, 10)
	if !ok {
		return nil, ErrBadCommitted
	}
	return v, nil
}

// Scope is the verified scope of one Connection.
type Scope struct {
	GrantID   string
	Resources []string
	Actions   []string
}

// ScopeFor returns the verified scope of an active, unexpired Connection (Q508
// X1). With no presented grant, or one whose SHA-256 equals the hash stored at
// Bind, the stored scope is returned and nothing is verified again. Only when the
// presented grant's hash differs is the grant verified again; it must then be the
// same grant (id, cortex, stem, expiry, cap, Resources, Actions) as the one bound,
// otherwise ErrScopeChanged: a different scope needs a new grant and a new
// Connection, never an in-place widening.
func (s *Service) ScopeFor(connectionID string, presented []byte, now time.Time) (Scope, error) {
	s.mu.Lock()
	c, ok, err := s.store.Get(connectionID)
	s.mu.Unlock()
	if err != nil {
		return Scope{}, storeErr(err)
	}
	if !ok {
		return Scope{}, ErrUnknownConnection
	}
	if c.Status != StatusActive {
		return Scope{}, ErrDisconnected
	}
	if grantExpired(c.GrantExpiresAtUnix, now) {
		return Scope{}, ErrGrantExpired
	}
	stored := Scope{GrantID: c.GrantID, Resources: c.Resources, Actions: c.Actions}
	if len(presented) == 0 {
		return stored, nil
	}
	if c.GrantHash != "" && grantHash(presented) == c.GrantHash {
		return stored, nil
	}
	ref, err := s.verifier.VerifyGrant(presented, now)
	if err != nil {
		return Scope{}, fmt.Errorf("%w: %v", ErrGrantRejected, err)
	}
	if ref.GrantID != c.GrantID || ref.CortexID != c.CortexID || ref.StemID != c.StemID ||
		ref.ExpiresAtUnix != c.GrantExpiresAtUnix || !sameCap(ref.SpendingCapNRN, c.SpendingCapNRN) ||
		!sameStrings(ref.Resources, c.Resources) || !sameStrings(ref.Actions, c.Actions) {
		return Scope{}, ErrScopeChanged
	}
	return stored, nil
}

func sameCap(a, b *uint64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// Committed returns the Proctor's committed spend of a Connection in base units.
func (s *Service) Committed(connectionID string) (*big.Int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok, err := s.store.Get(connectionID)
	if err != nil {
		return nil, storeErr(err)
	}
	if !ok {
		return nil, ErrUnknownConnection
	}
	return parseCommitted(c.CommittedBaseUnits)
}

// RaiseCommitted persists the committed spend (base units) of an ACTIVE
// Connection (Q508 X5). It only grows: a lower value is ErrCommittedLower, an equal
// value changes nothing. A write failure is returned and nothing is recorded.
func (s *Service) RaiseCommitted(connectionID string, total *big.Int) error {
	if total == nil || total.Sign() < 0 {
		return ErrBadCommitted
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok, err := s.store.Get(connectionID)
	if err != nil {
		return storeErr(err)
	}
	if !ok {
		return ErrUnknownConnection
	}
	if c.Status != StatusActive {
		return ErrDisconnected
	}
	cur, err := parseCommitted(c.CommittedBaseUnits)
	if err != nil {
		return err
	}
	switch cmp := total.Cmp(cur); {
	case cmp < 0:
		return ErrCommittedLower
	case cmp == 0:
		return nil
	}
	c.CommittedBaseUnits = total.String()
	if err := s.store.Put(c); err != nil {
		return storeErr(err)
	}
	return nil
}

// ReleaseCommitted lowers the committed spend of an ACTIVE Connection by the amount
// of ONE request that never reached the broker (T-233 S2b; the Proctor decides that
// and passes its recorded amount). It is the only lowering write: RaiseCommitted
// stays grow-only. wantAfter is REQUIRED: it is the committed amount the caller (the
// Proctor) holds after the release, so the store and the caller can never diverge.
//
// The release is keyed by requestID and appended to the Connection's release log in
// the same write, so it survives a restart and is the audit record. A request id may
// be released more than once (asked again after a release, then released again):
// each release is a new Occurrence. A call is a REPEAT of the id's latest release,
// and changes nothing (again=true), only when that release is already the current
// state: its after == the current amount == wantAfter. A repeat with another amount
// is ErrReleaseConflict. Otherwise it is a new release and must give exactly
// current - amount == wantAfter (else ErrReleaseMismatch), never below zero. On any
// error nothing is written.
func (s *Service) ReleaseCommitted(connectionID, requestID string, amount, wantAfter *big.Int, now time.Time) (rec CommitRelease, again bool, err error) {
	if requestID == "" || !validHoldID(requestID) || amount == nil || amount.Sign() <= 0 || wantAfter == nil {
		return CommitRelease{}, false, ErrBadRelease
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok, err := s.store.Get(connectionID)
	if err != nil {
		return CommitRelease{}, false, storeErr(err)
	}
	if !ok {
		return CommitRelease{}, false, ErrUnknownConnection
	}
	cur, err := parseCommitted(c.CommittedBaseUnits)
	if err != nil {
		return CommitRelease{}, false, err
	}
	var last *CommitRelease
	n := 0
	for i := range c.CommitReleases {
		if c.CommitReleases[i].RequestID == requestID {
			last = &c.CommitReleases[i]
			n++
		}
	}
	if last != nil && last.AfterBaseUnits == cur.String() && wantAfter.Cmp(cur) == 0 {
		if last.AmountBaseUnits == amount.String() {
			return *last, true, nil
		}
		return CommitRelease{}, false, ErrReleaseConflict
	}
	if c.Status != StatusActive {
		return CommitRelease{}, false, ErrDisconnected
	}
	if len(c.CommitReleases) >= MaxCommitReleases {
		return CommitRelease{}, false, ErrReleaseLogFull
	}
	next := new(big.Int).Sub(cur, amount)
	if next.Sign() < 0 {
		return CommitRelease{}, false, ErrReleaseUnderflow
	}
	if next.Cmp(wantAfter) != 0 {
		return CommitRelease{}, false, ErrReleaseMismatch
	}
	rec = CommitRelease{
		RequestID: requestID, Occurrence: n + 1, AmountBaseUnits: amount.String(),
		BeforeBaseUnits: cur.String(), AfterBaseUnits: next.String(), ReleasedAtUnix: now.Unix(),
	}
	c.CommitReleases = append(c.CommitReleases, rec)
	c.CommittedBaseUnits = next.String()
	if err := s.store.Put(c); err != nil {
		return CommitRelease{}, false, storeErr(err)
	}
	return rec, false, nil
}

// Authorize gates each request a Stem makes on a Connection. It refuses an
// unknown Connection, a different Stem, a disconnected Connection and an
// expired grant.
func (s *Service) Authorize(connectionID, stemID string, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cv, ok, err := s.store.Get(connectionID)
	if err != nil {
		return storeErr(err)
	}
	if !ok {
		return ErrUnknownConnection
	}
	c := &cv
	if c.StemID != stemID {
		return ErrStemMismatch
	}
	if c.Status != StatusActive {
		return ErrDisconnected
	}
	if grantExpired(c.GrantExpiresAtUnix, now) {
		return ErrGrantExpired
	}
	return nil
}

// Disconnect ends a Connection and releases its Proctor, so Authorize refuses
// the Stem from then on. It then releases the unused allowance. A release
// failure is returned but does not undo the disconnect; calling Disconnect
// again retries the release.
func (s *Service) Disconnect(connectionID string, now time.Time) error {
	s.mu.Lock()
	c, ok, err := s.store.Get(connectionID)
	if err != nil {
		s.mu.Unlock()
		return storeErr(err)
	}
	if !ok {
		s.mu.Unlock()
		return ErrUnknownConnection
	}
	if c.Status == StatusActive {
		c.Status = StatusDisconnected
		c.DisconnectedAtUnix = now.Unix()
		c.Proctor.ReleasedAtUnix = now.Unix()
		// Persist first: if the write fails the Connection stays active in the
		// store and the error is returned (fail closed: never claim a disconnect
		// that is not on disk).
		if err := s.store.Put(c); err != nil {
			s.mu.Unlock()
			return storeErr(err)
		}
	}
	release := s.releaser != nil && !c.AllowanceReleased
	holdID := c.HoldID
	s.mu.Unlock()

	if !release {
		return nil
	}
	var relErr error
	if hr, ok := s.releaser.(HoldReleaser); ok && holdID != "" {
		relErr = hr.ReleaseHold(connectionID, holdID)
	} else {
		relErr = s.releaser.ReleaseAllowance(connectionID)
	}
	if relErr != nil {
		return fmt.Errorf("connection: %s is disconnected but its allowance was not released: %w", connectionID, relErr)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok, err := s.store.Get(connectionID)
	if err != nil {
		return storeErr(err)
	}
	if !ok {
		return ErrUnknownConnection
	}
	cur.AllowanceReleased = true
	if err := s.store.Put(cur); err != nil {
		return storeErr(err)
	}
	return nil
}

// Lookup returns a copy of a Connection and tells a missing Connection (found
// false, nil error) from an unreadable store (the error). Get hides the error.
func (s *Service) Lookup(connectionID string) (Connection, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok, err := s.store.Get(connectionID)
	if err != nil {
		return Connection{}, false, storeErr(err)
	}
	return c, ok, nil
}

// Get returns a copy of a Connection.
func (s *Service) Get(connectionID string) (Connection, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok, err := s.store.Get(connectionID)
	if err != nil || !ok {
		// A store error reads as "not found": callers get no Connection (fail closed).
		return Connection{}, false
	}
	return c, true
}

// ProctorFor returns the Proctor assigned to an active Connection.
func (s *Service) ProctorFor(connectionID string) (ProctorAssignment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok, err := s.store.Get(connectionID)
	if err != nil {
		return ProctorAssignment{}, storeErr(err)
	}
	if !ok {
		return ProctorAssignment{}, ErrUnknownConnection
	}
	if c.Status != StatusActive {
		return ProctorAssignment{}, ErrDisconnected
	}
	return c.Proctor, nil
}
