package dht

// M5 epoch gate (DIRECT_M5Dht, scratch). A ticket carries the root epoch it was
// signed under. Once a newer epoch is promoted, tickets from an older epoch are
// rejected. The gate never moves backwards.
//
// Scope note: the repository has no ticket type yet. Ticket here is the minimal
// shape the epoch rule needs. Signing and binding to the resource are not part of
// this scratch patch.

import (
	"errors"
	"sync"
	"time"
)

var (
	ErrStaleEpoch    = errors.New("ticket epoch is older than the promoted epoch")
	ErrTicketExpired = errors.New("ticket expired")
)

// Ticket is the minimal ticket shape carrying the root epoch.
type Ticket struct {
	ID          string
	ResourceURI string
	RootEpoch   uint64
	ExpiresAt   time.Time
}

// EpochGate tracks the highest promoted root epoch this gateway has learned of.
//
// TODO(T-826): no production caller. The gateway has no DHT ticket type and no
// DHT ticket check, so nothing calls Accept or reads Promoted. The live epoch
// floor is raised through tunnel ResourceTicketGate.SetMinRootEpoch
// (tunnel/gate_wiring.go). Keep this type until a DHT ticket type exists, then
// mount Accept on that path and pass Promote as a raiser.
type EpochGate struct {
	mu       sync.Mutex
	promoted uint64
}

// Promote records a newly learned epoch. Epochs never decrease: a lower or equal
// value is ignored and Promote reports false.
func (g *EpochGate) Promote(epoch uint64) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if epoch <= g.promoted {
		return false
	}
	g.promoted = epoch
	return true
}

// Promoted returns the current promoted epoch.
func (g *EpochGate) Promoted() uint64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.promoted
}

// Accept rejects an expired ticket, or one whose root epoch is older than the
// promoted epoch. A ticket at the promoted epoch is accepted.
func (g *EpochGate) Accept(t Ticket, now time.Time) error {
	if !now.Before(t.ExpiresAt) {
		return ErrTicketExpired
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if t.RootEpoch < g.promoted {
		return ErrStaleEpoch
	}
	return nil
}
