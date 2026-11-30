package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"knirvmodels/internal/pidstop"
)

// exitSentinel is what the stubbed exitFn panics with, so main cannot run past a refusal
// even when a mutated copy of main drops its return statement.
type exitSentinel struct{ code int }

func TestStopStaleDeviceChildRefusedFailsClosed(t *testing.T) {
	want := errors.New("refused for test")
	stopRecordedChild = func(string, string) (pidstop.Outcome, error) {
		return pidstop.Refused, want
	}
	t.Cleanup(func() { stopRecordedChild = pidstop.StopNamed })
	outcome, err := stopStaleDeviceChild(t.TempDir(), hasherRecord)
	if outcome != pidstop.Refused {
		t.Fatalf("outcome = %v, want Refused", outcome)
	}
	if !errors.Is(err, want) {
		t.Fatalf("stopStaleDeviceChild refusal = %v, want wrapped %v", err, want)
	}
}

// Non-refused outcomes pass through unwrapped, so the caller can log them with its own wording
// and continue.
func TestStopStaleDeviceChildNonRefusedPassesThrough(t *testing.T) {
	cause := errors.New("not usable for test")
	cases := []struct {
		name    string
		outcome pidstop.Outcome
		err     error
	}{
		{"invalid record", pidstop.Invalid, cause},
		{"stale record", pidstop.Stale, nil},
		{"not recorded", pidstop.NotRecorded, nil},
		{"stopped", pidstop.Stopped, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stopRecordedChild = func(string, string) (pidstop.Outcome, error) {
				return tc.outcome, tc.err
			}
			t.Cleanup(func() { stopRecordedChild = pidstop.StopNamed })
			outcome, err := stopStaleDeviceChild(t.TempDir(), hasherRecord)
			if outcome != tc.outcome {
				t.Fatalf("outcome = %v, want %v", outcome, tc.outcome)
			}
			if err != tc.err {
				t.Fatalf("err = %v, want the unwrapped %v", err, tc.err)
			}
		})
	}
}

// A refused stale hasher-server record makes main exit with status 1 before it records itself
// or reaches the device. The exit is stubbed to panic so main cannot run on past it.
func TestMainRefusedStaleRecordExitsNonZero(t *testing.T) {
	dir := t.TempDir()
	prevRunDir := *runDir
	*runDir = dir
	t.Cleanup(func() { *runDir = prevRunDir })

	refused := errors.New("refused for test")
	stopRecordedChild = func(string, string) (pidstop.Outcome, error) {
		return pidstop.Refused, refused
	}
	prevExit := exitFn
	exitFn = func(code int) { panic(exitSentinel{code}) }
	t.Cleanup(func() {
		stopRecordedChild = pidstop.StopNamed
		exitFn = prevExit
	})

	var got *exitSentinel
	func() {
		defer func() {
			if r := recover(); r != nil {
				s, ok := r.(exitSentinel)
				if !ok {
					panic(r)
				}
				got = &s
			}
		}()
		main()
	}()
	if got == nil {
		t.Fatal("main returned without exiting after a refused stale record")
	}
	if got.code == 0 {
		t.Fatalf("exit code = 0 after a refused stale record, want non-zero")
	}
	if _, err := os.Stat(filepath.Join(dir, hasherRecord+".pid")); !os.IsNotExist(err) {
		t.Fatalf("main recorded itself after a refusal (stat err %v)", err)
	}
}

// Every non-refused outcome lets claimHasherRecord return true and record this process, so main
// goes on to take the device. This is the branch that used to be inline in main.
func TestClaimHasherRecordNonRefusedProceeds(t *testing.T) {
	cause := errors.New("not usable for test")
	cases := []struct {
		name    string
		outcome pidstop.Outcome
		err     error
	}{
		{"invalid record", pidstop.Invalid, cause},
		{"stale record", pidstop.Stale, nil},
		{"not recorded", pidstop.NotRecorded, nil},
		{"stopped", pidstop.Stopped, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stopRecordedChild = func(string, string) (pidstop.Outcome, error) {
				return tc.outcome, tc.err
			}
			t.Cleanup(func() { stopRecordedChild = pidstop.StopNamed })
			dir := t.TempDir()
			if !claimHasherRecord(dir) {
				t.Fatalf("claimHasherRecord = false for outcome %v, want true", tc.outcome)
			}
			if _, err := os.Stat(filepath.Join(dir, hasherRecord+".pid")); err != nil {
				t.Fatalf("hasher-server not recorded after outcome %v: %v", tc.outcome, err)
			}
		})
	}
}

// A refused stale hasher-server record makes claimHasherRecord return false and leaves no
// record of this process behind.
func TestClaimHasherRecordRefusedRecordsNothing(t *testing.T) {
	stopRecordedChild = func(string, string) (pidstop.Outcome, error) {
		return pidstop.Refused, errors.New("refused for test")
	}
	t.Cleanup(func() { stopRecordedChild = pidstop.StopNamed })
	dir := t.TempDir()
	if claimHasherRecord(dir) {
		t.Fatal("claimHasherRecord = true after a refused record, want false")
	}
	if _, err := os.Stat(filepath.Join(dir, hasherRecord+".pid")); !os.IsNotExist(err) {
		t.Fatalf("hasher-server recorded after a refusal (stat err %v)", err)
	}
}

// A refused cgminer record makes ensureCGMinerRunning return the refusal before any cgminer
// is started. The refusal must stay wrapped so the caller can see it. The test skips when a
// cgminer is already running on the host, because ensureCGMinerRunning would probe that
// instance and never reach the stop.
func TestEnsureCGMinerRunningRefusedFailsClosed(t *testing.T) {
	if out, err := exec.Command("sh", "-c", "ps | grep cgminer | grep -v grep").Output(); err == nil && len(out) > 0 {
		t.Skip("a cgminer process is running on this host; ensureCGMinerRunning would probe it instead of reaching the stop")
	}
	want := errors.New("cgminer refused for test")
	var stopped []string
	stopRecordedChild = func(_ string, name string) (pidstop.Outcome, error) {
		stopped = append(stopped, name)
		if name == cgminerRecord {
			return pidstop.Refused, want
		}
		return pidstop.NotRecorded, nil
	}
	prevRunDir := *runDir
	*runDir = t.TempDir()
	t.Cleanup(func() {
		stopRecordedChild = pidstop.StopNamed
		*runDir = prevRunDir
	})
	err := ensureCGMinerRunning()
	if !errors.Is(err, want) {
		t.Fatalf("ensureCGMinerRunning = %v, want the wrapped refusal %v", err, want)
	}
	if len(stopped) != 1 || stopped[0] != cgminerRecord {
		t.Fatalf("stop calls = %v, want exactly [%s]", stopped, cgminerRecord)
	}
}
