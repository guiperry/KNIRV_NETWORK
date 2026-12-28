package computeruse

import (
	"fmt"
	"time"

	"knirv-installer/internal/hostallowlist"
)

// Mode is the grant mode carried by a Controller-signed grant.
type Mode string

const (
	// ModeNone denies every action. It is also the zero value.
	ModeNone Mode = "none"
	// ModeRestricted permits only (app, action) pairs in the host allow-list.
	ModeRestricted Mode = "restricted"
	// ModeFull permits every action of a verified, unexpired grant. No prompts.
	ModeFull Mode = "full"
)

// Grant is the verified content of a Controller-signed grant. The Core
// never builds one itself: it is produced only by a Verifier.
type Grant struct {
	Mode      Mode
	PairingID string
	Issuer    string
	Nonce     string
	ExpiresAt time.Time
}

// Authorize decides whether grant allows action at time now. Errors name the
// reason; they never echo request payloads.
func Authorize(g Grant, a Action, policy *hostallowlist.Policy, now time.Time) error {
	if g.Mode == ModeNone || g.Mode == "" {
		return fmt.Errorf("%w: grant mode none", ErrRefused)
	}
	if g.Mode != ModeFull && g.Mode != ModeRestricted {
		return fmt.Errorf("%w: unknown grant mode", ErrRefused)
	}
	if g.ExpiresAt.IsZero() || !now.Before(g.ExpiresAt) {
		return fmt.Errorf("%w: grant expired", ErrRefused)
	}
	if a.ExpiresAt.IsZero() || !now.Before(a.ExpiresAt) {
		return fmt.Errorf("%w: action expired", ErrRefused)
	}
	if g.Mode == ModeRestricted {
		if err := policy.Permit(a.App, a.Action); err != nil {
			return fmt.Errorf("%w: %v", ErrRefused, err)
		}
	}
	return nil
}
