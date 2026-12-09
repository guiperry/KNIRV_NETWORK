// Package rental implements the persisted rental store (Q409).
//
// The rental store used to live only in memory, so after an Oracle restart the
// first rental could not be cancelled and its hold could be reused. This package
// persists rental records to disk as a single JSON snapshot, atomically replaced
// on every mutation, so the store survives a restart.
//
// Hold-reuse safety is enforced at the rental layer: a hold id may back at most
// one rental for its whole life, not just while the rental is active. Once a
// rental is created against a hold, that hold is bound for good; a second rental
// against the same hold (whether the first is still active or was cancelled) is
// rejected. Cancelling a rental is idempotent, so the bound hold is released
// exactly once and never re-consumed.
//
// A rental may also be linked to one spend hold (Q450): SpendHoldID names the
// token spend hold (token/spendhold.go) opened for the rental. The link is part
// of the persisted record, so it survives a restart. End uses it: ending a rental
// returns the deposit and closes that spend hold.
package rental

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Status is the lifecycle state of a rental.
type Status string

const (
	// StatusActive means the rental is in force and its hold is bound.
	StatusActive Status = "active"
	// StatusCancelled means the rental was cancelled and its hold released.
	StatusCancelled Status = "cancelled"
	// StatusEnded means the rental was ended through End: its deposit was
	// returned and its spend hold, if any, was closed on the token.
	StatusEnded Status = "ended"
)

// Rental is one persisted rental record.
type Rental struct {
	ID     string `json:"id"`
	HoldID string `json:"hold_id"`
	// SpendHoldID is the id of the token spend hold linked to this rental, or
	// empty when the rental has none. End closes it together with the deposit.
	SpendHoldID string `json:"spend_hold_id,omitempty"`
	Operator    string `json:"operator"`
	CreatedAt   int64  `json:"created_at"`
	Status      Status `json:"status"`
	ReleasedAt  int64  `json:"released_at"`
}

// Errors returned by the store.
var (
	// ErrRentalExists means a rental with the same id is already recorded.
	ErrRentalExists = errors.New("rental: id already exists")
	// ErrUnknownRental means no rental with the given id is recorded.
	ErrUnknownRental = errors.New("rental: unknown rental id")
	// ErrHoldInUse means the hold has already backed a rental (active or
	// cancelled) and cannot back a second one (the Q409 reuse gap).
	ErrHoldInUse = errors.New("rental: hold already used by a rental")
	// ErrAlreadyCancelled means the rental was already cancelled.
	ErrAlreadyCancelled = errors.New("rental: rental already cancelled")
)

// Store is a persisted rental store. All mutations are serialized and flushed to
// disk atomically before returning, so a crash never leaves a torn snapshot.
type Store struct {
	mu        sync.Mutex
	path      string
	rentals   map[string]*Rental
	byHold    map[string]string // holdID -> active rental id
	usedHolds map[string]bool   // holdID -> ever bound to a rental
}

// snapshot is the on-disk JSON document.
type snapshot struct {
	Rentals []*Rental `json:"rentals"`
}

// Open loads the rental store from path, creating an empty store (and the file)
// when the path does not exist yet.
func Open(path string) (*Store, error) {
	s := &Store{
		path:      path,
		rentals:   make(map[string]*Rental),
		byHold:    make(map[string]string),
		usedHolds: make(map[string]bool),
	}
	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) load() error {
	data, err := os.ReadFile(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if len(data) == 0 {
		return nil
	}
	var snap snapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return err
	}
	for _, r := range snap.Rentals {
		s.rentals[r.ID] = r
		s.usedHolds[r.HoldID] = true
		if r.SpendHoldID != "" {
			s.usedHolds[r.SpendHoldID] = true
		}
		if r.Status == StatusActive {
			s.byHold[r.HoldID] = r.ID
		}
	}
	return nil
}

// Create records a new active rental binding holdID to rental id. It rejects a
// duplicate id and rejects reusing a hold that has ever backed a rental, so a
// hold cannot back two rentals (the Q409 reuse gap), even after the first
// rental was cancelled.
func (s *Store) Create(id, holdID, operator string, now time.Time) error {
	return s.CreateWithSpendHold(id, holdID, "", operator, now)
}

// CreateWithSpendHold is Create for a rental that also has a spend hold. It
// records spendHoldID on the rental, which is the link End follows to close the
// spend hold. A spend hold may be linked to at most one rental for its whole
// life, like the deposit hold, and it cannot be the deposit hold itself. An empty
// spendHoldID records a rental without a spend hold.
func (s *Store) CreateWithSpendHold(id, holdID, spendHoldID, operator string, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.rentals[id]; ok {
		return ErrRentalExists
	}
	if s.usedHolds[holdID] {
		return errors.Join(ErrHoldInUse, errors.New("hold "+holdID+" already used"))
	}
	if spendHoldID != "" {
		if spendHoldID == holdID {
			return errors.New("rental: spend hold id must differ from the deposit hold id")
		}
		if s.usedHolds[spendHoldID] {
			return errors.Join(ErrHoldInUse, errors.New("spend hold "+spendHoldID+" already used"))
		}
	}
	r := &Rental{
		ID:          id,
		HoldID:      holdID,
		SpendHoldID: spendHoldID,
		Operator:    operator,
		CreatedAt:   now.Unix(),
		Status:      StatusActive,
	}
	s.rentals[id] = r
	s.byHold[holdID] = id
	s.usedHolds[holdID] = true
	if spendHoldID != "" {
		s.usedHolds[spendHoldID] = true
	}
	if err := s.persistLocked(); err != nil {
		delete(s.rentals, id)
		delete(s.byHold, holdID)
		delete(s.usedHolds, holdID)
		if spendHoldID != "" {
			delete(s.usedHolds, spendHoldID)
		}
		return fmt.Errorf("rental: create %s: save: %w", id, err)
	}
	return nil
}

// Ender is the token-side half of ending a rental. token.NRN implements it:
// EndRental returns the deposit hold to the renter and closes the linked spend
// hold as one atomic, idempotent ledger batch, and collects no payment.
type Ender interface {
	EndRental(holdID, spendHoldID string, now time.Time) error
}

// End ends a rental (Q407): the token returns the deposit and closes the linked
// spend hold, then the rental is recorded as ended. It collects no payment;
// payment settles separately.
//
// Order: the token step runs first and the rental record is updated only after it
// succeeded, so a record never says "ended" for money that is still held.
//   - If the token step fails, nothing moved and the rental stays active. Call End
//     again.
//   - If the token step succeeds but saving the record fails (or the process dies
//     in between), the record is put back to its previous state and End returns
//     the error. Call End again: the token step is then a no-op and only the
//     record is saved.
//
// End is idempotent. It asks the token again on every call, including for a
// rental that is already ended or was cancelled with Cancel, so a release that
// was missed is completed and one that already happened is not repeated.
func (s *Store) End(id string, tok Ender, now time.Time) error {
	if tok == nil {
		return errors.New("rental: end needs a token")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.rentals[id]
	if !ok {
		return ErrUnknownRental
	}
	if err := tok.EndRental(r.HoldID, r.SpendHoldID, now); err != nil {
		return fmt.Errorf("rental: end %s: %w", id, err)
	}
	if r.Status != StatusActive {
		return nil
	}
	r.Status = StatusEnded
	r.ReleasedAt = now.Unix()
	delete(s.byHold, r.HoldID)
	if err := s.persistLocked(); err != nil {
		r.Status = StatusActive
		r.ReleasedAt = 0
		s.byHold[r.HoldID] = id
		return fmt.Errorf("rental: end %s: save: %w", id, err)
	}
	return nil
}

// Cancel marks a rental cancelled and records the single release time. It is
// idempotent: a second cancel is a no-op and returns nil, so the bound hold is
// released exactly once and never re-consumed after a restart. The hold stays
// marked used, so it can never back a second rental.
//
// An ended rental is terminal: Cancel on it is a no-op and returns nil, so a
// late cancel cannot overwrite the truthful end status or its release time.
func (s *Store) Cancel(id string, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.rentals[id]
	if !ok {
		return ErrUnknownRental
	}
	if r.Status == StatusCancelled || r.Status == StatusEnded {
		return nil
	}
	prevStatus := r.Status
	prevReleasedAt := r.ReleasedAt
	prevByHoldID, hadByHold := s.byHold[r.HoldID]
	r.Status = StatusCancelled
	r.ReleasedAt = now.Unix()
	delete(s.byHold, r.HoldID)
	if err := s.persistLocked(); err != nil {
		r.Status = prevStatus
		r.ReleasedAt = prevReleasedAt
		if hadByHold {
			s.byHold[r.HoldID] = prevByHoldID
		}
		return fmt.Errorf("rental: cancel %s: save: %w", id, err)
	}
	return nil
}

// Get returns a copy of the recorded rental.
func (s *Store) Get(id string) (*Rental, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.rentals[id]
	if !ok {
		return nil, ErrUnknownRental
	}
	cp := *r
	return &cp, nil
}

// HoldInUse reports whether holdID is bound to an active rental.
func (s *Store) HoldInUse(holdID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.byHold[holdID]
	return ok
}

// HoldUsed reports whether holdID has ever backed a rental (active or
// cancelled). A used hold must never back a second rental.
func (s *Store) HoldUsed(holdID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.usedHolds[holdID]
}

// The seams below keep the durable write path testable: a test can make the
// pre-rename flush fail or record the order of the steps without a real power
// loss. Production always uses the real os functions.
var (
	fsyncFileFn = func(f *os.File) error { return f.Sync() }
	openDirFn   = func(dir string) (*os.File, error) { return os.Open(dir) }
	fsyncDirFn  = func(d *os.File) error { return d.Sync() }
	renameFn    = os.Rename
)

// persistLocked flushes the snapshot atomically and durably. Callers hold s.mu.
//
// The bytes go to s.path+".tmp"; the temp file is fsynced, the directory is
// fsynced, and only then is the temp file renamed over s.path. Every failure
// happens before the rename, so on error the previous snapshot is still the file
// at s.path and the callers' rollbacks keep memory equal to disk.
func (s *Store) persistLocked() error {
	snap := snapshot{Rentals: make([]*Rental, 0, len(s.rentals))}
	for _, r := range s.rentals {
		cp := *r
		snap.Rentals = append(snap.Rentals, &cp)
	}
	data, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	closed := false
	committed := false
	defer func() {
		if !closed {
			f.Close()
		}
		if !committed {
			os.Remove(tmp)
		}
	}()
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := fsyncFileFn(f); err != nil {
		return fmt.Errorf("rental: fsync snapshot: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("rental: close snapshot: %w", err)
	}
	closed = true
	d, err := openDirFn(dir)
	if err != nil {
		return fmt.Errorf("rental: open snapshot dir: %w", err)
	}
	if err := fsyncDirFn(d); err != nil {
		d.Close()
		return fmt.Errorf("rental: fsync snapshot dir: %w", err)
	}
	if err := d.Close(); err != nil {
		return fmt.Errorf("rental: close snapshot dir: %w", err)
	}
	if err := renameFn(tmp, s.path); err != nil {
		return fmt.Errorf("rental: rename snapshot: %w", err)
	}
	committed = true
	return nil
}
