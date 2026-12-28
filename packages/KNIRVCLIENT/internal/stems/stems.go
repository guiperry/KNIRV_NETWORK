// Package stems is the client's local Stem registry and lifecycle (spec C8.7).
//
// A local Stem runs as one process, started through internal/services. It
// starts only while it holds a valid grant signed by the Controller. The client
// verifies grants and never signs one. Stop needs no grant and works while local
// off is set.
package stems

import (
	"errors"
	"fmt"
	"regexp"
	"time"
)

// State is the lifecycle state of one Stem.
type State string

const (
	StateAwaitingGrant State = "awaiting_grant"
	StateStopped       State = "stopped"
	StateRunning       State = "running"
	StateFailed        State = "failed"
	StateDeleted       State = "deleted" // reserved: no code path sets it; Delete removes the record
)

// GrantStatus says whether a Stem holds a usable Controller grant.
type GrantStatus string

const (
	GrantNone    GrantStatus = "none"
	GrantValid   GrantStatus = "valid"
	GrantExpired GrantStatus = "expired"
)

// Hands sources. OQ-347 ruling C: configurable per Stem, default local.
const (
	HandsLocal = "local"
	HandsCloud = "cloud"
)

// ProofLabel is written on every local Stem proof record (pivot 5.1).
const ProofLabel = "self-attested"

// ErrRefused wraps every refusal so callers can test for it.
var ErrRefused = errors.New("stems: refused")

// ErrNotFound is returned for an unknown Stem id.
var ErrNotFound = errors.New("stems: not found")

var idPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// ValidID reports whether id is safe as a directory name and a service name.
func ValidID(id string) bool { return idPattern.MatchString(id) }

func refuse(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrRefused, fmt.Sprintf(format, args...))
}

// Record is one local Stem, stored as stems/<id>/stem.json.
type Record struct {
	ID             string      `json:"id"`
	Name           string      `json:"name"`
	CortexID       string      `json:"cortex_id"`
	GrantID        string      `json:"grant_id,omitempty"`
	GrantStatus    GrantStatus `json:"grant_status"`
	GrantNonce     string      `json:"grant_nonce,omitempty"`
	GrantIssued    time.Time   `json:"grant_issued_at,omitempty"`
	GrantExpires   time.Time   `json:"grant_expires_at,omitempty"`
	Scope          string      `json:"scope,omitempty"`
	State          State       `json:"state"`
	HandsSource    string      `json:"hands_source"`
	ModelOrAdapter string      `json:"model_or_adapter,omitempty"`
	AutoStart      bool        `json:"autostart"`
	CreatedAt      time.Time   `json:"created_at"`
	LastActiveAt   time.Time   `json:"last_active_at"`
	ProofLabel     string      `json:"proof_label"`
}

// Grant is the verified content of a Controller-signed grant. Only a Verifier
// produces one.
type Grant struct {
	ID        string
	StemID    string
	CortexID  string
	Scope     string
	Nonce     string
	IssuedAt  time.Time
	ExpiresAt time.Time // zero means no expiry
}

// scopeOf is the canonical scope: the fields a grant covers. Name, autostart
// and resource limits are outside it and need no new signature.
func scopeOf(hands, model string) string {
	return "hands=" + hands + ";model=" + model
}
