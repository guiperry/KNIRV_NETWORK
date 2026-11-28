//go:build !windows

package knirvulora

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// signalGroup must reach a grandchild: ulorad may run Python engines in its own group.
func TestSignalGroupReachesGrandchild(t *testing.T) {
	cmd := exec.Command("sh", "-c", "sleep 60 & echo $!; wait")
	cmd.SysProcAttr = newProcessGroupAttr()
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = signalGroup(cmd.Process.Pid, syscall.SIGKILL); _ = cmd.Wait() })
	buf := make([]byte, 32)
	n, _ := out.Read(buf)
	grand, err := strconv.Atoi(strings.TrimSpace(string(buf[:n])))
	if err != nil || grand <= 0 {
		t.Fatalf("grandchild pid %q: %v", buf[:n], err)
	}
	if err := signalGroup(cmd.Process.Pid, syscall.SIGTERM); err != nil {
		t.Fatalf("signalGroup: %v", err)
	}
	_ = cmd.Wait()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(grand, 0); err != nil {
			return
		}
		if b, rerr := os.ReadFile("/proc/" + strconv.Itoa(grand) + "/stat"); rerr == nil && strings.Contains(string(b), ") Z") {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("grandchild survived signalGroup")
}
