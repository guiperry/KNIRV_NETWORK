package computeruse

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"knirv-installer/internal/hostallowlist"
)

// Verifier checks a raw request: the Controller signature, the pairing, and the
// grant it carries. It returns the decoded action and the verified grant. The
// Core trusts nothing else. The SDK-backed implementation is wired in the
// host package (see host_runtime.go verifyRelay for the pattern).
type Verifier interface {
	VerifyRequest(raw []byte, now time.Time) (Action, Grant, error)
}

// Config holds the Core's collaborators.
type Config struct {
	Verifier Verifier
	Policy   *hostallowlist.Policy // used by restricted grants; nil denies all
	Audit    AuditSink             // nil discards
	Drivers  []Driver
	Clock    func() time.Time // nil uses time.Now
	// Revoked persists revoked pairing ids across restarts (T-1029). Nil keeps
	// them in memory only, which is for tests and embedders with no store.
	Revoked RevokeStore
}

type session struct {
	cancel context.CancelFunc
	ctx    context.Context
}

// Core runs verified, granted actions. One action runs at a time. Stop and
// revoke cancel the running action at once.
type Core struct {
	verifier Verifier
	policy   *hostallowlist.Policy
	audit    AuditSink
	clock    func() time.Time
	drivers  map[string]Driver

	slot chan struct{} // capacity 1: one action at a time

	mu sync.Mutex
	// saveMu serializes snapshot+write of the revoke list (T-1029 rev2) so two
	// revokes cannot reach the store out of order. Taken before mu, never after.
	saveMu   sync.Mutex
	localOff bool
	seen     map[string]time.Time // request_id -> expiry, for replay rejection
	sessions map[string]*session
	// revoked holds pairing ids revoked at this computer (T-1014). A grant that
	// names a revoked pairing is refused. It is loaded from store at start and
	// written back on every revoke (T-1029).
	revoked map[string]bool
	store   RevokeStore
	// loadErr is set when the stored list could not be read at start. saveErr is
	// set when a revoke could not be written; a later successful write clears it.
	// While either is set every grant is refused (fail closed): a revoke the
	// store does not hold would be lost on restart.
	loadErr error
	saveErr error
}

// NewCore validates cfg and returns a Core with no sessions open.
func NewCore(cfg Config) (*Core, error) {
	if cfg.Verifier == nil {
		return nil, errors.New("computeruse: verifier required")
	}
	drivers := make(map[string]Driver, len(cfg.Drivers))
	for _, d := range cfg.Drivers {
		if d == nil || d.App() == "" {
			return nil, errors.New("computeruse: driver needs an app name")
		}
		if _, dup := drivers[d.App()]; dup {
			return nil, fmt.Errorf("computeruse: duplicate driver for app %q", d.App())
		}
		drivers[d.App()] = d
	}
	audit := cfg.Audit
	if audit == nil {
		audit = NopAudit{}
	}
	clock := cfg.Clock
	if clock == nil {
		clock = time.Now
	}
	c := &Core{
		verifier: cfg.Verifier,
		policy:   cfg.Policy,
		audit:    audit,
		clock:    clock,
		drivers:  drivers,
		slot:     make(chan struct{}, 1),
		seen:     make(map[string]time.Time),
		sessions: make(map[string]*session),
		revoked:  make(map[string]bool),
		store:    cfg.Revoked,
	}
	if c.store != nil {
		ids, err := c.store.Load()
		if err != nil {
			// Fail closed: the revoke list is unknown, so refuse all grants and
			// audit the reason now. Stop and revoke still work.
			c.loadErr = err
			c.audit.Record(Event{Time: clock(), Kind: EventRefused, Reason: "revoke list unreadable"})
		}
		for _, id := range ids {
			c.revoked[id] = true
		}
	}
	return c, nil
}

// Handle processes one raw request from the relay. It returns the driver result
// for an action, or an error wrapping ErrRefused. Every decision is audited.
//
// Order: verify signature and pairing; reject expired or replayed requests;
// stop and revoke (always honoured, grant not needed); refuse while local off;
// authorize against the grant; look up the driver; take the action slot; run.
func (e *Core) Handle(raw []byte) (Result, error) {
	now := e.clock()
	a, g, err := e.verifier.VerifyRequest(raw, now)
	if err != nil {
		e.audit.Record(Event{Time: now, Kind: EventRefused, Reason: "verification failed"})
		return Result{}, fmt.Errorf("%w: verification failed", ErrRefused)
	}
	ev := Event{
		Time: now, RequestID: a.RequestID, SessionID: a.SessionID,
		Requester: a.Requester, App: a.App, Action: a.Action, Risk: RiskOf(a.Action),
	}
	if a.RequestID == "" {
		return Result{}, e.refuse(ev, "missing request_id")
	}
	if !now.Before(a.ExpiresAt) {
		return Result{}, e.refuse(ev, "request expired")
	}
	if err := e.markSeen(a.RequestID, a.ExpiresAt, now); err != nil {
		return Result{}, e.refuse(ev, err.Error())
	}

	switch a.Action {
	case "revoke":
		e.RevokeAll()
		ev.Kind = EventRevoke
		e.audit.Record(ev)
		return Result{OK: true}, nil
	case "stop":
		if a.SessionID == "" {
			return Result{}, e.refuse(ev, "stop needs session_id")
		}
		e.Stop(a.SessionID)
		ev.Kind = EventStop
		e.audit.Record(ev)
		return Result{OK: true}, nil
	}

	if e.LocalOff() {
		return Result{}, e.refuse(ev, "local off")
	}
	if err := e.revokeListState(); err != nil {
		return Result{}, e.refuse(ev, err.Error())
	}
	if g.PairingID != "" && e.PairingRevoked(g.PairingID) {
		return Result{}, e.refuse(ev, "pairing revoked")
	}
	if err := Authorize(g, a, e.policy, now); err != nil {
		return Result{}, e.refuse(ev, err.Error())
	}
	drv, ok := e.drivers[a.App]
	if !ok {
		return Result{}, e.refuse(ev, "no driver for app")
	}
	if a.SessionID == "" {
		return Result{}, e.refuse(ev, "missing session_id")
	}
	sctx := e.sessionContext(a.SessionID)

	select {
	case e.slot <- struct{}{}:
	case <-sctx.Done():
		return Result{}, e.refuse(ev, "session stopped")
	}
	defer func() { <-e.slot }()

	if e.LocalOff() { // local off may have been set while waiting
		return Result{}, e.refuse(ev, "local off")
	}
	ev.Kind = EventStart
	e.audit.Record(ev)
	res, err := drv.Perform(sctx, a)
	if err != nil {
		ev.Kind = EventError
		ev.Reason = "driver error"
		e.audit.Record(ev)
		return res, fmt.Errorf("computeruse: %s/%s failed: %w", a.App, a.Action, err)
	}
	ev.Kind = EventDone
	e.audit.Record(ev)
	return res, nil
}

// SetLocalOff is called only by the local UI on the host. No request path
// reaches it, so the Controller cannot turn local off back on. Turning local off
// ends every session at once. Turning it on again is also local-only, and a new
// signed grant is still required before any action runs.
func (e *Core) SetLocalOff(on bool) {
	e.mu.Lock()
	e.localOff = on
	e.mu.Unlock()
	if on {
		e.RevokeAll()
		e.audit.Record(Event{Time: e.clock(), Kind: EventLocalOff})
		return
	}
	e.audit.Record(Event{Time: e.clock(), Kind: EventLocalOn})
}

// LocalOff reports whether the local off lock is set.
func (e *Core) LocalOff() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.localOff
}

// Stop ends one session. Its running action is cancelled. Other sessions are
// untouched. Stopping an unknown session is a no-op.
func (e *Core) Stop(sessionID string) {
	e.mu.Lock()
	s, ok := e.sessions[sessionID]
	delete(e.sessions, sessionID)
	e.mu.Unlock()
	if ok {
		s.cancel()
	}
}

// RevokeAll ends every session and cancels every running action.
func (e *Core) RevokeAll() {
	e.mu.Lock()
	sessions := e.sessions
	e.sessions = make(map[string]*session)
	e.mu.Unlock()
	for _, s := range sessions {
		s.cancel()
	}
}

// RevokePairing marks a pairing revoked at this computer, ends every open
// session and cancels running actions. Grants that name the pairing are refused
// from then on, including after a restart (T-1029). It is called only by local
// code (the desktop UI when the host pairing is dropped). It never grants
// anything. An empty id is a no-op.
//
// The revoke is applied in memory first, so it always holds for this run. It is
// then written to the store. If the write fails, the error is returned and every
// grant is refused until a later revoke writes successfully. If the stored list
// could not be read at start, nothing is written (that would drop the unknown
// entries) and the error is returned.
func (e *Core) RevokePairing(pairingID string) error {
	if pairingID == "" {
		return nil
	}
	e.saveMu.Lock()
	defer e.saveMu.Unlock()
	e.mu.Lock()
	e.revoked[pairingID] = true
	ids := make([]string, 0, len(e.revoked))
	for id := range e.revoked {
		ids = append(ids, id)
	}
	e.mu.Unlock()
	e.RevokeAll()

	var err error
	switch {
	case e.loadErr != nil:
		err = fmt.Errorf("revoke list unreadable, not written: %w", e.loadErr)
	case e.store != nil:
		if serr := e.store.Save(ids); serr != nil {
			err = fmt.Errorf("persist pairing revoke: %w", serr)
		}
	}
	e.mu.Lock()
	if e.store != nil && e.loadErr == nil {
		e.saveErr = err
	}
	e.mu.Unlock()

	reason := "pairing revoked"
	if err != nil {
		reason = "pairing revoked; not persisted"
	}
	e.audit.Record(Event{Time: e.clock(), Kind: EventRevoke, Requester: LocalActor, Reason: reason})
	return err
}

// revokeListState returns an error while the revoke list is not trustworthy.
// Grants are refused then; stop and revoke are not affected.
func (e *Core) revokeListState() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	switch {
	case e.loadErr != nil:
		return errors.New("revoke list unavailable")
	case e.saveErr != nil:
		return errors.New("revoke list unavailable")
	}
	return nil
}

// PairingRevoked reports whether pairingID was revoked at this computer.
func (e *Core) PairingRevoked(pairingID string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.revoked[pairingID]
}

func (e *Core) sessionContext(id string) context.Context {
	e.mu.Lock()
	defer e.mu.Unlock()
	s, ok := e.sessions[id]
	if !ok {
		ctx, cancel := context.WithCancel(context.Background())
		s = &session{ctx: ctx, cancel: cancel}
		e.sessions[id] = s
	}
	return s.ctx
}

// MaxSeenRequests bounds the replay cache. A full cache refuses new requests
// (fail closed) until entries expire; it never evicts a live entry.
const MaxSeenRequests = 4096

var (
	errReplayed        = errors.New("replayed request")
	errReplayCacheFull = errors.New("replay cache full")
)

// markSeen records request_id until its expiry and rejects a repeat. Entries
// past their expiry are pruned here.
func (e *Core) markSeen(id string, expires, now time.Time) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	for k, until := range e.seen {
		if !now.Before(until) {
			delete(e.seen, k)
		}
	}
	if _, dup := e.seen[id]; dup {
		return errReplayed
	}
	if len(e.seen) >= MaxSeenRequests {
		return errReplayCacheFull
	}
	e.seen[id] = expires
	return nil
}

func (e *Core) refuse(ev Event, reason string) error {
	ev.Kind = EventRefused
	ev.Reason = reason
	e.audit.Record(ev)
	return fmt.Errorf("%w: %s", ErrRefused, reason)
}
