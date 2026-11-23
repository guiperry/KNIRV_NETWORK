package pidstop

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writableTestStart stands in for /proc so the record tests need no real process.
// These tests never signal anything.
func writableTestStart(int) (uint64, bool) { return 1, true }

func TestCheckRunDirWritableAcceptsWritableDir(t *testing.T) {
	if err := checkRunDirWritable(t.TempDir()); err != nil {
		t.Fatalf("writable run dir refused: %v", err)
	}
}

func TestCheckRunDirWritableRefusesReadOnlyDir(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses write permission checks")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	err := checkRunDirWritable(dir)
	if err == nil {
		t.Fatal("read-only run dir was accepted")
	}
	if !strings.Contains(err.Error(), "not writable") || !strings.Contains(err.Error(), dir) {
		t.Fatalf("error does not name the run dir and the cause: %v", err)
	}
}

func TestRecordRefusesReadOnlyRunDirWithoutWriting(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses write permission checks")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	path := filepath.Join(dir, "knirvmodels.pid")
	err := recordWith(path, 4242, "/bin/sleep", writableTestStart)
	if err == nil || !strings.Contains(err.Error(), "not writable") {
		t.Fatalf("recordWith into a read-only run dir: err = %v, want a 'not writable' error", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("%d file(s) written into a refused run dir", len(entries))
	}
}

func TestRecordCreatesMissingRunDirWritable(t *testing.T) {
	run := filepath.Join(t.TempDir(), "run")
	path := filepath.Join(run, "knirvmodels.pid")
	if err := recordWith(path, 4242, "/bin/sleep", writableTestStart); err != nil {
		t.Fatalf("recordWith with a missing run dir: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("pid record not written: %v", err)
	}
}
