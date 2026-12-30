package computeruse

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// T-1018 gap tests (t35): failure paths of the atomic settings write and of the
// load. They pin behaviour the brief requires and the existing tests do not cover.

// A save whose rename fails (target is a directory) errors, leaves no temp file
// behind and does not disturb the directory.
func TestSaveOntoDirectoryFailsWithoutTemp(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "settings.json")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "keep"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SaveSettings(target, Settings{StopChord: "Ctrl+Alt+J"}); err == nil {
		t.Fatal("save onto a directory succeeded")
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".cc-settings-") {
			t.Fatalf("temp file left behind: %s", e.Name())
		}
	}
	if fi, err := os.Stat(target); err != nil || !fi.IsDir() {
		t.Fatalf("target directory disturbed: %v", err)
	}
}

// A save that fails validation writes nothing: the previous settings file is
// still byte-identical and still loads with its old chord. Root-safe: it does not
// depend on directory mode bits, which root ignores.
func TestFailedSaveKeepsPreviousSettings(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "s.json")
	if err := SaveSettings(path, Settings{StopChord: "Ctrl+Shift+J"}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// "Ctrl+Ctrl+J" repeats a modifier, so ParseChord rejects it before any write.
	if err := SaveSettings(path, Settings{StopChord: "Ctrl+Ctrl+J"}); err == nil {
		t.Fatal("save with an invalid chord succeeded")
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != string(before) {
		t.Fatalf("previous settings changed: err=%v body=%q", err, after)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Fatalf("failed save left extra files: %d entries", len(entries))
	}
	s, err := LoadSettings(path)
	if err != nil || s.StopChord != "Ctrl+Shift+J" {
		t.Fatalf("previous chord lost: %+v, %v", s, err)
	}
}

// Reading a directory as the settings file is an error; the caller gets the
// defaults with the error, so it can log and go on (brief: corrupt -> default).
func TestLoadSettingsOnDirectoryReturnsDefaultsWithError(t *testing.T) {
	s, err := LoadSettings(t.TempDir())
	if err == nil {
		t.Fatal("reading a directory as settings gave no error")
	}
	if s.StopChord != "" || s.Version != SettingsVersion {
		t.Fatalf("defaults expected, got %+v", s)
	}
}
