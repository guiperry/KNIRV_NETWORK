package knirvgraph

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// f7Child is a process the test started itself. done is closed when it exits.
type f7Child struct {
	cmd  *exec.Cmd
	done chan struct{}
}

// f7CopyNamed copies a system binary to a file called name, so the child's kernel
// name (/proc/<pid>/comm) is name. The copy lives in the test's own temp dir.
func f7CopyNamed(t *testing.T, src, name string) string {
	t.Helper()
	dst := filepath.Join(t.TempDir(), name)
	b, err := os.ReadFile(src)
	if err != nil {
		t.Skipf("cannot read %s: %v", src, err)
	}
	if err := os.WriteFile(dst, b, 0o755); err != nil {
		t.Fatal(err)
	}
	return dst
}

// f7Start starts bin with args in its own process group and reaps it in the
// background. The test kills the group on cleanup, so nothing outlives the test.
func f7Start(t *testing.T, bin string, args ...string) *f7Child {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	c := &f7Child{cmd: cmd, done: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		close(c.done)
	}()
	t.Cleanup(func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		<-c.done
	})
	return c
}

// f7Named starts a child whose kernel name is "knirvgraph". exec.Start can return
// before the kernel has set the child's comm to the new name (it still reads the
// parent's name for a moment), so wait until the name is visible.
func f7Named(t *testing.T) *f7Child {
	t.Helper()
	c := f7Start(t, f7CopyNamed(t, "/bin/sleep", "knirvgraph"), "300")
	deadline := time.Now().Add(2 * time.Second)
	for !processIsNamed(c.cmd.Process.Pid, "knirvgraph") && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !processIsNamed(c.cmd.Process.Pid, "knirvgraph") {
		t.Fatal("child never took the name knirvgraph")
	}
	return c
}

// f7Exited reports whether the child exits within d.
func (c *f7Child) f7Exited(d time.Duration) bool {
	select {
	case <-c.done:
		return true
	case <-time.After(d):
		return false
	}
}

// f7Record writes a pid file with an explicit start time, bypassing writePIDFile.
func f7Record(t *testing.T, pid int, start uint64) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "knirvgraph.pid")
	if err := os.WriteFile(p, []byte(fmt.Sprintf("%d\n%d\n", pid, start)), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// f7StartOf returns the start time of pid, failing the test if it is unreadable.
func f7StartOf(t *testing.T, pid int) uint64 {
	t.Helper()
	s, ok := procStartTime(pid)
	if !ok {
		t.Fatalf("no start time for pid %d", pid)
	}
	return s
}

func TestF7WritePIDFileRecordsStartTime(t *testing.T) {
	c := f7Named(t)
	p := filepath.Join(t.TempDir(), "run", "knirvgraph.pid")
	if err := writePIDFile(p, c.cmd.Process.Pid); err != nil {
		t.Fatal(err)
	}
	rec, ok := readPIDRecord(p)
	if !ok {
		t.Fatal("record with pid and start time not readable")
	}
	if rec.pid != c.cmd.Process.Pid {
		t.Fatalf("pid = %d, want %d", rec.pid, c.cmd.Process.Pid)
	}
	if rec.start != f7StartOf(t, c.cmd.Process.Pid) {
		t.Fatalf("start = %d, want the child's start time", rec.start)
	}
}

func TestF7KillStaleGraphStopsOwnRecordedChild(t *testing.T) {
	c := f7Named(t)
	p := f7Record(t, c.cmd.Process.Pid, f7StartOf(t, c.cmd.Process.Pid))
	killStaleGraph(p, "knirvgraph")
	if !c.f7Exited(3 * time.Second) {
		t.Fatal("recorded knirvgraph child with matching start time was not stopped")
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatal("pid file was not removed after the stop")
	}
}

func TestF7KillStaleGraphSkipsReusedPid(t *testing.T) {
	c := f7Named(t)
	// Same pid, same name, different start time: a reused pid, not our child.
	p := f7Record(t, c.cmd.Process.Pid, f7StartOf(t, c.cmd.Process.Pid)+1)
	killStaleGraph(p, "knirvgraph")
	if c.f7Exited(300 * time.Millisecond) {
		t.Fatal("process whose start time differs from the record was signalled")
	}
}

func TestF7KillStaleGraphSkipsUnnamedProcess(t *testing.T) {
	c := f7Start(t, "/bin/sleep", "300")
	p := f7Record(t, c.cmd.Process.Pid, f7StartOf(t, c.cmd.Process.Pid))
	killStaleGraph(p, "knirvgraph")
	if c.f7Exited(300 * time.Millisecond) {
		t.Fatal("process not named knirvgraph was signalled")
	}
}

func TestF7KillStaleGraphRefusesLegacyRecordWithoutStart(t *testing.T) {
	c := f7Named(t)
	p := filepath.Join(t.TempDir(), "knirvgraph.pid")
	if err := os.WriteFile(p, []byte(fmt.Sprintf("%d\n", c.cmd.Process.Pid)), 0o644); err != nil {
		t.Fatal(err)
	}
	killStaleGraph(p, "knirvgraph")
	if c.f7Exited(300 * time.Millisecond) {
		t.Fatal("record without a start time was signalled")
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatal("unusable pid file was not removed")
	}
}

func TestF7ReadPIDRecordRefusesPidZeroAndOne(t *testing.T) {
	for _, pid := range []int{0, 1, -1} {
		p := f7Record(t, pid, 12345)
		if _, ok := readPIDRecord(p); ok {
			t.Fatalf("readPIDRecord accepted pid %d", pid)
		}
	}
}

func TestF7ReadPIDRecordRefusesZeroStart(t *testing.T) {
	p := f7Record(t, 4242, 0)
	if _, ok := readPIDRecord(p); ok {
		t.Fatal("readPIDRecord accepted a record with start time 0")
	}
}

func TestF7RemovePIDFileForOnlyOwnPid(t *testing.T) {
	p := filepath.Join(t.TempDir(), "knirvgraph.pid")
	if err := os.WriteFile(p, []byte("4242\n7\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	removePIDFileFor(p, 9999)
	if _, err := os.Stat(p); err != nil {
		t.Fatal("file recording another pid was removed")
	}
	removePIDFileFor(p, 4242)
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatal("file recording the pid was not removed")
	}
}

// fileExists reports whether path exists.
func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func TestF7RemovePIDFileForKeepsMalformedRecord(t *testing.T) {
	// "4242\nxyz": the start field does not parse, so the record is refused and
	// the file is not removed even though its first field is pid 4242.
	p := filepath.Join(t.TempDir(), "knirvgraph.pid")
	if err := os.WriteFile(p, []byte("4242\nxyz\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	removePIDFileFor(p, 4242)
	if _, err := os.Stat(p); err != nil {
		t.Fatal("file with an unparseable start field was removed")
	}
}

func TestF7KillStaleGraphEscalatesToKillForTermIgnoringChild(t *testing.T) {
	// sh ignores TERM and is named knirvgraph. Its loop child inherits the ignore.
	bin := f7CopyNamed(t, "/bin/sh", "knirvgraph")
	// The shell writes the marker only after its TERM trap is installed, so the
	// test does not signal before the child ignores TERM.
	marker := filepath.Join(t.TempDir(), "trap-set")
	c := f7Start(t, bin, "-c", `trap "" TERM; : > "$1"; while :; do sleep 1; done`, "sh", marker)
	deadline := time.Now().Add(2 * time.Second)
	for !fileExists(marker) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !fileExists(marker) {
		t.Fatal("shell never installed the TERM trap")
	}
	if !processIsNamed(c.cmd.Process.Pid, "knirvgraph") {
		t.Fatal("trap-setting shell is not named knirvgraph")
	}
	p := f7Record(t, c.cmd.Process.Pid, f7StartOf(t, c.cmd.Process.Pid))
	killStaleGraph(p, "knirvgraph")
	if !c.f7Exited(4 * time.Second) {
		t.Fatal("TERM-ignoring recorded child was not stopped by the SIGKILL escalation")
	}
}
