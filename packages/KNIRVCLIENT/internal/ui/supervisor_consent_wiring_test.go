package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"fyne.io/fyne/v2"
)

// Wiring tests for T-1039: tray entry, first-run prompt, capture OFF until
// granted, the prompt writes nothing, and no-home behaviour (T-1040 contract).

// t1039StubApp stands in for the Fyne app. trayMenu reads gs.fyneApp.Quit, and a
// nil interface would panic there, so the fixture carries a non-nil app.
type t1039StubApp struct{ fyne.App }

func t1039Gs() *guiState { return &guiState{fyneApp: t1039StubApp{}} }

func mustConsentPath(t *testing.T) string {
	t.Helper()
	p, err := supervisorConsentPath()
	if err != nil {
		t.Fatalf("supervisorConsentPath: %v", err)
	}
	return p
}

// trayMenu must carry the consent entry with an action when a home exists.
func TestTrayMenuHasSupervisorConsentEntry(t *testing.T) {
	t.Setenv("KNIRV_HOME", t.TempDir())
	menu := t1039Gs().trayMenu()
	found := false
	for _, it := range menu.Items {
		if it.Label == "Supervisor capture consent" {
			found = true
			if it.Action == nil {
				t.Fatal("consent menu entry has no action")
			}
		}
	}
	if !found {
		t.Fatal("tray menu has no 'Supervisor capture consent' entry")
	}
}

// With no KNIRV_HOME and no HOME the entry stays visible but disabled (nil action).
func TestTrayMenuConsentEntryDisabledWithoutHome(t *testing.T) {
	t.Setenv("KNIRV_HOME", "")
	t.Setenv("HOME", "")
	menu := t1039Gs().trayMenu()
	for _, it := range menu.Items {
		if strings.HasPrefix(it.Label, "Supervisor capture consent") {
			if it.Action != nil {
				t.Fatal("no-home consent entry must be disabled (nil action)")
			}
			return
		}
	}
	t.Fatal("no consent entry in tray menu without home")
}

// First run with no record: the prompt shows, and capture stays OFF.
func TestFirstRunPromptShowsAndCaptureStaysOff(t *testing.T) {
	t.Setenv("KNIRV_HOME", t.TempDir())
	t.Setenv("HOME", "")
	path := mustConsentPath(t)
	if !supervisorConsentPromptNeeded(path) {
		t.Fatal("no record: first-run prompt must show")
	}
	t.Setenv(supervisorCaptureSwitchEnv, "")
	if supervisorCaptureAllowed(path) {
		t.Fatal("prompt shown but no grant: capture must stay OFF")
	}
}

// The prompt check is read-only: it must not create a record (no implicit grant).
func TestFirstRunPromptWritesNothing(t *testing.T) {
	t.Setenv("KNIRV_HOME", t.TempDir())
	path := mustConsentPath(t)
	_ = supervisorConsentPromptNeeded(path)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("prompt check created a record: stat err = %v", err)
	}
}

// After a decision (grant or revoke), the prompt does not come back.
func TestPromptGoneAfterGrantAndAfterRevoke(t *testing.T) {
	for _, granted := range []bool{true, false} {
		t.Setenv("KNIRV_HOME", t.TempDir())
		path := mustConsentPath(t)
		if err := writeSupervisorConsent(path, granted, fixedConsentTime()); err != nil {
			t.Fatal(err)
		}
		if supervisorConsentPromptNeeded(path) {
			t.Fatalf("granted=%v: prompt must not show after a decision", granted)
		}
	}
}

// Failure path: no KNIRV_HOME and no HOME. There is no safe home, so the path
// is empty and an error is returned. Nothing resolves under the shared temp dir.
func TestNoHomeConsentPathNotUnderTmp(t *testing.T) {
	t.Setenv("KNIRV_HOME", "")
	t.Setenv("HOME", "")
	path, err := supervisorConsentPath()
	if err == nil {
		t.Fatalf("no-home: want error, got path %q", path)
	}
	if path != "" {
		t.Fatalf("no-home: path must be empty, got %q", path)
	}
	tmp := filepath.Clean(os.TempDir()) + string(os.PathSeparator)
	if strings.HasPrefix(path, tmp) || strings.HasPrefix(path, "/tmp/") {
		t.Fatalf("no-home consent path %q is under the shared temp dir", path)
	}
}
