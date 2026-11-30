package knirvgateway

import (
	"fmt"
	"net"
	"os/exec"
	"testing"
	"time"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/pidstop"
	"go.uber.org/zap"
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

func TestStaleStopsRecordedChild(t *testing.T) {
	dir := privateRunTempDir(t)
	cmd := staleSleep(t)
	if err := pidstop.RecordCmd(dir, gatewayRecord, cmd); err != nil {
		t.Fatalf("RecordCmd: gatewayRecord: %v", err)
	}
	if err := killStaleGateway(dir); err != nil {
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

func TestStaleForeignRecordLeavesChildAlive(t *testing.T) {
	dir := privateRunTempDir(t)
	cmd := staleSleep(t)
	path, err := pidstop.PathFor(dir, gatewayRecord)
	if err != nil {
		t.Fatal(err)
	}
	if err := pidstop.Record(path, cmd.Process.Pid, "/not/the/recorded/binary"); err != nil {
		t.Fatal(err)
	}
	if err := killStaleGateway(dir); err != nil {
		t.Fatalf("stale stop: %v", err)
	}
	if err := signalProbe(cmd.Process.Pid); err != nil {
		t.Fatal("child with a foreign record was signalled")
	}
}

func TestStaleEmptyDirIsNoop(t *testing.T) {
	if err := killStaleGateway(""); err != nil {
		t.Fatalf("empty dir: %v", err)
	}
}

// A listener this supervisor did not start must never be signalled by releaseTCPPort.
// The test's own in-process listener must still accept connections afterwards.
func TestReleaseTCPPortDoesNotSignalForeignListener(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	releaseTCPPort(port, zap.NewNop())
	conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatalf("foreign listener was closed: %v", err)
	}
	_ = conn.Close()
}
