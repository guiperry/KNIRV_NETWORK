//go:build !windows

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

// rdFake is a fake process table for the run dir tests. Every signal is recorded and
// nothing real is signalled.
type rdFake struct {
	procs   map[int]string
	signals []syscall.Signal
}

func (f *rdFake) ops() Ops {
	return Ops{
		Signal: func(_ int, sig syscall.Signal) error {
			f.signals = append(f.signals, sig)
			return nil
		},
		Argv0: func(pid int) (string, bool) {
			a, ok := f.procs[pid]
			return a, ok
		},
		StartTime: func(int) (uint64, bool) { return 1, true },
		Sleep:     func(time.Duration) {},
	}
}

func rdStart(int) (uint64, bool) { return 1, true }

// writeRDRecord writes a three-line pid record with start time 1.
func writeRDRecord(t *testing.T, path string, pid int, binary string) {
	t.Helper()
	body := strconv.Itoa(pid) + "\n" + binary + "\n1\n"
	if err := os.WriteFile(path, []byte(body), FileMode); err != nil {
		t.Fatal(err)
	}
}

func TestRunDirPrivateOwnedAccepted(t *testing.T) {
	dir := privateRunTempDir(t)
	if err := checkRunDirAs(dir, os.Getuid()); err != nil {
		t.Fatalf("private owned run dir refused: %v", err)
	}
}

func TestRunDirGroupOrWorldWritableRefused(t *testing.T) {
	for _, mode := range []os.FileMode{0o770, 0o702} {
		dir := t.TempDir()
		if err := os.Chmod(dir, mode); err != nil {
			t.Fatal(err)
		}
		if err := checkRunDir(dir); err == nil {
			t.Fatalf("run dir mode %o accepted", mode)
		}
	}
}

func TestRunDirSymlinkRefused(t *testing.T) {
	target := t.TempDir()
	link := filepath.Join(t.TempDir(), "run")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := checkRunDirAs(link, os.Getuid()); err == nil {
		t.Fatal("symlinked run dir accepted")
	}
}

func TestRunDirWrongOwnerRefused(t *testing.T) {
	// 0700 so the group/other write check passes and only the owner check can refuse.
	dir := privateRunTempDir(t)
	err := checkRunDirAs(dir, os.Getuid()+1)
	if err == nil {
		t.Fatal("run dir owned by another uid accepted")
	}
	if !strings.Contains(err.Error(), "owned by uid") {
		t.Fatalf("refused for the wrong reason: %v", err)
	}
}

func TestRunDirMissingIsNotExist(t *testing.T) {
	err := checkRunDir(filepath.Join(t.TempDir(), "absent"))
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing run dir error = %v, want fs.ErrNotExist", err)
	}
}

// A symlinked run dir must be refused before the record in it is read: nothing signalled,
// the record kept at its real location.
func TestStopRecordedSymlinkRunDirRefusedNothingSignalled(t *testing.T) {
	target := t.TempDir()
	recPath := filepath.Join(target, "child.pid")
	writeRDRecord(t, recPath, 4242, "child")
	link := filepath.Join(t.TempDir(), "run")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	f := &rdFake{procs: map[int]string{4242: "child"}}
	out, err := StopRecorded(filepath.Join(link, "child.pid"), f.ops())
	if out != Refused || err == nil {
		t.Fatalf("outcome %v err %v, want Refused", out, err)
	}
	if len(f.signals) != 0 {
		t.Fatalf("signalled %v through a symlinked run dir", f.signals)
	}
	if _, serr := os.Stat(recPath); serr != nil {
		t.Fatalf("record removed: %v", serr)
	}
}

func TestStopRecordedGroupWritableRunDirRefusedNothingSignalled(t *testing.T) {
	dir := t.TempDir()
	recPath := filepath.Join(dir, "child.pid")
	writeRDRecord(t, recPath, 4242, "child")
	if err := os.Chmod(dir, 0o770); err != nil {
		t.Fatal(err)
	}
	f := &rdFake{procs: map[int]string{4242: "child"}}
	out, err := StopRecorded(recPath, f.ops())
	if out != Refused || err == nil {
		t.Fatalf("outcome %v err %v, want Refused", out, err)
	}
	if len(f.signals) != 0 {
		t.Fatalf("signalled %v from a group-writable run dir", f.signals)
	}
	if _, serr := os.Stat(recPath); serr != nil {
		t.Fatalf("record removed: %v", serr)
	}
}

// V4: a record over the 4096-byte read cap is Invalid, is not signalled, and is removed.
// The record is otherwise valid (its binary line is long), so only the cap stops it.
func TestStopRecordedOversizeRecordInvalidNoSignal(t *testing.T) {
	recPath := filepath.Join(privateRunTempDir(t), "child.pid")
	binary := "/" + strings.Repeat("x", 5000)
	writeRDRecord(t, recPath, 4242, binary)
	f := &rdFake{procs: map[int]string{4242: binary}}
	out, err := StopRecorded(recPath, f.ops())
	if out != Invalid || err == nil {
		t.Fatalf("oversize record: outcome %v err %v, want Invalid", out, err)
	}
	if len(f.signals) != 0 {
		t.Fatalf("signalled %v for an oversize record", f.signals)
	}
	if _, serr := os.Stat(recPath); !errors.Is(serr, fs.ErrNotExist) {
		t.Fatalf("oversize record not removed: %v", serr)
	}
}

// Record must not write through a symlinked run dir.
func TestRecordRefusesSymlinkRunDir(t *testing.T) {
	target := t.TempDir()
	link := filepath.Join(t.TempDir(), "run")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := recordWith(filepath.Join(link, "child.pid"), 4242, "child", rdStart); err == nil {
		t.Fatal("record written through a symlinked run dir")
	}
	entries, err := os.ReadDir(target)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("files written into the symlink target: %d entries", len(entries))
	}
}

func TestRecordRefusesGroupWritableRunDir(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o770); err != nil {
		t.Fatal(err)
	}
	if err := recordWith(filepath.Join(dir, "child.pid"), 4242, "child", rdStart); err == nil {
		t.Fatal("record written into a group-writable run dir")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("files written into a group-writable run dir: %d entries", len(entries))
	}
}

// A missing run dir is created private and the record is readable back.
func TestRecordCreatesPrivateRunDir(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run", "child.pid")
	if err := recordWith(path, 4242, "child", rdStart); err != nil {
		t.Fatalf("record in a missing run dir: %v", err)
	}
	rec, err := read(path)
	if err != nil {
		t.Fatal(err)
	}
	if rec.pid != 4242 || rec.binary != "child" {
		t.Fatalf("read back %+v, want pid 4242 binary child", rec)
	}
}
