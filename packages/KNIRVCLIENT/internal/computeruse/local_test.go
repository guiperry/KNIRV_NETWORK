package computeruse

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"knirv-installer/internal/computeruse/hotkey"
)

// localKeys is a fake hotkey.KeySource: it records the press handler so a test
// can press the key, or fails registration on demand.
type localKeys struct {
	regErr  error
	onPress func()
	unreg   int
}

func (k *localKeys) Register(onPress func()) error {
	if k.regErr != nil {
		return k.regErr
	}
	k.onPress = onPress
	return nil
}

func (k *localKeys) Unregister() error {
	k.unreg++
	return nil
}

func (k *localKeys) press() {
	if k.onPress != nil {
		k.onPress()
	}
}

// localVerifier hands out a fresh request each call, with a grant for the
// pairing named in pairing.
func localVerifier(pairing string) Verifier {
	n := 0
	return verifyFunc(func([]byte, time.Time) (Action, Grant, error) {
		n++
		g := fullGrant()
		g.PairingID = pairing
		return shellAction(fmt.Sprintf("local-%d", n)), g, nil
	})
}

func newLocal(t *testing.T, cfg LocalConfig) *LocalControl {
	t.Helper()
	cfg.Drivers = []Driver{&HostShellDriver{Runner: &fakeRunner{}}}
	cfg.Clock = testClock
	if cfg.AuditPath == "" {
		cfg.AuditPath = filepath.Join(t.TempDir(), "audit.jsonl")
	}
	l, err := NewLocalControl(cfg)
	if err != nil {
		t.Fatalf("NewLocalControl: %v", err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l
}

func TestHotkeyPressStopsSessionAndAudits(t *testing.T) {
	keys := &localKeys{}
	l := newLocal(t, LocalConfig{Verifier: localVerifier("p1"), Keys: keys})
	if _, err := l.Handle([]byte("x")); err != nil {
		t.Fatalf("granted action refused: %v", err)
	}
	if l.State().Sessions != 1 {
		t.Fatalf("want one open session, got %+v", l.State())
	}
	keys.press()
	if st := l.State(); st.Controlled || st.Sessions != 0 {
		t.Fatalf("hotkey press must stop the session, got %+v", st)
	}
	evs, err := ReadAudit(l.AuditPath(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) == 0 || evs[0].Kind != EventStop || evs[0].Requester != LocalActor {
		t.Fatalf("hotkey stop must be audited as a local stop, got %+v", evs)
	}
}

func TestHotkeyNeverGrantsOrEnables(t *testing.T) {
	keys := &localKeys{}
	l := newLocal(t, LocalConfig{Verifier: localVerifier("p1"), Keys: keys})
	l.Revoke() // local off held
	keys.press()
	if st := l.State(); !st.LocalOff {
		t.Fatalf("hotkey must not clear local off, got %+v", st)
	}
	if _, err := l.Handle([]byte("x")); err == nil {
		t.Fatal("hotkey press must not let a request run while local off")
	}
}

func TestHotkeyUnavailableDegradesAndStopStillWorks(t *testing.T) {
	keys := &localKeys{regErr: errors.New("wayland: no global grab")}
	l := newLocal(t, LocalConfig{Verifier: localVerifier("p1"), Keys: keys})
	if got := l.HotkeyStatus(); !strings.HasPrefix(got, "hotkey unavailable") {
		t.Fatalf("indicator must say hotkey unavailable, got %q", got)
	}
	if _, err := l.Handle([]byte("x")); err != nil {
		t.Fatalf("grant path must work without hotkey: %v", err)
	}
	l.Stop()
	if l.State().Sessions != 0 {
		t.Fatal("tray/window Stop must work without the hotkey")
	}
}

func TestFixedDefaultChordStatus(t *testing.T) {
	keys := &localKeys{}
	l := newLocal(t, LocalConfig{Verifier: localVerifier("p1"), Keys: keys})
	if got := l.HotkeyStatus(); got != "Stop hotkey: "+hotkey.DefaultChord {
		t.Fatalf("default chord status wrong: %q", got)
	}
}

func TestRevokePairingStopsSessionsAndRefusesItsGrants(t *testing.T) {
	l := newLocal(t, LocalConfig{Verifier: localVerifier("p1")})
	if _, err := l.Handle([]byte("x")); err != nil {
		t.Fatalf("granted action refused: %v", err)
	}
	l.RevokePairing("p1")
	if l.State().Sessions != 0 {
		t.Fatal("revoking a pairing must stop its running session")
	}
	if _, err := l.Handle([]byte("x")); err == nil || !strings.Contains(err.Error(), "pairing revoked") {
		t.Fatalf("grant of a revoked pairing must be refused, got %v", err)
	}
}

func TestRevokePairingLeavesOtherPairingsAlone(t *testing.T) {
	l := newLocal(t, LocalConfig{Verifier: localVerifier("p2")})
	l.RevokePairing("p1")
	if _, err := l.Handle([]byte("x")); err != nil {
		t.Fatalf("a different pairing must still run: %v", err)
	}
	l.RevokePairing("") // empty id is a no-op
	if l.State().LocalOff {
		t.Fatal("RevokePairing must not set local off")
	}
}

func TestAuditPathIsTheRealLogFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	l := newLocal(t, LocalConfig{Verifier: localVerifier("p1"), AuditPath: path, Keys: &localKeys{}})
	if got := l.AuditPath(); got != path {
		t.Fatalf("AuditPath = %q, want %q", got, path)
	}
	l.Stop()
	evs, err := ReadAudit(l.AuditPath(), 5)
	if err != nil || len(evs) == 0 {
		t.Fatalf("viewer must read what the Stop wrote: %v %v", evs, err)
	}
}

func TestAuditPathPassesThroughAndFailsClosed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "p.jsonl")
	l := newLocal(t, LocalConfig{Verifier: localVerifier("p1"), AuditPath: path, Keys: &localKeys{}})
	if l.AuditPath() != path {
		t.Fatalf("unexpected audit path %q", l.AuditPath())
	}
	fail := newLocal(t, LocalConfig{Keys: &localKeys{}, AuditPath: filepath.Join(t.TempDir(), "a.jsonl")})
	if _, err := fail.Handle([]byte("x")); err == nil {
		t.Fatal("no verifier wired must refuse every request (fail closed)")
	}
}
