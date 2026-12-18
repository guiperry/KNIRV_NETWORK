package pidstop

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestMain sets a 0077 umask for this test binary. t.TempDir() subdirectories are made
// with the process umask (0775 under a 002 umask), which the run dir check refuses, as
// it should. Production creates its run dir 0700 itself, so this only fixes test fixtures.
func TestMain(m *testing.M) {
	syscall.Umask(0o077)
	os.Exit(m.Run())
}

// writeRecordFile writes a valid three-line record directly, bypassing Record, so a test
// can put a record where Record would refuse to write it.
func writeRecordFile(t *testing.T, path string, pid int, binary string) {
	t.Helper()
	content := strconv.Itoa(pid) + "\n" + binary + "\n" + strconv.FormatUint(fakeStart, 10) + "\n"
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatalf("write record: %v", err)
	}
}

// Check 1, mode: a run dir with a group or other write bit is refused by Record and by
// StopRecorded. Nothing is signalled and the existing record is left in place.
func TestRunDirWrongModeRefused(t *testing.T) {
	for _, mode := range []os.FileMode{0770, 0707, 0777} {
		dir := t.TempDir()
		if err := os.Chmod(dir, mode); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "data-mapper.pid")
		if err := recordWith(path, 4242, ownBinary, fakeStartOf); err == nil || !strings.Contains(err.Error(), "write bit") {
			t.Fatalf("mode %04o: Record accepted or misreported a run dir with a group/other write bit: %v", mode, err)
		}
		writeRecordFile(t, path, 4242, ownBinary)
		f := &fakeProc{procs: map[int]string{4242: ownBinary}}
		out, err := StopRecorded(path, f.ops())
		if out != Refused || err == nil {
			t.Fatalf("mode %04o: StopRecorded outcome %v err %v, want Refused", mode, out, err)
		}
		if len(f.signals) != 0 {
			t.Fatalf("mode %04o: signalled %v from an untrusted run dir", mode, f.signals)
		}
		if _, statErr := os.Lstat(path); statErr != nil {
			t.Fatalf("mode %04o: the record was removed from an untrusted run dir: %v", mode, statErr)
		}
	}
}

// Check 1, owner: a run dir not owned by the current user is refused. Owner is checked
// with the expected uid passed in, because creating a dir owned by another user needs root.
func TestRunDirOwnerMismatchRefused(t *testing.T) {
	dir := t.TempDir()
	if err := checkRunDirAs(dir, os.Getuid()); err != nil {
		t.Fatalf("positive control: owned 0700 dir refused: %v", err)
	}
	if err := checkRunDirAs(dir, os.Getuid()+1); err == nil {
		t.Fatal("run dir owned by another uid was accepted")
	}
}

// Check 2, symlinked run dir: a run dir that is a symbolic link is refused by Record, and
// StopRecorded neither reads nor signals a record reached through the link.
func TestRunDirSymlinkRefused(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "run")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(link, "data-mapper.pid")
	if err := recordWith(path, 4242, ownBinary, fakeStartOf); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("Record accepted or misreported a symlinked run dir: %v", err)
	}
	if entries, _ := os.ReadDir(real); len(entries) != 0 {
		t.Fatalf("Record wrote into the symlink target: %d entries", len(entries))
	}
	writeRecordFile(t, filepath.Join(real, "data-mapper.pid"), 4242, ownBinary)
	f := &fakeProc{procs: map[int]string{4242: ownBinary}}
	out, err := StopRecorded(path, f.ops())
	if out != Refused || err == nil {
		t.Fatalf("StopRecorded through a symlinked run dir: outcome %v err %v, want Refused", out, err)
	}
	if len(f.signals) != 0 {
		t.Fatalf("signalled %v through a symlinked run dir", f.signals)
	}
}

// Check 2, symlinked record: a record name that is a symbolic link is not followed. The
// target's live pid is not signalled, and neither the link nor the target is removed.
func TestRunDirSymlinkedRecordRefused(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(t.TempDir(), "elsewhere.pid")
	writeRecordFile(t, target, 4242, ownBinary)
	path := filepath.Join(dir, "data-mapper.pid")
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	if _, err := read(path); !errors.Is(err, syscall.ELOOP) {
		t.Fatalf("read did not refuse the symlinked record with ELOOP: %v", err)
	}
	f := &fakeProc{procs: map[int]string{4242: ownBinary}}
	out, err := StopRecorded(path, f.ops())
	if out != Refused || !errors.Is(err, syscall.ELOOP) {
		t.Fatalf("symlinked record: outcome %v err %v, want Refused with ELOOP", out, err)
	}
	if len(f.signals) != 0 {
		t.Fatalf("signalled %v through a symlinked record", f.signals)
	}
	if fi, lerr := os.Lstat(path); lerr != nil || fi.Mode()&fs.ModeSymlink == 0 {
		t.Fatalf("the symlink at the record name was removed or replaced: %v", lerr)
	}
	if _, serr := os.Stat(target); serr != nil {
		t.Fatalf("the symlink target was removed: %v", serr)
	}
}

// PathFor refuses a relative or empty run dir, so a record can never land in the working
// directory. Nothing is written and no pid is touched.
func TestRunDirRejectsRelativeAndEmpty(t *testing.T) {
	for _, dir := range []string{"", "run", "./run"} {
		if _, err := PathFor(dir, "backend_server"); err == nil {
			t.Fatalf("PathFor(%q) accepted a non-absolute run dir", dir)
		}
	}
}

// Normal path: a run dir that is 0700 and owned by this user accepts a record, the record
// is 0600, and StopNamed stops only the child this test started.
func TestRunDirNormalPathStillWorks(t *testing.T) {
	dir := t.TempDir()
	cmd := startRunDirSleep(t)
	if err := RecordCmd(dir, "data-mapper", cmd); err != nil {
		t.Fatalf("RecordCmd in a 0700 run dir: %v", err)
	}
	path, _ := PathFor(dir, "data-mapper")
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0600 {
		t.Fatalf("record mode: %v %v", fi, err)
	}
	out, err := StopNamed(dir, "data-mapper")
	if err != nil {
		t.Fatalf("StopNamed: %v", err)
	}
	if out != Stopped {
		t.Fatalf("outcome %v, want Stopped", out)
	}
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("record not removed after stop: %v", err)
	}
}

// V2: a run dir Record creates is mode 0700. The test sets a 0022 umask for itself: under
// the binary's 0077 umask a mode of 0755 would be masked down to 0700 and not be seen.
func TestRecordCreatedRunDirIsMode0700(t *testing.T) {
	old := syscall.Umask(0o022)
	defer syscall.Umask(old)
	dir := filepath.Join(t.TempDir(), "run")
	path := filepath.Join(dir, "data-mapper.pid")
	if err := recordWith(path, 4242, ownBinary, fakeStartOf); err != nil {
		t.Fatalf("Record into missing dir: %v", err)
	}
	fi, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("stat created run dir: %v", err)
	}
	if perm := fi.Mode().Perm(); perm != 0o700 {
		t.Fatalf("created run dir has mode %04o, want 0700", perm)
	}
}

// V3: a directory at the record name is refused. It is neither signalled nor removed.
func TestRunDirDirectoryAtRecordNameRefused(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "data-mapper.pid")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	f := &fakeProc{procs: map[int]string{4242: ownBinary}}
	out, err := StopRecorded(path, f.ops())
	if out != Refused || err == nil {
		t.Fatalf("directory at record name: outcome %v err %v, want Refused", out, err)
	}
	if len(f.signals) != 0 {
		t.Fatalf("signalled %v for a directory at the record name", f.signals)
	}
	if fi, lerr := os.Lstat(path); lerr != nil || !fi.IsDir() {
		t.Fatalf("directory at record name was removed or replaced: %v", lerr)
	}
}

// V4: a record over the 4096-byte read cap is Invalid, is not signalled, and is removed.
// The record is otherwise valid (its binary line is long), so only the cap stops it.
func TestRunDirOversizeRecordInvalidNoSignal(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "data-mapper.pid")
	binary := "/" + strings.Repeat("x", 5000)
	writeRecordFile(t, path, 4242, binary)
	f := &fakeProc{procs: map[int]string{4242: binary}}
	out, err := StopRecorded(path, f.ops())
	if out != Invalid || err == nil {
		t.Fatalf("oversize record: outcome %v err %v, want Invalid", out, err)
	}
	if len(f.signals) != 0 {
		t.Fatalf("signalled %v for an oversize record", f.signals)
	}
}

// Fix 1: a FIFO at the record name must not block StopRecorded. Opening a FIFO read-only
// without O_NONBLOCK waits for a writer, so the open is bounded by a timeout here. The
// FIFO is refused, kept, and nothing is signalled.
func TestRunDirFIFORecordRefusedWithoutBlocking(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "data-mapper.pid")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	f := &fakeProc{procs: map[int]string{4242: ownBinary}}
	type result struct {
		out Outcome
		err error
	}
	done := make(chan result, 1)
	go func() {
		out, err := StopRecorded(path, f.ops())
		done <- result{out, err}
	}()
	select {
	case r := <-done:
		if r.out != Refused || r.err == nil {
			t.Fatalf("FIFO at record name: outcome %v err %v, want Refused", r.out, r.err)
		}
	case <-time.After(1 * time.Second):
		// Unblock the stuck open so the goroutine ends: a writer lets the reader's open
		// complete. The goroutine is definitely parked in open() here.
		if w, err := os.OpenFile(path, os.O_WRONLY, 0); err == nil {
			_ = w.Close()
		}
		t.Fatal("StopRecorded blocked on a FIFO at the record name (open without O_NONBLOCK)")
	}
	if len(f.signals) != 0 {
		t.Fatalf("signalled %v for a FIFO at the record name", f.signals)
	}
	if fi, err := os.Lstat(path); err != nil || fi.Mode()&fs.ModeNamedPipe == 0 {
		t.Fatalf("FIFO at record name was removed or replaced: %v", err)
	}
}

// startRunDirSleep starts a harmless child this test owns and reaps it in cleanup. Only
// this pid is ever signalled by these tests.
func startRunDirSleep(t *testing.T) *exec.Cmd {
	t.Helper()
	bin := copySleep(t)
	cmd := exec.Command(bin, "60")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start child: %v", err)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Wait()
	})
	return cmd
}

// fakeProc is an in-memory process table. No real pid is ever signalled through it.
// Helpers are copied from the cli pidstop_test.go; the client package has no pidstop_test.go.
type fakeProc struct {
	procs   map[int]string // pid -> live argv[0]
	signals []string       // "pid:SIG" in send order
}

const fakeStart uint64 = 7001

func fakeStartOf(int) (uint64, bool) { return fakeStart, true }

func (f *fakeProc) ops() Ops {
	return Ops{
		Signal: func(pid int, sig syscall.Signal) error {
			name := map[syscall.Signal]string{syscall.SIGTERM: "TERM", syscall.SIGKILL: "KILL"}[sig]
			f.signals = append(f.signals, strconv.Itoa(pid)+":"+name)
			if sig == syscall.SIGKILL || sig == syscall.SIGTERM {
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
			return fakeStart, true
		},
		Sleep: func(time.Duration) {},
	}
}

const ownBinary = "/opt/knirv/bin/models-test"

// copySleep copies the system sleep binary into the test's TempDir, so the child's
// argv[0] is a path only this test uses.
func copySleep(t *testing.T) string {
	t.Helper()
	src, err := exec.LookPath("sleep")
	if err != nil {
		t.Skipf("no sleep binary: %v", err)
	}
	raw, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "knirv-pidtest-sleep")
	if err := os.WriteFile(dst, raw, 0700); err != nil {
		t.Fatal(err)
	}
	return dst
}
