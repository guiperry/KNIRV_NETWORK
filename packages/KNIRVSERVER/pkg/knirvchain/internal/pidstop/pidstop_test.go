//go:build !windows

package pidstop

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// startRecordedSleep starts a child this test owns, records it with RecordCmd and reaps
// it in the background. done closes once the child has been reaped. Cleanup kills the
// child by its literal pid if the test has not already stopped it.
func startRecordedSleep(t *testing.T, runDir, name string) (*exec.Cmd, <-chan struct{}, string) {
	t.Helper()
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot start sleep: %v", err)
	}
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-done
	})
	if err := RecordCmd(runDir, name, cmd); err != nil {
		t.Fatalf("RecordCmd: %v", err)
	}
	path, err := PathFor(runDir, name)
	if err != nil {
		t.Fatal(err)
	}
	return cmd, done, path
}

// TestStopRecordedStopsOwnChildWithSIGTERM covers killSignal end to end: the recorded child
// is stopped by SIGTERM (not SIGKILL) and its pid file is removed.
func TestStopRecordedStopsOwnChildWithSIGTERM(t *testing.T) {
	cmd, done, path := startRecordedSleep(t, privateRunTempDir(t), "child")
	out, err := StopRecorded(path, DefaultOps())
	if err != nil {
		t.Fatalf("StopRecorded error: %v", err)
	}
	if out != Stopped {
		t.Fatalf("outcome = %d, want Stopped (SIGTERM ends sleep)", out)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("child still running after StopRecorded")
	}
	ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus)
	if !ok || !ws.Signaled() || ws.Signal() != syscall.SIGTERM {
		t.Fatalf("child exit = %v, want killed by SIGTERM", cmd.ProcessState)
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("pid file kept after a stop: %v", err)
	}
}

// TestStopRecordedNeverSignalsAForeignPid: a record whose binary does not match the live
// process at that pid is stale. Nothing is signalled and the file is removed.
func TestStopRecordedNeverSignalsAForeignPid(t *testing.T) {
	cmd, done, _ := startRecordedSleep(t, privateRunTempDir(t), "foreign")
	path := filepath.Join(privateRunTempDir(t), "foreign.pid")
	if err := Record(path, cmd.Process.Pid, "/not/the/binary/this/child/runs"); err != nil {
		t.Fatalf("Record: %v", err)
	}
	out, err := StopRecorded(path, DefaultOps())
	if err != nil {
		t.Fatalf("StopRecorded error: %v", err)
	}
	if out != Stale {
		t.Fatalf("outcome = %d, want Stale", out)
	}
	select {
	case <-done:
		t.Fatal("a pid that is not the recorded binary was signalled")
	default:
	}
	if err := syscall.Kill(cmd.Process.Pid, 0); err != nil {
		t.Fatalf("child was signalled: %v", err)
	}
}
