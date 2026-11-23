package launcher

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"knirv-server/internal/knirvbao"
)

// countingBao is a baoManager fake that counts Stop calls, so a test can see how many times
// the shutdown path stopped OpenBao.
type countingBao struct {
	stops int
}

func (b *countingBao) Start(context.Context) error { return nil }
func (b *countingBao) Stop(context.Context) error  { b.stops++; return nil }
func (b *countingBao) Health() knirvbao.Status     { return knirvbao.Status{} }
func (b *countingBao) Socket() string              { return "" }

// A run dir that is a symbolic link is refused before the child exists.
func TestStartBackendChildSymlinkRunDirRefusedBeforeStart(t *testing.T) {
	real := privateRunDir(t)
	link := filepath.Join(t.TempDir(), "run")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}
	cmd := stopTestSleep(t)
	if err := startBackendChild(link, cmd); err == nil {
		t.Fatal("startBackendChild accepted a symlinked run dir")
	}
	if cmd.Process != nil {
		t.Fatalf("a child was spawned for a symlinked run dir (pid %d)", cmd.Process.Pid)
	}
}

// A run dir that does not exist yet is not refused by the pre-start check: RecordCmd creates
// it (0700) after the start, so a first run still works.
func TestStartBackendChildMissingRunDirStillStarts(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "run")
	cmd := stopTestSleep(t)
	if err := startBackendChild(dir, cmd); err != nil {
		t.Fatalf("startBackendChild refused a missing run dir: %v", err)
	}
	if cmd.Process == nil {
		t.Fatal("no child started for a missing run dir")
	}
}

// stopAfterFailedStart runs the shutdown path exactly once: OpenBao, the one service this
// fake can observe, is stopped once and not twice.
func TestStopAfterFailedStartStopsOnce(t *testing.T) {
	fb := &countingBao{}
	app := &ServerApp{bao: fb}
	app.stopAfterFailedStart(errors.New("startBackend refused"))
	if fb.stops != 1 {
		t.Fatalf("OpenBao stopped %d times after a failed start, want exactly 1", fb.stops)
	}
}

// Start returns the startup error unchanged and runs the cleanup once. The port is held by
// a listener this test owns, so Start fails in its first step, before any service starts.
// The cleanup must still run exactly once through the failure defer, and the error must
// still come back to the caller.
func TestStartFailureRunsCleanupOnceAndReturnsError(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port

	fb := &countingBao{}
	app := &ServerApp{config: &Config{Port: port, Testnet: true}, bao: fb}
	if err := app.Start(); err == nil {
		t.Fatal("Start succeeded although the port was held")
	}
	if fb.stops != 1 {
		t.Fatalf("cleanup stopped OpenBao %d times after a failed Start, want exactly 1", fb.stops)
	}
}

// vErrBao is a baoManager whose Stop fails, so a test can check that a cleanup error never
// replaces the startup error.
type vErrBao struct{ stops int }

func (b *vErrBao) Start(context.Context) error { return nil }
func (b *vErrBao) Stop(context.Context) error  { b.stops++; return errors.New("bao stop failed") }
func (b *vErrBao) Health() knirvbao.Status     { return knirvbao.Status{} }
func (b *vErrBao) Socket() string              { return "" }

// Start returns the startup error itself, and a failing cleanup step is only logged. The port
// is held by a listener this test owns, so Start fails before any service starts; OpenBao's
// Stop fails during the cleanup and must not replace the error the caller gets back.
func TestStartFailureCleanupErrorDoesNotMaskStartError(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port

	fb := &vErrBao{}
	app := &ServerApp{config: &Config{Port: port, Testnet: true}, bao: fb}
	err = app.Start()
	want := fmt.Sprintf("port %d is still in use", port)
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("Start error = %v, want it to contain %q", err, want)
	}
	if strings.Contains(err.Error(), "bao stop failed") {
		t.Fatalf("cleanup error replaced the startup error: %v", err)
	}
	if fb.stops != 1 {
		t.Fatalf("OpenBao stopped %d times after a failed Start, want exactly 1", fb.stops)
	}
}

// F3 (V9): the shutdown path a failed start takes also stops the local inference it began. The
// fake cancel stands in for the MiniCPM supervisor, so no process is started.
func TestStopAfterFailedStartStopsLocalInference(t *testing.T) {
	cancels := 0
	app := &ServerApp{bao: &countingBao{}, vlmCancel: func() { cancels++ }}
	app.stopAfterFailedStart(errors.New("startBackend refused"))
	if cancels != 1 {
		t.Fatalf("local inference cancelled %d times after a failed start, want exactly 1", cancels)
	}
}

// A run dir that exists as a regular file is refused before the child exists.
func TestStartBackendChildFileRunDirRefusedBeforeStart(t *testing.T) {
	f := filepath.Join(t.TempDir(), "notadir")
	if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := stopTestSleep(t)
	if err := startBackendChild(f, cmd); err == nil {
		t.Fatal("startBackendChild accepted a regular file as run dir")
	}
	if cmd.Process != nil {
		t.Fatalf("a child was spawned for a file run dir (pid %d)", cmd.Process.Pid)
	}
}

// A failed start whose shutdown runs on an app where nothing started must not panic.
func TestStopAfterFailedStartNilSafe(t *testing.T) {
	(&ServerApp{}).stopAfterFailedStart(errors.New("startup failed early"))
}

// F2 (V5): a backend that ignores SIGTERM is SIGKILLed after the 30 s grace period. The child
// sets its SIGTERM trap, then writes a ready file, so the test cannot signal it before the trap
// is in place. The run dir is stubbed, so the record cleanup never touches the real app data dir.
func TestStopBackendEscalatesToSIGKILLAfterGrace(t *testing.T) {
	if testing.Short() {
		t.Skip("waits the 30 s backend grace period")
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skipf("no sh binary: %v", err)
	}
	stubRunDir(t, func() (string, error) { return privateRunDir(t), nil })

	ready := filepath.Join(t.TempDir(), "ready")
	cmd := exec.Command(sh, "-c", `trap "" TERM; touch "$1"; while :; do sleep 1; done`, "sh", ready)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start child: %v", err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
		}
	})
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("child never set its SIGTERM trap")
		}
		time.Sleep(20 * time.Millisecond)
	}

	app := &ServerApp{backendCmd: cmd}
	began := time.Now()
	app.stopBackend()
	elapsed := time.Since(began)

	if elapsed < 29*time.Second {
		t.Fatalf("stopBackend returned after %v; the child ignored SIGTERM, so the 30 s grace period was skipped", elapsed)
	}
	if cmd.ProcessState == nil {
		t.Fatal("stopBackend returned without reaping the child")
	}
	ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus)
	if !ok || !ws.Signaled() || ws.Signal() != syscall.SIGKILL {
		t.Fatalf("child wait status %v; want death by SIGKILL after the grace period", cmd.ProcessState)
	}
}
