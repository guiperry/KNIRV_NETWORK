package computeruse

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"knirv-installer/internal/computeruse/hotkey"
)

// chordKeys hands out one fake key per chord and records every key made.
type chordKeys struct {
	keys map[string]*localKeys
}

func newChordKeys() *chordKeys { return &chordKeys{keys: map[string]*localKeys{}} }

func (c *chordKeys) keyFor(ch hotkey.Chord) hotkey.KeySource {
	k := c.keys[ch.String()]
	if k == nil {
		k = &localKeys{}
		c.keys[ch.String()] = k
	}
	return k
}

func newSettingsLocal(t *testing.T, settingsPath string, keys *chordKeys) *LocalControl {
	t.Helper()
	auditPath := filepath.Join(t.TempDir(), "audit.jsonl")
	l, err := NewLocalControl(LocalConfig{
		Drivers:      []Driver{&HostShellDriver{Runner: &fakeRunner{}}},
		Clock:        testClock,
		AuditPath:    auditPath,
		SettingsPath: settingsPath,
		KeyFor:       keys.keyFor,
	})
	if err != nil {
		t.Fatalf("NewLocalControl: %v", err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l
}

func auditHas(t *testing.T, l *LocalControl, parts ...string) bool {
	t.Helper()
	data, err := os.ReadFile(l.AuditPath())
	if err != nil {
		t.Fatalf("read audit: %v", err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		ok := true
		for _, p := range parts {
			if !strings.Contains(line, p) {
				ok = false
			}
		}
		if ok && line != "" {
			return true
		}
	}
	return false
}

func TestNoSettingUsesDefaultChord(t *testing.T) {
	keys := newChordKeys()
	l := newSettingsLocal(t, filepath.Join(t.TempDir(), "none.json"), keys)
	if got := l.HotkeyStatus(); got != "Stop hotkey: Ctrl+Shift+K" {
		t.Fatalf("HotkeyStatus = %q", got)
	}
	if _, ok := keys.keys["Ctrl+Shift+K"]; !ok {
		t.Fatal("default chord key never created")
	}
}

func TestSettingsFileChordIsUsed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.json")
	if err := SaveSettings(path, Settings{StopChord: "alt+shift+j"}); err != nil {
		t.Fatal(err)
	}
	keys := newChordKeys()
	l := newSettingsLocal(t, path, keys)
	if got := l.HotkeyStatus(); got != "Stop hotkey: Shift+Alt+J" {
		t.Fatalf("HotkeyStatus = %q", got)
	}
}

func TestCorruptOrInvalidSettingsFallBackToDefault(t *testing.T) {
	dir := t.TempDir()
	corrupt := filepath.Join(dir, "corrupt.json")
	if err := os.WriteFile(corrupt, []byte("{{"), 0o600); err != nil {
		t.Fatal(err)
	}
	invalid := filepath.Join(dir, "invalid.json")
	if err := os.WriteFile(invalid, []byte(`{"version":1,"stop_chord":"Alt+F4"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{corrupt, invalid} {
		l := newSettingsLocal(t, p, newChordKeys())
		if got := l.HotkeyStatus(); got != "Stop hotkey: Ctrl+Shift+K" {
			t.Fatalf("%s: HotkeyStatus = %q, want default", p, got)
		}
	}
}

func TestSetStopChordRebindsPersistsAndAudits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.json")
	keys := newChordKeys()
	l := newSettingsLocal(t, path, keys)
	if err := l.SetStopChord("ctrl+alt+j"); err != nil {
		t.Fatalf("SetStopChord: %v", err)
	}
	if got := l.HotkeyStatus(); got != "Stop hotkey: Ctrl+Alt+J" {
		t.Fatalf("HotkeyStatus after change = %q", got)
	}
	if keys.keys["Ctrl+Shift+K"].unreg != 1 {
		t.Fatal("old chord not unregistered")
	}
	s, err := LoadSettings(path)
	if err != nil || s.StopChord != "Ctrl+Alt+J" {
		t.Fatalf("settings after change = %+v, %v", s, err)
	}
	if !auditHas(t, l, `"kind":"hotkey_change"`, "Ctrl+Shift+K -> Ctrl+Alt+J") {
		t.Fatal("chord change not audited")
	}
}

func TestSetStopChordRollsBackWhenNewChordFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.json")
	keys := newChordKeys()
	keys.keys["Ctrl+Alt+J"] = &localKeys{regErr: errors.New("chord taken by another app")}
	l := newSettingsLocal(t, path, keys)
	if err := l.SetStopChord("Ctrl+Alt+J"); err == nil {
		t.Fatal("SetStopChord succeeded with a taken chord")
	}
	if got := l.HotkeyStatus(); got != "Stop hotkey: Ctrl+Shift+K" {
		t.Fatalf("old chord not kept: %q", got)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("failed change still wrote the settings file")
	}
	if !auditHas(t, l, `"kind":"hotkey_change"`, "rejected") {
		t.Fatal("failed change not audited")
	}
}

func TestSetStopChordRejectsInvalidWithoutTouchingBinding(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.json")
	keys := newChordKeys()
	l := newSettingsLocal(t, path, keys)
	if err := l.SetStopChord("Alt+F4"); err == nil {
		t.Fatal("reserved chord accepted")
	}
	if got := l.HotkeyStatus(); got != "Stop hotkey: Ctrl+Shift+K" {
		t.Fatalf("binding changed on invalid input: %q", got)
	}
	if keys.keys["Ctrl+Shift+K"].unreg != 0 {
		t.Fatal("invalid input unregistered the live key")
	}
}

func TestSaveFailureRollsBackHotkey(t *testing.T) {
	// The settings path sits under a regular file, so the save cannot succeed.
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	keys := newChordKeys()
	l := newSettingsLocal(t, filepath.Join(blocker, "s.json"), keys)
	if err := l.SetStopChord("Ctrl+Alt+J"); err == nil {
		t.Fatal("save failure not reported")
	}
	if got := l.HotkeyStatus(); got != "Stop hotkey: Ctrl+Shift+K" {
		t.Fatalf("hotkey not rolled back after save failure: %q", got)
	}
	if !auditHas(t, l, `"kind":"hotkey_change"`, "rollback") {
		t.Fatal("rollback not audited")
	}
}
