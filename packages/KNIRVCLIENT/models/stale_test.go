package models

import (
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"

	"knirv-installer/internal/pidstop"
)

// staleSleep starts a harmless child owned by this test. Only the test's own children
// are signalled by these tests.
func staleSleep(t *testing.T) *exec.Cmd {
	t.Helper()
	bin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skipf("no sleep binary: %v", err)
	}
	cmd := exec.Command(bin, "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return cmd
}

func TestStaleModelsStopsRecordedChild(t *testing.T) {
	dir := t.TempDir()
	// t.TempDir subdirectories take the umask (0775 here); the run dir check needs 0700.
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := staleSleep(t)
	if err := pidstop.RecordCmd(dir, modelsRecord, cmd); err != nil {
		t.Fatalf("RecordCmd: %v", err)
	}
	if err := killStaleModels(dir); err != nil {
		t.Fatalf("stale stop: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("recorded child was not stopped")
	}
}

func TestStaleModelsForeignRecordLeavesChildAlive(t *testing.T) {
	dir := t.TempDir()
	// t.TempDir subdirectories take the umask (0775 here); the run dir check needs 0700.
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := staleSleep(t)
	path, err := pidstop.PathFor(dir, modelsRecord)
	if err != nil {
		t.Fatal(err)
	}
	if err := pidstop.Record(path, cmd.Process.Pid, "/not/the/recorded/binary"); err != nil {
		t.Fatal(err)
	}
	if err := killStaleModels(dir); err != nil {
		t.Fatalf("stale stop: %v", err)
	}
	if err := syscall.Kill(cmd.Process.Pid, 0); err != nil {
		t.Fatal("child with a foreign record was signalled")
	}
}
