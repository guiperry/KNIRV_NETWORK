package computeruse

import (
	"errors"
	"time"

	"knirv-installer/internal/computeruse/hotkey"
	"knirv-installer/internal/hostallowlist"
)

// LocalConfig is what the desktop needs to start computer control (T-1014).
type LocalConfig struct {
	// Verifier checks Controller requests. Nil denies everything until the
	// SDK-backed verifier is wired (fail closed).
	Verifier Verifier
	Policy   *hostallowlist.Policy
	Drivers  []Driver
	// AuditPath is the JSON-lines audit file. Empty discards events.
	AuditPath string
	// RevokePath is the JSON file that keeps revoked pairings across restarts
	// (T-1029). Empty keeps them in memory only.
	RevokePath string
	// Keys overrides the platform key source (tests). Nil uses the default.
	Keys  hotkey.KeySource
	Clock func() time.Time
}

// LocalControl is the single on-computer control object. Tray, window and the
// hotkey all end in the same Surface.Stop. It implements the UI's
// ComputerControl interface.
type LocalControl struct {
	core    *Core
	surface *Surface
	bind    *hotkey.Binding
}

// NewLocalControl builds the Core, the Surface and the Stop hotkey binding. The
// Stop chord is fixed to hotkey.DefaultChord (rev2: no settings store exists).
// It never fails the caller over the hotkey: a registration failure leaves the
// hotkey inactive with a reason.
func NewLocalControl(cfg LocalConfig) (*LocalControl, error) {
	chord, err := hotkey.ParseChord(hotkey.DefaultChord)
	if err != nil {
		return nil, err // unreachable: the default is a constant
	}

	var audit AuditSink = NopAudit{}
	if cfg.AuditPath != "" {
		audit = NewFileAudit(cfg.AuditPath)
	}
	verifier := cfg.Verifier
	if verifier == nil {
		verifier = denyVerifier{}
	}
	var revoked RevokeStore
	if cfg.RevokePath != "" {
		revoked = FileRevokeStore{Path: cfg.RevokePath}
	}
	core, err := NewCore(Config{
		Verifier: verifier, Policy: cfg.Policy, Audit: audit,
		Drivers: cfg.Drivers, Clock: cfg.Clock, Revoked: revoked,
	})
	if err != nil {
		return nil, err
	}
	surface, err := NewSurface(core, audit)
	if err != nil {
		return nil, err
	}
	keys := cfg.Keys
	if keys == nil {
		keys = hotkey.DefaultKeySource(chord)
	}
	return &LocalControl{
		core:    core,
		surface: surface,
		bind:    hotkey.Bind(keys, surface),
	}, nil
}

// denyVerifier refuses every request. It is the stand-in until the
// Controller-signature verifier is wired in the host package.
type denyVerifier struct{}

func (denyVerifier) VerifyRequest([]byte, time.Time) (Action, Grant, error) {
	return Action{}, Grant{}, errors.New("no verifier wired")
}

// Handle passes one relay request to the Core. Used by the relay path only.
func (l *LocalControl) Handle(raw []byte) (Result, error) { return l.core.Handle(raw) }

// State reads the indicator state.
func (l *LocalControl) State() State { return l.surface.State() }

// Stop ends every open session. The tray, the window and the hotkey all call it.
func (l *LocalControl) Stop() { l.surface.Stop() }

// Revoke holds local off until Enable.
func (l *LocalControl) Revoke() { l.surface.Revoke() }

// Enable clears local off.
func (l *LocalControl) Enable() { l.surface.Enable() }

// RevokePairing revokes one pairing's computer-control grants and stops its
// running sessions. Called by the desktop when the host pairing is dropped. A
// non-nil error means the revoke was not persisted (T-1029); it still holds for
// this run and grants stay refused until a later revoke is written.
func (l *LocalControl) RevokePairing(pairingID string) error {
	return l.surface.RevokePairing(pairingID)
}

// AuditPath is the real audit log path for the viewer, "" when unlogged.
func (l *LocalControl) AuditPath() string { return l.surface.AuditPath() }

// HotkeyStatus is the one-line hotkey state for the indicator. It starts with
// "hotkey unavailable" when the key could not be registered.
func (l *LocalControl) HotkeyStatus() string {
	st := l.bind.Status()
	if st.Active {
		return "Stop hotkey: " + hotkey.DefaultChord
	}
	return st.Reason
}

// Close unregisters the hotkey. Safe to call more than once.
func (l *LocalControl) Close() error { return l.bind.Close() }
