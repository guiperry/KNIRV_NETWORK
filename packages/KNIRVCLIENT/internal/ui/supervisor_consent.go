// supervisor_consent.go — the operator's consent for supervisor capture (T-1038,
// the UI half of T-950). It reads and writes the SAME record the CLI writes
// (KNIRV_CORP packages/cli/internal/supervisor/collector/consent.go): same path,
// same JSON fields, same scope and policy version. Keep the two in step; the
// golden-bytes test in supervisor_consent_test.go pins the format.
//
// Nothing in this file captures anything. Granting or revoking only writes the
// record; the collector in the CLI decides whether to run.
//
// Fyne-free on purpose so the decision logic is testable without a display.
package ui

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// supervisorConsentScope is the only scope that allows supervisor capture.
const supervisorConsentScope = "supervisor-capture"

// supervisorConsentPolicyVersion names the capture policy the operator agreed to.
const supervisorConsentPolicyVersion = "pm3.1-v1"

// supervisorCaptureSwitchEnv is the operator off switch. Any value other than
// "" or "on" disables capture, even when consent is granted.
const supervisorCaptureSwitchEnv = "KNIRV_SUPERVISOR_CAPTURE"

// supervisorConsentRecord is the persisted capture decision. Field names and
// order must match the CLI's ConsentRecord.
type supervisorConsentRecord struct {
	Scope         string    `json:"scope"`
	Granted       bool      `json:"granted"`
	PolicyVersion string    `json:"policy_version"`
	DecidedAt     time.Time `json:"decided_at"`
}

// supervisorCapturedItems lists exactly what capture records, shown on the
// consent screen before the operator decides.
var supervisorCapturedItems = []string{
	"Commands you run through the supervisor",
	"The outcome of each command (success, failure, output status)",
	"Corrections you make to a supervisor answer",
}

// errSupervisorConsentNoHome is returned when neither KNIRV_HOME nor HOME is set.
// There is no safe place for consent then, so nothing is read as granted and
// nothing is written. The old /tmp fallback is gone (T-1040); the CLI matches.
var errSupervisorConsentNoHome = errors.New("supervisor consent needs KNIRV_HOME or HOME to be set")

// supervisorConsentPath returns the consent file, using KNIRV_HOME, then HOME,
// exactly as the CLI does, so both read the same file. With neither set it
// returns an error and an empty path.
func supervisorConsentPath() (string, error) {
	home := os.Getenv("KNIRV_HOME")
	if home == "" {
		home = os.Getenv("HOME")
	}
	if home == "" {
		return "", errSupervisorConsentNoHome
	}
	return filepath.Join(home, ".knirv", "supervisor", "consent.json"), nil
}

// loadSupervisorConsent reads the record at path. A missing file means no
// consent (not granted, no error).
func loadSupervisorConsent(path string) (supervisorConsentRecord, error) {
	if path == "" {
		return supervisorConsentRecord{}, errSupervisorConsentNoHome
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return supervisorConsentRecord{Scope: supervisorConsentScope}, nil
	}
	if err != nil {
		return supervisorConsentRecord{}, err
	}
	var rec supervisorConsentRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return supervisorConsentRecord{}, err
	}
	return rec, nil
}

// writeSupervisorConsent stores a grant or revoke at path, atomically (write a
// temp file, then rename). The directory is 0700 and the file 0600, as in the CLI.
func writeSupervisorConsent(path string, granted bool, now time.Time) error {
	if path == "" {
		return errSupervisorConsentNoHome
	}
	rec := supervisorConsentRecord{
		Scope:         supervisorConsentScope,
		Granted:       granted,
		PolicyVersion: supervisorConsentPolicyVersion,
		DecidedAt:     now.UTC(),
	}
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// supervisorCaptureSwitchOff reports whether the environment switch turns
// capture off, whatever the consent record says.
func supervisorCaptureSwitchOff() bool {
	sw := strings.ToLower(strings.TrimSpace(os.Getenv(supervisorCaptureSwitchEnv)))
	return sw != "" && sw != "on"
}

// supervisorCaptureAllowed mirrors the CLI's CaptureAllowed: the switch is not
// off and a granted record for the scope exists. A record that cannot be read
// fails closed.
func supervisorCaptureAllowed(path string) bool {
	if supervisorCaptureSwitchOff() {
		return false
	}
	rec, err := loadSupervisorConsent(path)
	if err != nil {
		return false
	}
	return rec.Granted && rec.Scope == supervisorConsentScope
}

// supervisorConsentStatus is the one-line state the screen shows. Pure: it
// takes the record and the switch state as values.
func supervisorConsentStatus(rec supervisorConsentRecord, switchOff bool) string {
	switch {
	case switchOff:
		return "Capture is OFF: the KNIRV_SUPERVISOR_CAPTURE switch disables it, even if you granted it."
	case rec.Granted && rec.Scope == supervisorConsentScope:
		return "Capture is GRANTED (policy " + rec.PolicyVersion + ", decided " +
			rec.DecidedAt.UTC().Format("2006-01-02 15:04 UTC") + "). Revoke to stop."
	default:
		return "Capture is OFF. Nothing is captured until you grant it."
	}
}
