//go:build !windows

package knirvgateway

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// procAliveUnix reports whether pid is a live, non-zombie process, read from /proc.
func procAliveUnix(pid int) bool {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	end := strings.LastIndex(string(b), ")")
	if end < 0 {
		return false
	}
	fields := strings.Fields(string(b)[end+1:])
	return len(fields) > 0 && fields[0] != "Z"
}

// killProcessGroup must reach a grandchild: the gateway runs helpers in the child's own
// process group, and a kill of the leader alone would leave them running. The shell leader
// and the grandchild are both started and reaped by literal pid; cleanup kills them by pid.
func TestKillProcessGroupReachesGrandchild(t *testing.T) {
	pf := filepath.Join(t.TempDir(), "gpid")
	cmd := exec.Command("sh", "-c", `sleep 30 & echo $! > "$1"; wait`, "sh", pf)
	cmd.SysProcAttr = newProcessGroupAttr()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	leader := cmd.Process.Pid
	waited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(waited) }()

	var grand int
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && grand == 0 {
		b, _ := os.ReadFile(pf)
		if n, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && n > 0 {
			grand = n
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Cleanup(func() {
		if grand > 0 && procAliveUnix(grand) {
			_ = syscall.Kill(grand, syscall.SIGKILL)
		}
		_ = syscall.Kill(leader, syscall.SIGKILL)
		<-waited
	})
	if grand == 0 {
		t.Fatal("grandchild pid never written")
	}

	if err := killProcessGroup(leader); err != nil {
		t.Fatalf("killProcessGroup: %v", err)
	}
	select {
	case <-waited:
	case <-time.After(3 * time.Second):
		t.Fatal("group kill did not end the child shell")
	}
	poll := time.Now().Add(3 * time.Second)
	for procAliveUnix(grand) {
		if time.Now().After(poll) {
			t.Fatal("grandchild survived killProcessGroup")
		}
		time.Sleep(50 * time.Millisecond)
	}
}
