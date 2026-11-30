//go:build !windows

package pidstop

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// startOwnedSleep starts a harmless child that this test owns. Only this pid is ever
// signalled by these tests. The caller must Wait or Kill it.
func startOwnedSleep(t *testing.T) *exec.Cmd {
	t.Helper()
	bin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skipf("no sleep binary: %v", err)
	}
	cmd := exec.Command(bin, "60")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start sleep: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return cmd
}

// alive reports whether pid is still a running process. A signalled child that has not
// been reaped is a zombie: it has no cmdline, so it counts as not alive. Signal 0 never
// changes the process.
func alive(pid int) bool {
	if syscall.Kill(pid, 0) != nil {
		return false
	}
	_, ok := procArgv0(pid)
	return ok
}

func TestRecordCmdThenStopNamedStopsOwnChild(t *testing.T) {
	dir := t.TempDir()
	cmd := startOwnedSleep(t)
	if err := RecordCmd(dir, "child", cmd); err != nil {
		t.Fatalf("RecordCmd: %v", err)
	}
	out, err := StopNamed(dir, "child")
	if err != nil {
		t.Fatalf("StopNamed: %v", err)
	}
	if out != Stopped && out != Killed {
		t.Fatalf("outcome = %v, want Stopped or Killed", out)
	}
	waitErr := make(chan error, 1)
	go func() { waitErr <- cmd.Wait() }()
	select {
	case err := <-waitErr:
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			t.Fatalf("Wait = %v, want an exit error from the signal", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("owned child did not exit after StopNamed")
	}
	if _, err := PathFor(dir, "child"); err != nil {
		t.Fatal(err)
	}
	if _, err := StopNamed(dir, "child"); err != nil {
		t.Fatal(err)
	}
}

func TestStopNamedWithoutRecordSignalsNothing(t *testing.T) {
	cmd := startOwnedSleep(t)
	out, err := StopNamed(t.TempDir(), "absent")
	if err != nil {
		t.Fatalf("StopNamed: %v", err)
	}
	if out != NotRecorded {
		t.Fatalf("outcome = %v, want NotRecorded", out)
	}
	if !alive(cmd.Process.Pid) {
		t.Fatal("unrecorded child was signalled")
	}
}

func TestStopNamedForeignRecordLeavesChildAlive(t *testing.T) {
	dir := t.TempDir()
	cmd := startOwnedSleep(t)
	path, err := PathFor(dir, "foreign")
	if err != nil {
		t.Fatal(err)
	}
	// The pid is live, but its argv[0] is not the recorded binary.
	if err := Record(path, cmd.Process.Pid, "/not/the/recorded/binary"); err != nil {
		t.Fatalf("Record: %v", err)
	}
	out, err := StopNamed(dir, "foreign")
	if err != nil {
		t.Fatalf("StopNamed: %v", err)
	}
	if out != Stale {
		t.Fatalf("outcome = %v, want Stale", out)
	}
	if !alive(cmd.Process.Pid) {
		t.Fatal("process with a foreign record was signalled")
	}
}

func TestStopNamedDeadChildRecordIsStale(t *testing.T) {
	dir := t.TempDir()
	cmd := startOwnedSleep(t)
	path, _ := PathFor(dir, "dead")
	if err := Record(path, cmd.Process.Pid, cmd.Args[0]); err != nil {
		t.Fatalf("Record: %v", err)
	}
	// The child exits and is reaped by this test, so the record names a dead pid.
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	out, err := StopNamed(dir, "dead")
	if err != nil {
		t.Fatalf("StopNamed: %v", err)
	}
	if out != Stale {
		t.Fatalf("outcome = %v, want Stale for a reaped child", out)
	}
}

func TestStopNamedNeverSignalsSelf(t *testing.T) {
	dir := t.TempDir()
	if err := RecordSelf(dir, "self"); err != nil {
		t.Fatalf("RecordSelf: %v", err)
	}
	out, err := StopNamed(dir, "self")
	if err != nil {
		t.Fatalf("StopNamed: %v", err)
	}
	if out != Stale {
		t.Fatalf("outcome = %v, want Stale: the caller must never signal itself", out)
	}
	if _, statErr := PathFor(dir, "self"); statErr != nil {
		t.Fatal(statErr)
	}
}

func TestRecordCmdRejectsUnstartedAndBadNames(t *testing.T) {
	dir := t.TempDir()
	if err := RecordCmd(dir, "x", nil); err == nil {
		t.Error("RecordCmd(nil) accepted")
	}
	if err := RecordCmd(dir, "x", exec.Command("sleep", "1")); err == nil {
		t.Error("RecordCmd on an unstarted command accepted")
	}
	for _, name := range []string{"", ".", "..", "a/b"} {
		if _, err := StopNamed(dir, name); err == nil {
			t.Errorf("StopNamed(%q) accepted", name)
		}
		if err := RecordSelf(dir, name); err == nil {
			t.Errorf("RecordSelf(%q) accepted", name)
		}
	}
	if got := filepath.Dir(mustPath(t, dir, "ok")); got != dir {
		t.Errorf("record dir = %q, want %q", got, dir)
	}
}

func mustPath(t *testing.T, dir, name string) string {
	t.Helper()
	p, err := PathFor(dir, name)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// A script with a shebang execs an interpreter, so the kernel shows the interpreter's
// argv[0], not the script path. The record must name what /proc shows, and the stop
// must still reach the process.
func TestRecordCmdScriptRecordsInterpreterAndStops(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skipf("no sh: %v", err)
	}
	dir := t.TempDir()
	script := filepath.Join(dir, "wait.sh")
	if err := os.WriteFile(script, []byte("#!"+sh+"\nexec sleep 60\n"), 0700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(script)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start script: %v", err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	if err := RecordCmd(dir, "script", cmd); err != nil {
		t.Fatalf("RecordCmd on a script: %v", err)
	}
	out, err := StopNamed(dir, "script")
	if err != nil {
		t.Fatalf("StopNamed: %v", err)
	}
	if out != Stopped && out != Killed {
		t.Fatalf("outcome = %v, want Stopped or Killed", out)
	}
}

// Stops are by recorded pid only. An unrecorded process whose name matches the stop's
// name is never signalled, even when it is a child this test owns.
func TestStopNamedNeverMatchesByName(t *testing.T) {
	cmd := startOwnedSleep(t)
	out, err := StopNamed(t.TempDir(), "sleep")
	if err != nil {
		t.Fatalf("StopNamed: %v", err)
	}
	if out != NotRecorded {
		t.Fatalf("outcome = %v, want NotRecorded", out)
	}
	if !alive(cmd.Process.Pid) {
		t.Fatal("an unrecorded process was signalled by name")
	}
}
