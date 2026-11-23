package pidstop

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// fakeProc is an in-memory process table. No real pid is ever touched.
type fakeProc struct {
	procs      map[int]string // pid -> live argv[0]
	starts     map[int]uint64 // pid -> live start time (defaults to fakeStart)
	signals    []string       // "pid:SIG" in send order
	ignoreTERM bool           // process survives SIGTERM
	termErr    error          // error returned for SIGTERM (e.g. ESRCH)
	sleeps     int
	onSleep    func(f *fakeProc, n int) // hook run on each grace-period sleep
}

const fakeStart uint64 = 7001

func fakeStartOf(int) (uint64, bool) { return fakeStart, true }

func (f *fakeProc) ops() Ops {
	return Ops{
		Signal: func(pid int, sig syscall.Signal) error {
			name := map[syscall.Signal]string{syscall.SIGTERM: "TERM", syscall.SIGKILL: "KILL"}[sig]
			f.signals = append(f.signals, strconv.Itoa(pid)+":"+name)
			if sig == syscall.SIGTERM && f.termErr != nil {
				return f.termErr
			}
			if sig == syscall.SIGKILL || (sig == syscall.SIGTERM && !f.ignoreTERM) {
				delete(f.procs, pid)
			}
			return nil
		},
		Argv0: func(pid int) (string, bool) {
			a, ok := f.procs[pid]
			return a, ok
		},
		StartTime: func(pid int) (uint64, bool) {
			if _, ok := f.procs[pid]; !ok {
				return 0, false
			}
			if s, ok := f.starts[pid]; ok {
				return s, true
			}
			return fakeStart, true
		},
		Sleep: func(time.Duration) {
			f.sleeps++
			if f.onSleep != nil {
				f.onSleep(f, f.sleeps)
			}
		},
	}
}

const ownBinary = "/opt/knirv/bin/data-mapper"

func pidPath(t *testing.T) string {
	t.Helper()
	p, err := PathFor(t.TempDir(), "data-mapper")
	if err != nil {
		t.Fatalf("PathFor: %v", err)
	}
	return p
}

func mustRecord(t *testing.T, path string, pid int, binary string) {
	t.Helper()
	if err := recordWith(path, pid, binary, fakeStartOf); err != nil {
		t.Fatalf("Record: %v", err)
	}
}

func TestRecordRoundTripAndMode(t *testing.T) {
	path := pidPath(t)
	mustRecord(t, path, 4242, ownBinary)
	rec, err := read(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if rec.pid != 4242 || rec.binary != ownBinary || rec.start != fakeStart {
		t.Fatalf("round trip got %+v", rec)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("mode = %o, want 600", info.Mode().Perm())
	}
}

func TestRecordLeavesOnlyThePidFile(t *testing.T) {
	path := pidPath(t)
	mustRecord(t, path, 4242, ownBinary)
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "data-mapper.pid" {
		t.Fatalf("dir holds %v, want only data-mapper.pid", entries)
	}
}

// A symlink planted at the old fixed temp name must not be written through.
func TestRecordDoesNotFollowSymlinkAtTempName(t *testing.T) {
	path := pidPath(t)
	dir := filepath.Dir(path)
	victim := filepath.Join(dir, "victim")
	if err := os.WriteFile(victim, []byte("keep"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, path+".tmp"); err != nil {
		t.Fatal(err)
	}
	mustRecord(t, path, 4242, ownBinary)
	got, err := os.ReadFile(victim)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "keep" {
		t.Fatalf("symlink target was written: %q", got)
	}
	if rec, err := read(path); err != nil || rec.pid != 4242 {
		t.Fatalf("record not written: %+v %v", rec, err)
	}
}

func TestRecordRejectsUnsafeInput(t *testing.T) {
	path := pidPath(t)
	for _, c := range []struct {
		pid int
		bin string
	}{{0, ownBinary}, {1, ownBinary}, {-5, ownBinary}, {4242, ""}, {4242, "a\nb"}} {
		if err := recordWith(path, c.pid, c.bin, fakeStartOf); err == nil {
			t.Fatalf("Record(%d,%q) accepted, want error", c.pid, c.bin)
		}
	}
	noStart := func(int) (uint64, bool) { return 0, false }
	if err := recordWith(path, 4242, ownBinary, noStart); err == nil {
		t.Fatal("Record accepted a pid whose start time cannot be read")
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("rejected Record left a file behind: %v", err)
	}
}

func TestPathForRejectsBadNames(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"", ".", "..", "/", "../x", "a/b", "a\\b", "a\x00b"} {
		if _, err := PathFor(dir, name); err == nil {
			t.Fatalf("PathFor(%q) accepted, want error", name)
		}
	}
	got, err := PathFor(dir, "data-mapper")
	if err != nil || got != filepath.Join(dir, "data-mapper.pid") {
		t.Fatalf("PathFor ok case = %q, %v", got, err)
	}
}

func TestRemoveOnlyWhenPidMatches(t *testing.T) {
	path := pidPath(t)
	mustRecord(t, path, 4242, ownBinary)
	Remove(path, 9999)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("Remove with other pid deleted the file: %v", err)
	}
	Remove(path, 4242)
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Remove with matching pid kept the file")
	}
}

// Case 1: own pid is signalled.
func TestStopSignalsOwnRecordedPid(t *testing.T) {
	path := pidPath(t)
	mustRecord(t, path, 4242, ownBinary)
	f := &fakeProc{procs: map[int]string{4242: ownBinary}}
	out, err := StopRecorded(path, f.ops())
	if err != nil {
		t.Fatal(err)
	}
	if out != Stopped {
		t.Fatalf("outcome = %v, want Stopped", out)
	}
	if strings.Join(f.signals, ",") != "4242:TERM" {
		t.Fatalf("signals = %v, want [4242:TERM]", f.signals)
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("pid file not removed after stop")
	}
}

// Stale pid (process gone) is not signalled; file removed.
func TestStopStalePidNotSignalled(t *testing.T) {
	path := pidPath(t)
	mustRecord(t, path, 4242, ownBinary)
	f := &fakeProc{procs: map[int]string{}}
	out, err := StopRecorded(path, f.ops())
	if err != nil {
		t.Fatal(err)
	}
	if out != Stale || len(f.signals) != 0 {
		t.Fatalf("outcome=%v signals=%v, want Stale and no signals", out, f.signals)
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("stale pid file not removed")
	}
}

// Foreign pid (argv0 mismatch, pid reused) is not signalled.
func TestStopForeignPidNotSignalled(t *testing.T) {
	path := pidPath(t)
	mustRecord(t, path, 4242, ownBinary)
	f := &fakeProc{procs: map[int]string{4242: "/usr/bin/some-other-tool"}}
	out, err := StopRecorded(path, f.ops())
	if err != nil {
		t.Fatal(err)
	}
	if out != Stale || len(f.signals) != 0 {
		t.Fatalf("outcome=%v signals=%v, want Stale and no signals", out, f.signals)
	}
	if _, ok := f.procs[4242]; !ok {
		t.Fatal("foreign process was removed from the fake table")
	}
}

// Same basename at a different path is a different program: not signalled.
func TestStopSameBasenameDifferentPathNotSignalled(t *testing.T) {
	path := pidPath(t)
	mustRecord(t, path, 4242, ownBinary)
	f := &fakeProc{procs: map[int]string{4242: "/usr/local/lib/other/data-mapper"}}
	out, err := StopRecorded(path, f.ops())
	if err != nil {
		t.Fatal(err)
	}
	if out != Stale || len(f.signals) != 0 {
		t.Fatalf("outcome=%v signals=%v, want Stale and no signals", out, f.signals)
	}
	if _, ok := f.procs[4242]; !ok {
		t.Fatal("same-basename process was removed from the fake table")
	}
}

// Same argv[0] but a different start time means the pid was reused: not signalled.
func TestStopReusedPidDifferentStartNotSignalled(t *testing.T) {
	path := pidPath(t)
	mustRecord(t, path, 4242, ownBinary)
	f := &fakeProc{
		procs:  map[int]string{4242: ownBinary},
		starts: map[int]uint64{4242: fakeStart + 1},
	}
	out, err := StopRecorded(path, f.ops())
	if err != nil {
		t.Fatal(err)
	}
	if out != Stale || len(f.signals) != 0 {
		t.Fatalf("outcome=%v signals=%v, want Stale and no signals", out, f.signals)
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("reused-pid file not removed")
	}
}

// The pid is replaced by a reused process during the grace period: no SIGKILL.
func TestStopNoKillAfterIdentityChangesDuringGrace(t *testing.T) {
	path := pidPath(t)
	mustRecord(t, path, 4242, ownBinary)
	f := &fakeProc{
		procs:      map[int]string{4242: ownBinary},
		ignoreTERM: true,
		onSleep: func(f *fakeProc, n int) {
			if n == 3 {
				f.starts = map[int]uint64{4242: fakeStart + 1}
			}
		},
	}
	if _, err := StopRecorded(path, f.ops()); err != nil {
		t.Fatal(err)
	}
	if strings.Join(f.signals, ",") != "4242:TERM" {
		t.Fatalf("signals = %v, want only 4242:TERM", f.signals)
	}
}

// Missing pid file: no signal, no file created.
func TestStopMissingFileNoSignal(t *testing.T) {
	path := pidPath(t)
	f := &fakeProc{procs: map[int]string{4242: ownBinary}}
	out, err := StopRecorded(path, f.ops())
	if err != nil {
		t.Fatal(err)
	}
	if out != NotRecorded || len(f.signals) != 0 {
		t.Fatalf("outcome=%v signals=%v, want NotRecorded and no signals", out, f.signals)
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("StopRecorded created a pid file")
	}
}

// Garbage content: removed, nothing signalled.
func TestStopGarbageFileNoSignal(t *testing.T) {
	path := pidPath(t)
	if err := os.WriteFile(path, []byte("not-a-pid\n"), FileMode); err != nil {
		t.Fatal(err)
	}
	f := &fakeProc{procs: map[int]string{4242: ownBinary}}
	out, _ := StopRecorded(path, f.ops())
	if out != Invalid || len(f.signals) != 0 {
		t.Fatalf("outcome=%v signals=%v, want Invalid and no signals", out, f.signals)
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("garbage pid file not removed")
	}
}

// Old two-line record (no start time): treated as not ours. Nothing is signalled
// even though a live process with the recorded argv[0] exists; the file is removed.
func TestStopTwoLineRecordTreatedAsNotOurs(t *testing.T) {
	path := pidPath(t)
	if err := os.WriteFile(path, []byte("4242\n"+ownBinary+"\n"), FileMode); err != nil {
		t.Fatal(err)
	}
	f := &fakeProc{procs: map[int]string{4242: ownBinary}}
	out, err := StopRecorded(path, f.ops())
	if out != Invalid || err == nil || len(f.signals) != 0 {
		t.Fatalf("outcome=%v err=%v signals=%v, want Invalid with error and no signals", out, err, f.signals)
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("two-line pid file not removed")
	}
}

// Child that ignores SIGTERM gets SIGKILL after the grace period.
func TestStopEscalatesToKill(t *testing.T) {
	path := pidPath(t)
	mustRecord(t, path, 4242, ownBinary)
	f := &fakeProc{procs: map[int]string{4242: ownBinary}, ignoreTERM: true}
	out, err := StopRecorded(path, f.ops())
	if err != nil {
		t.Fatal(err)
	}
	if out != Killed {
		t.Fatalf("outcome = %v, want Killed", out)
	}
	if strings.Join(f.signals, ",") != "4242:TERM,4242:KILL" {
		t.Fatalf("signals = %v", f.signals)
	}
	if f.sleeps == 0 {
		t.Fatal("grace period did not poll before SIGKILL")
	}
}

// SIGTERM reporting ESRCH: treated as already gone, no SIGKILL.
func TestStopTermErrorTreatedAsGone(t *testing.T) {
	path := pidPath(t)
	mustRecord(t, path, 4242, ownBinary)
	f := &fakeProc{procs: map[int]string{4242: ownBinary}, termErr: syscall.ESRCH}
	out, _ := StopRecorded(path, f.ops())
	if out != Stale || strings.Join(f.signals, ",") != "4242:TERM" {
		t.Fatalf("outcome=%v signals=%v", out, f.signals)
	}
}

// Zombie (argv0 unreadable) counts as exited: not signalled again.
func TestStopZombieNotSignalled(t *testing.T) {
	path := pidPath(t)
	mustRecord(t, path, 4242, ownBinary)
	f := &fakeProc{procs: map[int]string{}}
	ops := f.ops()
	ops.Argv0 = func(int) (string, bool) { return "", false }
	out, _ := StopRecorded(path, ops)
	if out != Stale || len(f.signals) != 0 {
		t.Fatalf("outcome=%v signals=%v", out, f.signals)
	}
}

func TestStopRejectsIncompleteOps(t *testing.T) {
	path := pidPath(t)
	mustRecord(t, path, 4242, ownBinary)
	if _, err := StopRecorded(path, Ops{}); err == nil {
		t.Fatal("incomplete Ops accepted")
	}
}

// Reads /proc for this test process only; nothing is signalled.
func TestProcReadersOnOwnProcess(t *testing.T) {
	start, ok := procStartTime(os.Getpid())
	if !ok || start == 0 {
		t.Fatalf("procStartTime(self) = %d, %v", start, ok)
	}
	if _, ok := procStartTime(2147483640); ok {
		t.Fatal("procStartTime of a nonexistent pid reported ok")
	}
	argv0, ok := procArgv0(os.Getpid())
	if !ok || argv0 == "" {
		t.Fatalf("procArgv0(self) = %q, %v", argv0, ok)
	}
}

// A fresh app data dir has no run/ directory: Record must create it.
func TestRecordCreatesMissingRunDir(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run", "data-mapper.pid")
	if err := recordWith(path, 4242, ownBinary, fakeStartOf); err != nil {
		t.Fatalf("Record into missing dir: %v", err)
	}
	if rec, err := read(path); err != nil || rec.pid != 4242 {
		t.Fatalf("record not written: %+v %v", rec, err)
	}
}

// A record naming pid 0 or 1 is refused on read, so no signal is sent even when the
// fake process table reports a live process with the recorded binary at that pid.
func TestStopRejectsPidOneOrZeroRecord(t *testing.T) {
	for _, pid := range []int{0, 1} {
		path := pidPath(t)
		if err := os.WriteFile(path, []byte(strconv.Itoa(pid)+"\n"+ownBinary+"\n"+strconv.FormatUint(fakeStart, 10)+"\n"), FileMode); err != nil {
			t.Fatal(err)
		}
		f := &fakeProc{procs: map[int]string{pid: ownBinary}}
		out, err := StopRecorded(path, f.ops())
		if out != Invalid || err == nil || len(f.signals) != 0 {
			t.Fatalf("pid %d: outcome=%v err=%v signals=%v, want Invalid with error and no signals", pid, out, err, f.signals)
		}
	}
}
