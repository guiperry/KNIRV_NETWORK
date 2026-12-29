package ui

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// goldenSupervisorConsent is the exact bytes the CLI's WriteConsent produces for
// a grant at 2026-12-29T12:00:00Z (MarshalIndent, two spaces, trailing newline).
// If this changes, the CLI format changed too: update both sides together.
const goldenSupervisorConsent = `{
  "scope": "supervisor-capture",
  "granted": true,
  "policy_version": "pm3.1-v1",
  "decided_at": "2026-12-29T12:00:00Z"
}
`

func fixedConsentTime() time.Time {
	return time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
}

func TestSupervisorConsentGoldenBytesMatchCLI(t *testing.T) {
	path := filepath.Join(t.TempDir(), "consent.json")
	if err := writeSupervisorConsent(path, true, fixedConsentTime()); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != goldenSupervisorConsent {
		t.Fatalf("consent bytes differ from CLI format:\n got: %q\nwant: %q", got, goldenSupervisorConsent)
	}
}

func TestSupervisorConsentDecidedAtIsUTC(t *testing.T) {
	path := filepath.Join(t.TempDir(), "consent.json")
	est := time.FixedZone("EST", -5*3600)
	if err := writeSupervisorConsent(path, true, time.Date(2026, 12, 29, 7, 0, 0, 0, est)); err != nil {
		t.Fatal(err)
	}
	rec, err := loadSupervisorConsent(path)
	if err != nil {
		t.Fatal(err)
	}
	if !rec.DecidedAt.Equal(fixedConsentTime()) || rec.DecidedAt.Location() != time.UTC {
		t.Fatalf("DecidedAt = %v (%v), want 2026-12-29T12:00:00Z UTC", rec.DecidedAt, rec.DecidedAt.Location())
	}
}

func TestSupervisorConsentMissingFileIsNotGranted(t *testing.T) {
	path := filepath.Join(t.TempDir(), "absent", "consent.json")
	rec, err := loadSupervisorConsent(path)
	if err != nil {
		t.Fatalf("missing file should not error, got %v", err)
	}
	if rec.Granted {
		t.Fatal("missing file must not be granted (default off)")
	}
	if supervisorCaptureAllowed(path) {
		t.Fatal("capture must be disallowed with no record")
	}
}

func TestSupervisorConsentRevokeAfterGrant(t *testing.T) {
	path := filepath.Join(t.TempDir(), "consent.json")
	if err := writeSupervisorConsent(path, true, fixedConsentTime()); err != nil {
		t.Fatal(err)
	}
	if !supervisorCaptureAllowed(path) {
		t.Fatal("granted record should allow capture when the switch is unset")
	}
	if err := writeSupervisorConsent(path, false, fixedConsentTime().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if supervisorCaptureAllowed(path) {
		t.Fatal("revoke must stop capture")
	}
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("temp file left behind: %v", err)
	}
}

func TestSupervisorConsentCorruptRecordFailsClosed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "consent.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadSupervisorConsent(path); err == nil {
		t.Fatal("corrupt record should return an error")
	}
	if supervisorCaptureAllowed(path) {
		t.Fatal("unreadable record must fail closed")
	}
}

func TestSupervisorConsentSwitchOverridesGrant(t *testing.T) {
	path := filepath.Join(t.TempDir(), "consent.json")
	if err := writeSupervisorConsent(path, true, fixedConsentTime()); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		value string
		want  bool
	}{
		{"", true},
		{"on", true},
		{"ON", true},
		{" on ", true},
		{"off", false},
		{"0", false},
		{"false", false},
	}
	for _, tt := range cases {
		t.Run("switch="+tt.value, func(t *testing.T) {
			t.Setenv(supervisorCaptureSwitchEnv, tt.value)
			if got := supervisorCaptureAllowed(path); got != tt.want {
				t.Fatalf("supervisorCaptureAllowed with switch %q = %v, want %v", tt.value, got, tt.want)
			}
		})
	}
}

func TestSupervisorConsentPathPrecedence(t *testing.T) {
	t.Setenv("KNIRV_HOME", "/data/knirv-home")
	t.Setenv("HOME", "/home/someone")
	if got, err := supervisorConsentPath(); err != nil || got != filepath.Join("/data/knirv-home", ".knirv", "supervisor", "consent.json") {
		t.Fatalf("KNIRV_HOME path = %q, %v", got, err)
	}
	t.Setenv("KNIRV_HOME", "")
	if got, err := supervisorConsentPath(); err != nil || got != filepath.Join("/home/someone", ".knirv", "supervisor", "consent.json") {
		t.Fatalf("HOME path = %q, %v", got, err)
	}
}

// T-1040: with neither KNIRV_HOME nor HOME set there is no consent home. The old
// /tmp fallback is gone: the path is refused and nothing is read or written.
func TestSupervisorConsentNoHomeRefusesEverything(t *testing.T) {
	t.Setenv("KNIRV_HOME", "")
	t.Setenv("HOME", "")
	p, err := supervisorConsentPath()
	if !errors.Is(err, errSupervisorConsentNoHome) || p != "" {
		t.Fatalf("no home: path=%q err=%v, want empty path and errSupervisorConsentNoHome", p, err)
	}
	t.Setenv(supervisorCaptureSwitchEnv, "")
	if supervisorCaptureAllowed("") {
		t.Fatal("empty consent path must not allow capture")
	}
	if err := writeSupervisorConsent("", true, fixedConsentTime()); !errors.Is(err, errSupervisorConsentNoHome) {
		t.Fatalf("grant with empty path: err = %v, want errSupervisorConsentNoHome", err)
	}
	if err := writeSupervisorConsent("", false, fixedConsentTime()); !errors.Is(err, errSupervisorConsentNoHome) {
		t.Fatalf("revoke with empty path: err = %v, want errSupervisorConsentNoHome", err)
	}
	if _, err := loadSupervisorConsent(""); !errors.Is(err, errSupervisorConsentNoHome) {
		t.Fatalf("load with empty path: err = %v, want errSupervisorConsentNoHome", err)
	}
}

func TestSupervisorConsentStatusText(t *testing.T) {
	granted := supervisorConsentRecord{Scope: supervisorConsentScope, Granted: true,
		PolicyVersion: supervisorConsentPolicyVersion, DecidedAt: fixedConsentTime()}
	off := supervisorConsentRecord{Scope: supervisorConsentScope}

	tests := []struct {
		name      string
		rec       supervisorConsentRecord
		switchOff bool
		contains  string
	}{
		{"no record", off, false, "Capture is OFF. Nothing is captured"},
		{"granted", granted, false, "Capture is GRANTED (policy pm3.1-v1, decided 2026-12-29 12:00 UTC)"},
		{"granted but switch off", granted, true, "switch disables it, even if you granted it"},
		{"wrong scope is not granted", supervisorConsentRecord{Scope: "other", Granted: true}, false, "Capture is OFF"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := supervisorConsentStatus(tt.rec, tt.switchOff)
			if !strings.Contains(got, tt.contains) {
				t.Fatalf("status = %q, want it to contain %q", got, tt.contains)
			}
		})
	}
}

func TestSupervisorCapturedItemsListed(t *testing.T) {
	joined := strings.Join(supervisorCapturedItems, "|")
	for _, want := range []string{"Commands", "outcome", "Corrections"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("captured items %q missing %q", joined, want)
		}
	}
}
