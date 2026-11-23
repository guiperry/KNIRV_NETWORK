package knirvagent

import (
	"os/exec"
	"syscall"
	"testing"
	"time"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVAGENT/internal/pidstop"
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

const staleSock = "/tmp/knirv-test-agent.sock" // a name only; no socket is created

func TestStaleAgentStopsRecordedChild(t *testing.T) {
	dir := t.TempDir()
	cmd := staleSleep(t)
	if err := pidstop.RecordCmd(dir, agentRecordName(staleSock), cmd); err != nil {
		t.Fatalf("RecordCmd: %v", err)
	}
	if err := killStaleAgent(dir, staleSock); err != nil {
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

func TestStaleAgentForeignRecordLeavesChildAlive(t *testing.T) {
	dir := t.TempDir()
	cmd := staleSleep(t)
	path, err := pidstop.PathFor(dir, agentRecordName(staleSock))
	if err != nil {
		t.Fatal(err)
	}
	if err := pidstop.Record(path, cmd.Process.Pid, "/not/the/recorded/binary"); err != nil {
		t.Fatal(err)
	}
	if err := killStaleAgent(dir, staleSock); err != nil {
		t.Fatalf("stale stop: %v", err)
	}
	if err := syscall.Kill(cmd.Process.Pid, 0); err != nil {
		t.Fatal("child with a foreign record was signalled")
	}
}

func TestStaleAgentRecordNameIsPlainAndStable(t *testing.T) {
	a, b := agentRecordName("/x/a.sock"), agentRecordName("/x/b.sock")
	if a == b || a != agentRecordName("/x/a.sock") {
		t.Fatalf("names %q %q: want stable and distinct per socket", a, b)
	}
	if _, err := pidstop.PathFor(t.TempDir(), a); err != nil {
		t.Fatalf("record name %q rejected: %v", a, err)
	}
}
