package computeruse

import (
	"errors"
	"fmt"
	"log"
	"sync"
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
	// SettingsPath is the computer-control settings file (T-1018). Empty means
	// no file: the default Stop chord is used.
	SettingsPath string
	// Keys overrides the platform key source (tests). Nil uses the default.
	Keys hotkey.KeySource
	// KeyFor builds the key source for a chord. Nil uses the platform default
	// (or Keys, when set). Tests use it to fake registration per chord.
	KeyFor func(hotkey.Chord) hotkey.KeySource
	Clock  func() time.Time
}

// LocalControl is the single on-computer control object. Tray, window and the
// hotkey all end in the same Surface.Stop. It implements the UI's
// ComputerControl interface.
type LocalControl struct {
	core    *Core
	surface *Surface
	bind    *hotkey.Binding
	audit   AuditSink
	keyFor  func(hotkey.Chord) hotkey.KeySource
	clock   func() time.Time

	settingsPath string

	// mu guards chord and serialises SetStopChord.
	mu    sync.Mutex
	chord hotkey.Chord
}

// NewLocalControl builds the Core, the Surface and the Stop hotkey binding. The
// Stop chord is read from SettingsPath when set and valid, otherwise it is
// hotkey.DefaultChord. A corrupt or invalid settings file is logged and the
// default is used. It never fails the caller over the hotkey: a registration
// failure leaves the hotkey inactive with a reason.
func NewLocalControl(cfg LocalConfig) (*LocalControl, error) {
	defaultChord, err := hotkey.ParseChord(hotkey.DefaultChord)
	if err != nil {
		return nil, err // unreachable: the default is a constant
	}
	chord := defaultChord
	if cfg.SettingsPath != "" {
		s, serr := LoadSettings(cfg.SettingsPath)
		if serr != nil {
			log.Printf("computer control: %v", serr)
		}
		if s.StopChord != "" {
			c, verr := hotkey.ValidateStopChord(s.StopChord)
			if verr != nil {
				log.Printf("computer control: stop chord in settings ignored: %v", verr)
			} else {
				chord = c
			}
		}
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

	keyFor := cfg.KeyFor
	if keyFor == nil {
		if cfg.Keys != nil {
			keyFor = func(hotkey.Chord) hotkey.KeySource { return cfg.Keys }
		} else {
			keyFor = hotkey.DefaultKeySource
		}
	}
	clock := cfg.Clock
	if clock == nil {
		clock = time.Now
	}
	return &LocalControl{
		core:         core,
		surface:      surface,
		bind:         hotkey.Bind(keyFor(chord), surface),
		audit:        audit,
		keyFor:       keyFor,
		clock:        clock,
		settingsPath: cfg.SettingsPath,
		chord:        chord,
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

// StopChord is the live global Stop chord in canonical form.
func (l *LocalControl) StopChord() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.chord.String()
}

// SetStopChord changes the global Stop chord. It validates text, moves the
// hotkey to the new chord, saves the settings file, and audits the change. Any
// failure keeps the previous chord active (rollback) and is returned. Nothing
// is written when the input is invalid or the new key cannot be registered.
func (l *LocalControl) SetStopChord(text string) error {
	l.mu.Lock()
	defer l.mu.Unlock()

	old := l.chord
	next, err := hotkey.ValidateStopChord(text)
	if err != nil {
		l.auditChord(fmt.Sprintf("%s -> %s: rejected: %v", old, text, err))
		return err
	}
	if next == old {
		return nil
	}
	if err := l.bind.Rebind(l.keyFor(next)); err != nil {
		l.auditChord(fmt.Sprintf("%s -> %s: rejected: %v", old, next, err))
		return err
	}
	if l.settingsPath != "" {
		if err := SaveSettings(l.settingsPath, Settings{StopChord: next.String()}); err != nil {
			if rerr := l.bind.Rebind(l.keyFor(old)); rerr != nil {
				l.auditChord(fmt.Sprintf("%s -> %s: rollback failed: %v", old, next, rerr))
				return fmt.Errorf("%w (previous chord also lost: %v)", err, rerr)
			}
			l.auditChord(fmt.Sprintf("%s -> %s: rollback: save failed: %v", old, next, err))
			return err
		}
	}
	l.chord = next
	l.auditChord(fmt.Sprintf("%s -> %s: applied", old, next))
	return nil
}

func (l *LocalControl) auditChord(reason string) {
	l.audit.Record(Event{Time: l.clock(), Kind: EventHotkeyChange, Reason: reason})
}

// HotkeyStatus is the one-line hotkey state for the indicator. It starts with
// "hotkey unavailable" when the key could not be registered.
func (l *LocalControl) HotkeyStatus() string {
	st := l.bind.Status()
	if st.Active {
		return "Stop hotkey: " + l.StopChord()
	}
	return st.Reason
}

// Close unregisters the hotkey. Safe to call more than once.
func (l *LocalControl) Close() error { return l.bind.Close() }
