//go:build !windows

package bridge

import (
	"errors"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"testing"
	"time"

	"go.uber.org/zap"
)

// startOwnedSleep starts a child this test owns and reaps it in the background.
func startOwnedSleep(t *testing.T) (*exec.Cmd, <-chan struct{}) {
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
	return cmd, done
}

// TestKillStaleProcessRefusalKeepsPIDFileAndSignalsNothing: when the liveness check cannot
// answer, the orphan is neither signalled nor forgotten. The pid file must stay.
func TestKillStaleProcessRefusalKeepsPIDFileAndSignalsNothing(t *testing.T) {
	saved := orphanLiveness
	t.Cleanup(func() { orphanLiveness = saved })
	orphanLiveness = func(*os.Process) (bool, error) { return false, errors.New("no liveness check") }

	cmd, done := startOwnedSleep(t)
	h := &Homeserver{cfg: Config{DataDir: t.TempDir()}, logger: zap.NewNop()}
	if err := os.WriteFile(h.pidFilePath(), []byte(strconv.Itoa(cmd.Process.Pid)+"\n"), 0600); err != nil {
		t.Fatal(err)
	}

	h.killStaleProcess()

	if _, err := os.Stat(h.pidFilePath()); err != nil {
		t.Fatalf("pid file removed on refusal: %v", err)
	}
	select {
	case <-done:
		t.Fatal("orphan was signalled on refusal")
	case <-time.After(100 * time.Millisecond):
	}
	if err := syscall.Kill(cmd.Process.Pid, 0); err != nil {
		t.Fatalf("orphan was signalled on refusal: %v", err)
	}
}

// TestKillStaleProcessRemovesRecordOfDeadPID: a dead orphan's pid file is removed.
func TestKillStaleProcessRemovesRecordOfDeadPID(t *testing.T) {
	saved := orphanLiveness
	t.Cleanup(func() { orphanLiveness = saved })
	orphanLiveness = func(*os.Process) (bool, error) { return false, nil }

	h := &Homeserver{cfg: Config{DataDir: t.TempDir()}, logger: zap.NewNop()}
	if err := os.WriteFile(h.pidFilePath(), []byte("4242\n"), 0600); err != nil {
		t.Fatal(err)
	}
	h.killStaleProcess()
	if _, err := os.Stat(h.pidFilePath()); !os.IsNotExist(err) {
		t.Fatalf("pid file of a dead orphan kept: %v", err)
	}
}
