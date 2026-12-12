// Package wiring holds the library pieces that join the Connection store
// (internal/cortex/connection), the Proctor (internal/proctor) and the stem-grant
// verifier (KNIRVINFERENCER/stemgrant) (Q508 W1/W2). It is LIBRARY ONLY: nothing
// here mounts a route, starts a goroutine, reads the environment or touches a key.
// The pinned owner public key and the chain id are passed in by the caller (the
// later mount unit reads them from the owner's config); no key is generated or
// stored here.
package wiring

import (
	"errors"
	"fmt"
	"time"
)

// Built-in defaults (Q508): the most uses and the longest life a ticket request may
// ask for. A caller's config may set other values; zero means "use the default".
const (
	DefaultMaxUses   uint32        = 10
	DefaultTicketTTL time.Duration = 15 * time.Minute
)

var (
	ErrNoChainID   = errors.New("wiring: a chain id is required (the configured chain id)")
	ErrNoOwnerKey  = errors.New("wiring: a pinned owner grant-signing public key is required")
	ErrBadLimit    = errors.New("wiring: ticket ttl must not be negative")
	ErrOverMaxUses = errors.New("wiring: requested max uses is above the configured limit")
	ErrOverTTL     = errors.New("wiring: requested ticket ttl is above the configured limit")
)

// Config is what the wiring needs from the owner's configuration.
type Config struct {
	// ChainID is the chain id the owner's grants are signed for: the server's
	// configured chain id (there is no other default).
	ChainID string
	// OwnerPubKey is the pinned owner grant-signing public key, exactly as it
	// appears in the grant's signature.
	OwnerPubKey []byte
	// MaxUses and TicketTTL cap what a ticket request may ask for; zero selects
	// DefaultMaxUses and DefaultTicketTTL.
	MaxUses   uint32
	TicketTTL time.Duration
}

// Resolve returns c with the defaults filled in, or an error: it never invents a
// chain id or an owner key, and a grant cannot verify without both.
func (c Config) Resolve() (Config, error) {
	if c.ChainID == "" {
		return Config{}, ErrNoChainID
	}
	if len(c.OwnerPubKey) == 0 {
		return Config{}, ErrNoOwnerKey
	}
	if c.TicketTTL < 0 {
		return Config{}, ErrBadLimit
	}
	out := c
	out.OwnerPubKey = append([]byte(nil), c.OwnerPubKey...)
	if out.MaxUses == 0 {
		out.MaxUses = DefaultMaxUses
	}
	if out.TicketTTL == 0 {
		out.TicketTTL = DefaultTicketTTL
	}
	return out, nil
}

// Limits are the ticket-request caps.
type Limits struct {
	MaxUses uint32
	TTL     time.Duration
}

// Limits returns the resolved caps.
func (c Config) Limits() (Limits, error) {
	r, err := c.Resolve()
	if err != nil {
		return Limits{}, err
	}
	return Limits{MaxUses: r.MaxUses, TTL: r.TicketTTL}, nil
}

// Check refuses a request above a cap. It refuses; it never clamps. (A zero or
// negative value is the Proctor's own bad-request error, not this check's.)
func (l Limits) Check(maxUses uint32, ttl time.Duration) error {
	if maxUses > l.MaxUses {
		return fmt.Errorf("%w (%d > %d)", ErrOverMaxUses, maxUses, l.MaxUses)
	}
	if ttl > l.TTL {
		return fmt.Errorf("%w (%s > %s)", ErrOverTTL, ttl, l.TTL)
	}
	return nil
}
