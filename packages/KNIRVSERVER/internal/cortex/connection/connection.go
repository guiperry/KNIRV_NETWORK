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
// Naming follows Q389: new identifiers and JSON keys use stem_*. No dve_*
// identifier is renamed or removed here.
package connection

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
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
)

// GrantRef holds the fields of a verified grant that a Connection depends on.
type GrantRef struct {
	GrantID        string
	CortexID       string
	StemID         string
	ExpiresAtUnix  uint64
	SpendingCapNRN *uint64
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

// ProctorAssignment is the Proctor row for one Connection. It is keyed by
// connection ID, not by Stem or DVE ID.
type ProctorAssignment struct {
	ConnectionID   string `json:"connection_id"`
	ProctorID      string `json:"proctor_id"`
	ServerID       string `json:"server_id"`
	AssignedAtUnix int64  `json:"assigned_at"`
	ReleasedAtUnix int64  `json:"released_at,omitempty"`
}

// Connection is one Cortex bound to one Stem under one grant.
type Connection struct {
	ConnectionID       string            `json:"connection_id"`
	CortexID           string            `json:"cortex_id"`
	StemID             string            `json:"stem_id"`
	GrantID            string            `json:"grant_id"`
	GrantExpiresAtUnix uint64            `json:"grant_expires_at"`
	SpendingCapNRN     *uint64           `json:"spending_cap_nrn,omitempty"`
	Status             string            `json:"status"`
	BoundAtUnix        int64             `json:"bound_at"`
	DisconnectedAtUnix int64             `json:"disconnected_at,omitempty"`
	AllowanceReleased  bool              `json:"allowance_released"`
	Proctor            ProctorAssignment `json:"proctor"`
}

// BindRequest asks to bind a Cortex to a Stem under the presented grant.
type BindRequest struct {
	CortexID string
	StemID   string
	Grant    []byte
}

// Service is the in-memory connection table of one KNIRVSERVER. A restart
// empties it, so every earlier Connection is then unknown and refused.
type Service struct {
	mu       sync.Mutex
	serverID string
	verifier GrantVerifier
	releaser AllowanceReleaser
	newID    func() (string, error)

	byID    map[string]*Connection
	byGrant map[string]string // grant ID -> connection ID, kept after disconnect
	byPair  map[string]string // cortex+stem -> active connection ID
}

// NewService builds the service. serverID names this KNIRVSERVER in each
// Proctor assignment. releaser may be nil when no ledger hold is wired yet.
func NewService(serverID string, verifier GrantVerifier, releaser AllowanceReleaser) (*Service, error) {
	if serverID == "" {
		return nil, ErrNoServerID
	}
	if verifier == nil {
		return nil, ErrNoVerifier
	}
	return &Service{
		serverID: serverID,
		verifier: verifier,
		releaser: releaser,
		newID:    randomConnectionID,
		byID:     make(map[string]*Connection),
		byGrant:  make(map[string]string),
		byPair:   make(map[string]string),
	}, nil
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
	ref, err := s.verifier.VerifyGrant(req.Grant, now)
	if err != nil {
		return Connection{}, fmt.Errorf("%w: %v", ErrGrantRejected, err)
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
	if _, used := s.byGrant[ref.GrantID]; used {
		return Connection{}, ErrGrantAlreadyBound
	}
	pair := pairKey(ref.CortexID, ref.StemID)
	if _, bound := s.byPair[pair]; bound {
		return Connection{}, ErrPairAlreadyBound
	}
	id, err := s.newID()
	if err != nil {
		return Connection{}, err
	}
	if _, clash := s.byID[id]; clash || id == "" {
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
	s.byID[id] = c
	s.byGrant[ref.GrantID] = id
	s.byPair[pair] = id
	return clone(c), nil
}

// Authorize gates each request a Stem makes on a Connection. It refuses an
// unknown Connection, a different Stem, a disconnected Connection and an
// expired grant.
func (s *Service) Authorize(connectionID, stemID string, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.byID[connectionID]
	if !ok {
		return ErrUnknownConnection
	}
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
	c, ok := s.byID[connectionID]
	if !ok {
		s.mu.Unlock()
		return ErrUnknownConnection
	}
	if c.Status == StatusActive {
		c.Status = StatusDisconnected
		c.DisconnectedAtUnix = now.Unix()
		c.Proctor.ReleasedAtUnix = now.Unix()
		delete(s.byPair, pairKey(c.CortexID, c.StemID))
	}
	release := s.releaser != nil && !c.AllowanceReleased
	s.mu.Unlock()

	if !release {
		return nil
	}
	if err := s.releaser.ReleaseAllowance(connectionID); err != nil {
		return fmt.Errorf("connection: %s is disconnected but its allowance was not released: %w", connectionID, err)
	}
	s.mu.Lock()
	c.AllowanceReleased = true
	s.mu.Unlock()
	return nil
}

// Get returns a copy of a Connection.
func (s *Service) Get(connectionID string) (Connection, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.byID[connectionID]
	if !ok {
		return Connection{}, false
	}
	return clone(c), true
}

// ProctorFor returns the Proctor assigned to an active Connection.
func (s *Service) ProctorFor(connectionID string) (ProctorAssignment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.byID[connectionID]
	if !ok {
		return ProctorAssignment{}, ErrUnknownConnection
	}
	if c.Status != StatusActive {
		return ProctorAssignment{}, ErrDisconnected
	}
	return c.Proctor, nil
}
