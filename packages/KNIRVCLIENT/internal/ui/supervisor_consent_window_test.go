package ui

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSupervisorConsentPromptNeededWithoutRecord(t *testing.T) {
	path := filepath.Join(t.TempDir(), "absent", "consent.json")
	if !supervisorConsentPromptNeeded(path) {
		t.Fatal("no record: first-run prompt must show")
	}
}

func TestSupervisorConsentPromptNotNeededAfterDecision(t *testing.T) {
	for _, granted := range []bool{true, false} {
		path := filepath.Join(t.TempDir(), "consent.json")
		if err := writeSupervisorConsent(path, granted, fixedConsentTime()); err != nil {
			t.Fatal(err)
		}
		if supervisorConsentPromptNeeded(path) {
			t.Fatalf("granted=%v record exists: prompt must not show again", granted)
		}
	}
}

func TestSupervisorConsentPromptNotRepeatedForUnreadableRecord(t *testing.T) {
	path := filepath.Join(t.TempDir(), "consent.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if supervisorConsentPromptNeeded(path) {
		t.Fatal("a record that exists but is corrupt must not re-trigger the prompt")
	}
	if supervisorCaptureAllowed(path) {
		t.Fatal("corrupt record must keep capture OFF")
	}
}
