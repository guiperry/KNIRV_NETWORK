package models

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"time"
)

// fakeDaemonBinary writes a stand-in for the embedded KNIRVMODELS binary. It creates the
// socket the manager waits for, then stays alive until the manager stops it.
func fakeDaemonBinary(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake daemon is a POSIX shell script")
	}
	path := filepath.Join(t.TempDir(), "knirvmodels-fake")
	script := "#!/bin/sh\n: > \"$KNIRV_MODELS_SOCKET_PATH\"\nexec sleep 300\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake daemon: %v", err)
	}
	return path
}

// isolateEmbeddedDaemon points the daemon at temp directories and a fake binary, and
// stops whatever the test started, so no test touches the real app data dir.
func isolateEmbeddedDaemon(t *testing.T, binary string) {
	t.Helper()
	t.Setenv("KNIRV_APP_DATA_DIR", t.TempDir())
	t.Setenv("KNIRV_MODELS_BINARY_PATH", binary)
	t.Cleanup(func() { _ = StopEmbeddedDaemon(context.Background()) })
}

func embeddedDaemonPID(t *testing.T) int {
	t.Helper()
	embeddedDaemon.mu.Lock()
	defer embeddedDaemon.mu.Unlock()
	if embeddedDaemon.mgr == nil {
		t.Fatal("no embedded daemon handle after a successful start")
	}
	return embeddedDaemon.mgr.GetPID()
}

func TestEmbeddedDaemonStopWithoutStartIsNoop(t *testing.T) {
	isolateEmbeddedDaemon(t, "/nonexistent/knirvmodels")
	if err := StopEmbeddedDaemon(context.Background()); err != nil {
		t.Fatalf("stop before any start: want nil, got %v", err)
	}
	if EmbeddedDaemonRunning() {
		t.Fatal("daemon reported running before any start")
	}
}

func TestEmbeddedDaemonStartStopRoundTrip(t *testing.T) {
	isolateEmbeddedDaemon(t, fakeDaemonBinary(t))
	ctx := context.Background()

	if err := StartEmbeddedDaemon(ctx, nil); err != nil {
		t.Fatalf("first start: %v", err)
	}
	if !EmbeddedDaemonRunning() {
		t.Fatal("daemon not running after start")
	}
	pid := embeddedDaemonPID(t)
	if pid <= 0 {
		t.Fatalf("daemon pid = %d, want a live process", pid)
	}

	// A second start while running is a no-op: same process, no new spawn.
	if err := StartEmbeddedDaemon(ctx, nil); err != nil {
		t.Fatalf("second start: %v", err)
	}
	if got := embeddedDaemonPID(t); got != pid {
		t.Fatalf("second start spawned a new process: pid %d -> %d", pid, got)
	}

	if err := StopEmbeddedDaemon(ctx); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if EmbeddedDaemonRunning() {
		t.Fatal("daemon still reported running after stop")
	}

	// The process is gone: signal 0 to the stopped child must fail.
	proc, err := os.FindProcess(pid)
	if err != nil {
		t.Fatalf("find process %d: %v", pid, err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for proc.Signal(syscall.Signal(0)) == nil {
		if time.Now().After(deadline) {
			t.Fatalf("daemon process %d still alive 5s after stop", pid)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestEmbeddedDaemonStartWithoutBinaryReportsError(t *testing.T) {
	isolateEmbeddedDaemon(t, "/nonexistent/knirvmodels")
	if err := StartEmbeddedDaemon(context.Background(), nil); err == nil {
		t.Fatal("start with no daemon binary: want an error, got nil")
	}
	if EmbeddedDaemonRunning() {
		t.Fatal("daemon reported running after a failed start")
	}
	if err := StopEmbeddedDaemon(context.Background()); err != nil {
		t.Fatalf("stop after a failed start: want nil, got %v", err)
	}
}
