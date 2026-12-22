package stemrelease

import (
	"errors"
	"fmt"
	"time"
)

var (
	ErrNotConfigured     = errors.New("stemrelease: engine is missing a verifier, value source, log or store")
	ErrUnknownTrustLevel = errors.New("stemrelease: unknown trust level")
	ErrNoGrant           = errors.New("stemrelease: no grant named")
	ErrGrantInvalid      = errors.New("stemrelease: grant failed owner verification")
	ErrGrantExpired      = errors.New("stemrelease: grant expired or has no expiry")
	ErrGrantStem         = errors.New("stemrelease: grant is for another Stem")
	ErrGrantCortex       = errors.New("stemrelease: grant names no Cortex")
	ErrValueNotGranted   = errors.New("stemrelease: value is not in the grant")
	ErrValueSource       = errors.New("stemrelease: the Cortex could not release the value")
	ErrTrustLevel        = errors.New("stemrelease: trust level below what the value needs")
	ErrOfflineUnreleased = errors.New("stemrelease: owner offline and the value was never released")
	ErrLogFailed         = errors.New("stemrelease: owner log write failed; nothing released")
)

// Outcome names the logged decision.
const (
	OutcomeReleased = "released"
	OutcomeServed   = "served_offline"
	OutcomeRefused  = "refused"
)

// Grant is the Stem-side view of an owner-signed grant, built only from a record that
// the caller has verified.
type Grant struct {
	GrantID   string
	StemID    string
	CortexID  string
	Values    []string // the named values this grant covers
	ExpiresAt time.Time
}

// Principal is who asks. Level comes from the KNIRV-run registry, never from the Stem.
type Principal struct {
	StemID string
	Level  TrustLevel
}

// Request asks for one named value.
type Request struct {
	Grant       Grant
	Principal   Principal
	ValueName   string
	OwnerOnline bool
}

// ValueSource is the single seam to the Cortex unlock. It returns the plaintext of one
// named value and the minimum trust level that value needs. The minimum is per value.
// An invalid minimum (zero, or any value outside the four levels) defaults to Owner,
// so a source that does not state a level fails closed. The current EncryptedCortexFile
// layout is assumed behind it (T-567 SUP ruling); U1 swaps the implementation.
type ValueSource interface {
	ReadValue(cortexID, name string) (value []byte, minLevel TrustLevel, err error)
}

// effectiveMinLevel returns the level a value really needs. An unset or invalid level
// means Owner (fail closed, T-702 ruling 1).
func effectiveMinLevel(min TrustLevel) TrustLevel {
	if !min.Valid() {
		return Owner
	}
	return min
}

// LogEntry is one line of the owner's release log. Every decision is recorded.
type LogEntry struct {
	At        time.Time
	GrantID   string
	StemID    string
	CortexID  string
	ValueName string
	Outcome   string
	Reason    string // error text when refused, empty otherwise
}

// ReleaseLog is the owner's log. A failed Append blocks the release (fail closed).
type ReleaseLog interface {
	Append(e LogEntry) error
}

// Released is a value already handed to a Stem, kept so an offline Stem can use it.
// MinLevel is re-checked offline, so a level that drops is honoured.
type Released struct {
	Value    []byte
	MinLevel TrustLevel
}

// ReleaseStore remembers values already released per (Stem, Cortex, name).
type ReleaseStore interface {
	Get(stemID, cortexID, name string) (Released, bool)
	Put(stemID, cortexID, name string, r Released)
}

// Engine releases named values under a grant. Verify is the owner-signature check
// (stemgrant.VerifyStoredGrant adapter); it is required.
type Engine struct {
	Verify func(Grant) error
	Source ValueSource
	Log    ReleaseLog
	Store  ReleaseStore
	Now    func() time.Time
}

// Release returns the bytes of exactly req.ValueName, or an error. Every outcome,
// including a refusal, is appended to the log first. A value is stored as released
// only after its log entry is written.
func (e *Engine) Release(req Request) ([]byte, error) {
	if e == nil || e.Verify == nil || e.Source == nil || e.Log == nil || e.Store == nil {
		return nil, ErrNotConfigured
	}
	now := time.Now()
	if e.Now != nil {
		now = e.Now()
	}

	value, minLevel, outcome, err := e.decide(req, now)
	entry := LogEntry{
		At:        now,
		GrantID:   req.Grant.GrantID,
		StemID:    req.Principal.StemID,
		CortexID:  req.Grant.CortexID,
		ValueName: req.ValueName,
		Outcome:   outcome,
	}
	if err != nil {
		entry.Outcome = OutcomeRefused
		entry.Reason = err.Error()
	}
	if logErr := e.Log.Append(entry); logErr != nil {
		return nil, fmt.Errorf("%w: %v", ErrLogFailed, logErr)
	}
	if err != nil {
		return nil, err
	}
	if outcome == OutcomeReleased {
		e.Store.Put(req.Principal.StemID, req.Grant.CortexID, req.ValueName, Released{Value: value, MinLevel: minLevel})
	}
	return value, nil
}

// decide makes the decision with no side effects. It returns the outcome that the
// caller logs and, for a fresh release, stores.
func (e *Engine) decide(req Request, now time.Time) (value []byte, minLevel TrustLevel, outcome string, err error) {
	g := req.Grant
	p := req.Principal

	if g.GrantID == "" {
		return nil, 0, "", ErrNoGrant
	}
	if err := e.Verify(g); err != nil {
		return nil, 0, "", fmt.Errorf("%w: %v", ErrGrantInvalid, err)
	}
	if g.ExpiresAt.IsZero() || !now.Before(g.ExpiresAt) {
		return nil, 0, "", ErrGrantExpired
	}
	if g.StemID == "" || g.StemID != p.StemID {
		return nil, 0, "", ErrGrantStem
	}
	if g.CortexID == "" {
		return nil, 0, "", ErrGrantCortex
	}
	if !granted(g.Values, req.ValueName) {
		return nil, 0, "", ErrValueNotGranted
	}

	if !req.OwnerOnline {
		r, ok := e.Store.Get(p.StemID, g.CortexID, req.ValueName)
		if !ok {
			return nil, 0, "", ErrOfflineUnreleased
		}
		if !p.Level.Meets(r.MinLevel) {
			return nil, 0, "", ErrTrustLevel
		}
		return r.Value, r.MinLevel, OutcomeServed, nil
	}

	v, min, rerr := e.Source.ReadValue(g.CortexID, req.ValueName)
	if rerr != nil {
		return nil, 0, "", fmt.Errorf("%w: %v", ErrValueSource, rerr)
	}
	min = effectiveMinLevel(min)
	if !p.Level.Meets(min) {
		return nil, 0, "", ErrTrustLevel
	}
	return v, min, OutcomeReleased, nil
}

func granted(values []string, name string) bool {
	if name == "" {
		return false
	}
	for _, v := range values {
		if v == name {
			return true
		}
	}
	return false
}
