package computeruse

import (
	"errors"
	"time"
)

// LocalActor is the requester name recorded for decisions made at the computer
// (tray, hotkey, local UI). It is never a relay identity.
const LocalActor = "local"

// ActiveSessions reports how many control sessions are open. A session opens
// when a verified, granted action first runs and closes on Stop or RevokeAll.
// The on-computer indicator is shown while this is above zero.
func (e *Core) ActiveSessions() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.sessions)
}

// Surface is the on-computer control surface: indicator state, Stop, Revoke and
// Enable. Only the local UI calls it. Nothing here is reachable from the relay.
type Surface struct {
	core  *Core
	audit AuditSink
	clock func() time.Time
}

// State is what the indicator shows.
type State struct {
	Controlled bool // at least one session is open and local off is not set
	Sessions   int
	LocalOff   bool
}

// NewSurface wraps core for the local UI. A nil audit discards events.
func NewSurface(core *Core, audit AuditSink) (*Surface, error) {
	if core == nil {
		return nil, errors.New("computeruse: surface needs a core")
	}
	if audit == nil {
		audit = NopAudit{}
	}
	return &Surface{core: core, audit: audit, clock: time.Now}, nil
}

// State reads the current indicator state. The UI polls it.
func (s *Surface) State() State {
	n := s.core.ActiveSessions()
	off := s.core.LocalOff()
	return State{Controlled: n > 0 && !off, Sessions: n, LocalOff: off}
}

// Stop ends every open session at once and cancels running actions. It is not a
// lock: the Controller may open a new session with its next signed request.
func (s *Surface) Stop() {
	s.core.RevokeAll()
	s.audit.Record(Event{Time: s.clock(), Kind: EventStop, Requester: LocalActor, Reason: "local stop"})
}

// Revoke sets local off. It ends every session and holds until Enable is called
// at this computer. The Controller cannot clear it. Re-pairing after a revoke is
// a separate step and is not done here.
func (s *Surface) Revoke() {
	s.core.SetLocalOff(true) // audits local_off and ends sessions
}

// Enable clears local off. Local only. A new signed grant is still required
// before any action runs.
func (s *Surface) Enable() {
	s.core.SetLocalOff(false) // audits local_on
}

// RevokePairing ends control for one pairing at this computer. Local only: the
// desktop calls it when the host pairing is dropped or revoked (T-1014). The
// error is non-nil when the revoke could not be persisted (T-1029); the revoke
// still holds for this run.
func (s *Surface) RevokePairing(pairingID string) error {
	return s.core.RevokePairing(pairingID)
}

// AuditPath returns the real audit log path when the sink is a FileAudit, else
// "" (no file; the viewer shows an empty log). Adapter for the audit viewer.
func (s *Surface) AuditPath() string {
	if p, ok := s.audit.(interface{ Path() string }); ok {
		return p.Path()
	}
	return ""
}
