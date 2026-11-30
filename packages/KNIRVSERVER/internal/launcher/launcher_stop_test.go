package launcher

import (
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"knirv-server/internal/pidstop"
)

// testSleepReaped holds the stopTestSleep children whose exit status a test already
// collected with a raw Wait4. Once the kernel has reaped such a child its pid can be reused,
// so cleanup must not signal it by pid any more.
var testSleepReaped sync.Map // *exec.Cmd -> struct{}

// stopTestSleep returns a harmless sleep command. Only children a test starts itself are
// ever signalled by these tests.
func stopTestSleep(t *testing.T) *exec.Cmd {
	t.Helper()
	bin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skipf("no sleep binary: %v", err)
	}
	cmd := exec.Command(bin, "60")
	t.Cleanup(func() {
		defer testSleepReaped.Delete(cmd)
		if cmd.Process == nil {
			return
		}
		if _, reaped := testSleepReaped.Load(cmd); reaped {
			return // the pid may already belong to another process: never signal it
		}
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return cmd
}

// waitTestSleep is a raw Wait4 on a stopTestSleep child. When the call reports that the
// child exited or was killed, the child is recorded as reaped so cleanup skips it.
func waitTestSleep(cmd *exec.Cmd, ws *syscall.WaitStatus, options int) (int, error) {
	wpid, err := syscall.Wait4(cmd.Process.Pid, ws, options, nil)
	if err == nil && wpid == cmd.Process.Pid && (ws.Exited() || ws.Signaled()) {
		testSleepReaped.Store(cmd, struct{}{})
	}
	return wpid, err
}

// Recorded at spawn by startBackendChild, the child is stopped by killStaleBackend, and
// the record is the only thing that names it.
func TestStaleBackendStopsOwnRecordedChild(t *testing.T) {
	dir := privateRunDir(t)
	cmd := stopTestSleep(t)
	if err := startBackendChild(dir, cmd); err != nil {
		t.Fatalf("startBackendChild: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, backendRecord+".pid")); err != nil {
		t.Fatalf("no backend_server record written at spawn: %v", err)
	}
	killStaleBackend(dir)
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("recorded backend_server child was not stopped")
	}
}

// A record that names some other binary leaves the live child alone.
func TestStaleBackendForeignRecordLeavesChildAlive(t *testing.T) {
	dir := privateRunDir(t)
	cmd := stopTestSleep(t)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	path, err := pidstop.PathFor(dir, backendRecord)
	if err != nil {
		t.Fatal(err)
	}
	if err := pidstop.Record(path, cmd.Process.Pid, "/not/the/recorded/backend_server"); err != nil {
		t.Fatal(err)
	}
	killStaleBackend(dir)
	if err := syscall.Kill(cmd.Process.Pid, 0); err != nil {
		t.Fatal("child with a foreign record was signalled")
	}
}

// Nothing is matched by name: an unrecorded process whose executable is called
// backend_server is not stopped when no record exists.
func TestStaleBackendDoesNotMatchByName(t *testing.T) {
	dir := privateRunDir(t)
	sleepBin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skipf("no sleep binary: %v", err)
	}
	named := filepath.Join(t.TempDir(), "backend_server")
	if err := os.Symlink(sleepBin, named); err != nil {
		t.Skipf("cannot link test binary name: %v", err)
	}
	cmd := exec.Command(named, "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	killStaleBackend(dir)
	if err := syscall.Kill(cmd.Process.Pid, 0); err != nil {
		t.Fatal("unrecorded process named backend_server was signalled")
	}
}

func TestKillStaleBackendRefusedFailsClosed(t *testing.T) {
	want := errors.New("refused for test")
	stopRecordedBackend = func(string, string) (pidstop.Outcome, error) {
		return pidstop.Refused, want
	}
	t.Cleanup(func() { stopRecordedBackend = pidstop.StopNamed })
	if err := killStaleBackend(t.TempDir()); !errors.Is(err, want) {
		t.Fatalf("killStaleBackend refusal = %v, want wrapped %v", err, want)
	}
}

// killTCPPortListenersMain never closes a listener this launcher did not start. The test's
// own in-process listener must still accept connections afterwards.
func TestKillTCPPortListenersDoesNotSignalForeignListener(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("no local listeners: %v", err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	killTCPPortListenersMain(port)
	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("foreign listener on port %d was closed: %v", port, err)
	}
	_ = conn.Close()
}
