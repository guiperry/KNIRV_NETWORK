package computeruse

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSettingsPathLivesUnderKNIRVDir(t *testing.T) {
	got := SettingsPathFor("/cfg")
	want := filepath.Join("/cfg", "knirv", "computer-control-settings.json")
	if got != want {
		t.Fatalf("SettingsPathFor = %q, want %q", got, want)
	}
}

func TestLoadMissingFileIsDefault(t *testing.T) {
	path := filepath.Join(t.TempDir(), "none.json")
	s, err := LoadSettings(path)
	if err != nil {
		t.Fatalf("missing file is not an error: %v", err)
	}
	if s.Version != SettingsVersion || s.StopChord != "" {
		t.Fatalf("missing file -> %+v, want default", s)
	}
}

func TestSaveLoadRoundTripCanonicalAndMode0600(t *testing.T) {
	path := filepath.Join(t.TempDir(), "knirv", "computer-control-settings.json")
	if err := SaveSettings(path, Settings{StopChord: "ctrl+alt+k"}); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("settings mode = %o, want 0600", mode)
	}
	s, err := LoadSettings(path)
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	if s.StopChord != "Ctrl+Alt+K" || s.Version != SettingsVersion {
		t.Fatalf("round trip = %+v", s)
	}
}

func TestSaveLeavesNoTempFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "s.json")
	for _, chord := range []string{"Ctrl+Shift+J", "Ctrl+Alt+J"} {
		if err := SaveSettings(path, Settings{StopChord: chord}); err != nil {
			t.Fatal(err)
		}
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("dir has %d entries after atomic saves, want 1", len(entries))
	}
}

func TestCorruptFileFallsBackToDefaultWithError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := LoadSettings(path)
	if err == nil {
		t.Fatal("corrupt file returned no error (caller must log it)")
	}
	if s.StopChord != "" {
		t.Fatalf("corrupt file -> %+v, want default", s)
	}
}

func TestUnknownKeysIgnored(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.json")
	body := `{"version":1,"stop_chord":"Ctrl+Shift+J","future_field":true}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := LoadSettings(path)
	if err != nil || s.StopChord != "Ctrl+Shift+J" {
		t.Fatalf("unknown key broke load: %+v, %v", s, err)
	}
}

func TestUnsupportedVersionFallsBackToDefault(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.json")
	if err := os.WriteFile(path, []byte(`{"version":2,"stop_chord":"Ctrl+Alt+J"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := LoadSettings(path)
	if err == nil || s.StopChord != "" {
		t.Fatalf("version 2 -> %+v, %v; want default with error", s, err)
	}
}

func TestSaveRejectsInvalidChordWritesNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.json")
	if err := SaveSettings(path, Settings{StopChord: "Alt+F4"}); err == nil {
		t.Fatal("reserved chord saved")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("invalid save left a file behind: %v", err)
	}
}
