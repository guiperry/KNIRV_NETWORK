package launcher

import (
	"bytes"
	"errors"
	"log"
	"strings"
	"testing"

	"knirv-server/internal/pidstop"
)

// stubStopRecordedBackend replaces the stale backend_server stop for one test.
func stubStopRecordedBackend(t *testing.T, outcome pidstop.Outcome, err error) {
	t.Helper()
	stopRecordedBackend = func(string, string) (pidstop.Outcome, error) {
		return outcome, err
	}
	t.Cleanup(func() { stopRecordedBackend = pidstop.StopNamed })
}

// A refused stale record stops startBackend before any backend_server is launched: the run dir
// resolves, the refusal comes from killStaleBackend, and the error wraps the refusal cause.
func TestStartBackendReturnsBeforeLaunchWhenStaleRecordRefused(t *testing.T) {
	cause := errors.New("refused stale record sentinel")
	stubRunDir(t, func() (string, error) { return t.TempDir(), nil })
	stubStopRecordedBackend(t, pidstop.Refused, cause)
	var logs bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(prev)

	app := &ServerApp{config: &Config{}}
	err := app.startBackend()
	if !errors.Is(err, cause) {
		t.Fatalf("startBackend error = %v, want the refusal cause", err)
	}
	if app.backendCmd != nil {
		t.Fatalf("backend_server command was built after a refused stale record: %+v", app.backendCmd)
	}
	if strings.Contains(logs.String(), "stale gateway tunnel token") {
		t.Fatalf("startBackend went on past the refused stale-kill; log: %q", logs.String())
	}
	if !strings.Contains(logs.String(), "ERROR: backend_server not started") {
		t.Fatalf("no ERROR logged for the refused stale record; log: %q", logs.String())
	}
}

// Outcomes other than Refused are logged and the start continues: killStaleBackend returns nil.
func TestKillStaleBackendNonRefusedOutcomesContinue(t *testing.T) {
	cause := errors.New("not usable for test")
	cases := []struct {
		name    string
		outcome pidstop.Outcome
		err     error
		wantLog bool
	}{
		{"invalid record logs and continues", pidstop.Invalid, cause, true},
		{"stale record logs and continues", pidstop.Stale, cause, true},
		{"not recorded is silent", pidstop.NotRecorded, nil, false},
		{"stopped is silent", pidstop.Stopped, nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stubStopRecordedBackend(t, tc.outcome, tc.err)
			var logs bytes.Buffer
			prev := log.Writer()
			log.SetOutput(&logs)
			defer log.SetOutput(prev)

			if err := killStaleBackend(t.TempDir()); err != nil {
				t.Fatalf("killStaleBackend(%v) = %v, want nil so the start continues", tc.outcome, err)
			}
			hasLog := strings.Contains(logs.String(), "not usable")
			if hasLog != tc.wantLog {
				t.Fatalf("not-usable warning logged = %v, want %v; log: %q", hasLog, tc.wantLog, logs.String())
			}
		})
	}
}
