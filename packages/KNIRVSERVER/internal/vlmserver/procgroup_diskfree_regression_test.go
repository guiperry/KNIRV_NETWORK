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

const (
	diskFreeSampleAttempts        = 3
	diskFreeSampleToleranceBlocks = 8
)

func sampleBlockSize(before, after syscall.Statfs_t) uint64 {
	if uint64(after.Bsize) > uint64(before.Bsize) {
		return uint64(after.Bsize)
	}
	return uint64(before.Bsize)
}

func diskFreeWithinSample(got, first, second, tol uint64) bool {
	lo, hi := first, second
	if lo > hi {
		lo, hi = hi, lo
	}
	if got >= lo && got <= hi {
		return true
	}
	if got < lo {
		return lo-got <= tol
	}
	return got-hi <= tol
}

func TestDiskFreeMatchesStatfs(t *testing.T) {
	dir := t.TempDir()
	lastGot, lastLo, lastHi, lastTol := uint64(0), uint64(0), uint64(0), uint64(0)
	for attempt := 0; attempt < diskFreeSampleAttempts; attempt++ {
		var before, after syscall.Statfs_t
		if err := syscall.Statfs(dir, &before); err != nil {
			t.Skipf("statfs unavailable: %v", err)
		}
		lastGot = diskFree(dir)
		if err := syscall.Statfs(dir, &after); err != nil {
			t.Fatal(err)
		}
		lastLo = before.Bavail * uint64(before.Bsize)
		lastHi = after.Bavail * uint64(after.Bsize)
		lastTol = uint64(diskFreeSampleToleranceBlocks) * sampleBlockSize(before, after)
		if diskFreeWithinSample(lastGot, lastLo, lastHi, lastTol) {
			if lastGot == 0 {
				t.Fatalf("diskFree returned 0 for an existing dir on linux")
			}
			return
		}
	}
	t.Fatalf("diskFree(%s) = %d, want between sampled Bavail*Bsize values %d and %d (+/- %d blocks after %d samples)", dir, lastGot, lastLo, lastHi, diskFreeSampleToleranceBlocks, diskFreeSampleAttempts)
}

func TestDiskFreeFallsBackToRootForMissingPath(t *testing.T) {
	lastGot, lastLo, lastHi, lastTol := uint64(0), uint64(0), uint64(0), uint64(0)
	for attempt := 0; attempt < diskFreeSampleAttempts; attempt++ {
		var before, after syscall.Statfs_t
		if err := syscall.Statfs("/", &before); err != nil {
			t.Skipf("statfs / unavailable: %v", err)
		}
		lastGot = diskFree("/definitely/not/a/real/path/validator")
		if err := syscall.Statfs("/", &after); err != nil {
			t.Fatal(err)
		}
		lastLo = before.Bavail * uint64(before.Bsize)
		lastHi = after.Bavail * uint64(after.Bsize)
		lastTol = uint64(diskFreeSampleToleranceBlocks) * sampleBlockSize(before, after)
		if diskFreeWithinSample(lastGot, lastLo, lastHi, lastTol) {
			return
		}
	}
	t.Fatalf("diskFree(missing) = %d, want between sampled root fs values %d and %d (+/- %d blocks after %d samples)", lastGot, lastLo, lastHi, diskFreeSampleToleranceBlocks, diskFreeSampleAttempts)
}

func TestDiskFreeWithinSampleBounds(t *testing.T) {
	const bs = uint64(4096)
	tol := uint64(8) * bs
	lo, hi := uint64(100)*bs, uint64(200)*bs
	cases := []struct {
		name string
		got  uint64
		want bool
	}{
		{"inside", lo + bs, true},
		{"at lo", lo, true},
		{"at hi", hi, true},
		{"lo minus tol", lo - tol, true},
		{"lo minus tol minus 1", lo - tol - 1, false},
		{"hi plus tol", hi + tol, true},
		{"hi plus tol plus 1", hi + tol + 1, false},
		{"zero", 0, false},
		{"100 blocks above hi", hi + 100*bs, false},
		{"100 blocks below lo", lo - 100*bs, false},
	}
	for _, c := range cases {
		if got := diskFreeWithinSample(c.got, lo, hi, tol); got != c.want {
			t.Errorf("%s: diskFreeWithinSample(%d) = %v, want %v", c.name, c.got, got, c.want)
		}
		if got := diskFreeWithinSample(c.got, hi, lo, tol); got != c.want {
			t.Errorf("%s (swapped samples): got %v, want %v", c.name, got, c.want)
		}
	}
}
