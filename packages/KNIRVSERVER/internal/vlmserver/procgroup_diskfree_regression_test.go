//go:build !windows

package vlmserver

// Regression tests for mutation survivors found in review (linux only).
// M7: signalProcessGroup must reach a grandchild, not only the child pid.
// M9/diskFree: diskFree must equal the Statfs-derived value for an existing dir.

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// procDead reports whether pid is gone or a zombie (a zombie has already exited).
func procDead(pid int) bool {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return true
	}
	// state is the field after the ")" that closes the comm name.
	s := string(b)
	i := strings.LastIndex(s, ")")
	if i < 0 || i+2 >= len(s) {
		return false
	}
	return s[i+2] == 'Z' || s[i+2] == 'X'
}

func TestSignalProcessGroupKillsGrandchild(t *testing.T) {
	cmd := exec.Command("sh", "-c", "sleep 60 & echo $!; wait")
	cmd.SysProcAttr = newProcessGroupAttr()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); _ = cmd.Wait() })

	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		t.Fatalf("read grandchild pid: %v", err)
	}
	grand, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		t.Fatalf("parse grandchild pid %q: %v", line, err)
	}

	if err := signalProcessGroup(cmd.Process.Pid, syscall.SIGKILL); err != nil {
		t.Fatalf("signalProcessGroup: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for !procDead(grand) {
		if time.Now().After(deadline) {
			t.Fatalf("grandchild %d still alive after group SIGKILL: signalProcessGroup did not reach the group", grand)
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = cmd.Wait()
}

func TestDiskFreeMatchesStatfs(t *testing.T) {
	dir := t.TempDir()
	var before, after syscall.Statfs_t
	if err := syscall.Statfs(dir, &before); err != nil {
		t.Skipf("statfs unavailable: %v", err)
	}
	got := diskFree(dir)
	if err := syscall.Statfs(dir, &after); err != nil {
		t.Fatal(err)
	}
	lo := before.Bavail * uint64(before.Bsize)
	hi := after.Bavail * uint64(after.Bsize)
	if lo > hi {
		lo, hi = hi, lo
	}
	if got < lo || got > hi {
		t.Fatalf("diskFree(%s) = %d, want between sampled Bavail*Bsize values %d and %d", dir, got, lo, hi)
	}
	if got == 0 {
		t.Fatalf("diskFree returned 0 for an existing dir on linux")
	}
}

func TestDiskFreeFallsBackToRootForMissingPath(t *testing.T) {
	var before, after syscall.Statfs_t
	if err := syscall.Statfs("/", &before); err != nil {
		t.Skipf("statfs / unavailable: %v", err)
	}
	got := diskFree("/definitely/not/a/real/path/validator")
	if err := syscall.Statfs("/", &after); err != nil {
		t.Fatal(err)
	}
	lo := before.Bavail * uint64(before.Bsize)
	hi := after.Bavail * uint64(after.Bsize)
	if lo > hi {
		lo, hi = hi, lo
	}
	if got < lo || got > hi {
		t.Fatalf("diskFree(missing) = %d, want between sampled root fs values %d and %d", got, lo, hi)
	}
}
