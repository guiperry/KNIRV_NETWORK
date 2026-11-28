//go:build !windows

package bridge

import (
	"os/exec"
	"syscall"
	"testing"
	"time"
)

// TestStopOrphanSendsSIGTERMFirst: stopOrphan must ask the process to exit with SIGTERM.
// The child is one this test starts and reaps itself, so the wait status shows the signal.
func TestStopOrphanSendsSIGTERMFirst(t *testing.T) {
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

	stopOrphan(cmd.Process)

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("orphan still running after stopOrphan")
	}
	ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus)
	if !ok || !ws.Signaled() || ws.Signal() != syscall.SIGTERM {
		t.Fatalf("orphan exit = %v, want killed by SIGTERM", cmd.ProcessState)
	}
}
