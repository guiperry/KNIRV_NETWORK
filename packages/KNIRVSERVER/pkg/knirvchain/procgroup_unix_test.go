//go:build !windows

package knirvchain

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// killProcessGroup must reach a grandchild: the agent runs helpers in its own group, and a
// kill of the leader alone would leave them behind.
func TestKillProcessGroupReachesGrandchild(t *testing.T) {
	cmd := exec.Command("sh", "-c", "sleep 60 & echo $!; wait")
	cmd.SysProcAttr = newProcessGroupAttr()
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = killProcessGroup(cmd.Process.Pid); _ = cmd.Wait() })
	buf := make([]byte, 32)
	n, _ := out.Read(buf)
	grand, err := strconv.Atoi(strings.TrimSpace(string(buf[:n])))
	if err != nil || grand <= 0 {
		t.Fatalf("grandchild pid %q: %v", buf[:n], err)
	}
	if err := killProcessGroup(cmd.Process.Pid); err != nil {
		t.Fatalf("killProcessGroup: %v", err)
	}
	_ = cmd.Wait()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(grand, 0); err != nil {
			return
		}
		// A killed child may linger as a zombie until its parent reaps it; check its state.
		if b, rerr := os.ReadFile("/proc/" + strconv.Itoa(grand) + "/stat"); rerr == nil && strings.Contains(string(b), ") Z") {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("grandchild survived killProcessGroup")
}
