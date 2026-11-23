package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/knirvcorp/knirvoracle/internal/oracle/ledger"
)

// tornFixture builds a legacy-style log (records, no list) and then cuts its final
// line to k bytes, so the file ends in a torn write. It returns the log path, the
// file bytes before the cut (full), and the bytes a correct truncation must leave
// (prefix, the complete lines before the torn one). Synthetic fixture only.
func tornFixture(t *testing.T, k int) (path string, full, prefix []byte) {
	t.Helper()
	path = legacyLog(t)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	body := raw[:len(raw)-1] // the log ends with '\n'
	lineStart := bytes.LastIndexByte(body, '\n') + 1
	lineLen := len(raw) - 1 - lineStart // bytes of the last line, without its '\n'
	if k < 1 || k >= lineLen {
		t.Fatalf("cut %d outside the last line (%d bytes)", k, lineLen)
	}
	full = raw[:lineStart+k]
	prefix = raw[:lineStart]
	if err := os.WriteFile(path, full, 0600); err != nil {
		t.Fatal(err)
	}
	return path, full, prefix
}

func tornOpts(path string, dry bool, out *bytes.Buffer) options {
	o := opts(path, dry, false, out)
	o.TruncateTornTail = true
	return o
}

// The flag backs the torn log up byte for byte, cuts only the torn line, and then
// rebuilds the list so the ledger reopens clean and writable.
func TestTruncateFlagBacksUpCutsTornLineAndRebuildsList(t *testing.T) {
	for _, k := range []int{1, 20, 45} {
		t.Run(fmt.Sprintf("cut_%d", k), func(t *testing.T) {
			path, full, prefix := tornFixture(t, k)
			var out bytes.Buffer
			if err := run(tornOpts(path, false, &out)); err != nil {
				t.Fatalf("truncate and rebuild: %v\n%s", err, out.String())
			}
			backup, err := os.ReadFile(path + tornInfix + fixedStamp)
			if err != nil {
				t.Fatalf("torn-tail backup missing: %v", err)
			}
			if !bytes.Equal(backup, full) {
				t.Fatalf("torn-tail backup is not byte-identical to the log before the cut (%d vs %d bytes)", len(backup), len(full))
			}
			after, _ := os.ReadFile(path)
			if !bytes.HasPrefix(after, prefix) {
				t.Fatal("log after the cut does not start with the complete prefix")
			}
			if !bytes.Equal(after, prefix) {
				// The rebuild does not touch the log, so after the cut it must equal the prefix.
				t.Fatalf("cut removed more than the torn line: %d bytes left, want %d", len(after), len(prefix))
			}
			assertOpensClean(t, path)
			lg, err := ledger.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			if lg.Broken() {
				t.Fatal("ledger still broken after the cut")
			}
			lg.Close()
			if !strings.Contains(out.String(), "torn tail backed up") {
				t.Fatalf("output must say what was cut: %q", out.String())
			}
		})
	}
}

// A dry run with the flag names the cut and the backup but writes nothing.
func TestTruncateFlagDryRunWritesNothing(t *testing.T) {
	path, full, _ := tornFixture(t, 10)
	dir := filepath.Dir(path)
	before := dirNames(t, dir)
	var out bytes.Buffer
	if err := run(tornOpts(path, true, &out)); err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if got := dirNames(t, dir); strings.Join(got, ",") != strings.Join(before, ",") {
		t.Fatalf("dry run changed the directory: before %v after %v", before, got)
	}
	if now, _ := os.ReadFile(path); !bytes.Equal(now, full) {
		t.Fatal("dry run changed the state log")
	}
	if !strings.Contains(out.String(), "would be backed up") || !strings.Contains(out.String(), "dry run: nothing written") {
		t.Fatalf("dry run must show the planned cut: %q", out.String())
	}
}

// On a log with no torn tail the flag changes nothing and says so. The rebuild
// itself still runs as it does without the flag.
func TestTruncateFlagIsNoOpOnCleanLog(t *testing.T) {
	path := legacyLog(t)
	raw, _ := os.ReadFile(path)
	var out bytes.Buffer
	if err := run(tornOpts(path, false, &out)); err != nil {
		t.Fatalf("run with flag on clean log: %v", err)
	}
	if !strings.Contains(out.String(), "no torn tail") {
		t.Fatalf("clean log must say the flag changed nothing: %q", out.String())
	}
	dir := filepath.Dir(path)
	for _, name := range dirNames(t, dir) {
		if strings.Contains(name, tornInfix) {
			t.Fatalf("clean log must not get a torn-tail backup, found %s", name)
		}
	}
	if now, _ := os.ReadFile(path); !bytes.Equal(now, raw) {
		t.Fatal("clean log changed")
	}
	assertOpensClean(t, path)
}

// A complete last record whose newline is missing is not torn. The flag must not
// cut it.
func TestTruncateFlagNeverCutsACompleteLastRecord(t *testing.T) {
	path := legacyLog(t)
	raw, _ := os.ReadFile(path)
	noNL := raw[:len(raw)-1]
	if err := os.WriteFile(path, noNL, 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := run(tornOpts(path, false, &out)); err != nil {
		t.Fatalf("run: %v", err)
	}
	if !strings.Contains(out.String(), "no torn tail") {
		t.Fatalf("complete last record must be reported as no torn tail: %q", out.String())
	}
	if now, _ := os.ReadFile(path); !bytes.Equal(now, noNL) {
		t.Fatal("complete last record was cut")
	}
}

// A torn-tail backup that cannot be created stops the run before anything is cut.
func TestTruncateFlagRefusesWhenBackupTargetExists(t *testing.T) {
	path, full, _ := tornFixture(t, 10)
	taken := path + tornInfix + fixedStamp
	if err := os.WriteFile(taken, []byte("earlier"), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err := run(tornOpts(path, false, &out))
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("want backup-collision refusal, got %v", err)
	}
	if now, _ := os.ReadFile(path); !bytes.Equal(now, full) {
		t.Fatal("refusal must leave the torn log unchanged")
	}
	if _, err := os.Stat(ledger.LeafListPath(path)); err == nil {
		t.Fatal("refusal must not write a leaf list")
	}
}

// If the backup cannot be written (the directory refuses new files), nothing is cut.
func TestTruncateFlagRefusesWhenBackupCannotBeWritten(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	path, full, _ := tornFixture(t, 10)
	dir := filepath.Dir(path)
	if err := os.Chmod(dir, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0700) })
	var out bytes.Buffer
	if err := run(tornOpts(path, false, &out)); err == nil || !strings.Contains(err.Error(), "torn-tail backup failed") {
		t.Fatalf("want torn-tail backup failure, got %v", err)
	}
	os.Chmod(dir, 0700)
	if now, _ := os.ReadFile(path); !bytes.Equal(now, full) {
		t.Fatal("failed backup must leave the torn log unchanged")
	}
}
