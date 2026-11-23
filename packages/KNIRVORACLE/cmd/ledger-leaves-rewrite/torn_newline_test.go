package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/knirvcorp/knirvoracle/internal/oracle/ledger"
)

// After a complete record lost its newline and the ledger was appended to, the log
// is clean: the new record starts on its own line. The operator flag must find no
// torn tail, cut nothing, write no torn-tail backup, and keep every record.
func TestTruncateFlagAfterAppendToNoNewlineLogCutsNothing(t *testing.T) {
	path := legacyLog(t)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw[:len(raw)-1], 0600); err != nil {
		t.Fatal(err)
	}
	lg, err := ledger.Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if _, err := lg.Append("mint", map[string]string{"to": "fixture-after-newline-loss"}); err != nil {
		t.Fatalf("append after newline loss: %v", err)
	}
	if err := lg.Close(); err != nil {
		t.Fatal(err)
	}
	// Remove the list the append created, so the command runs its normal path.
	if err := os.Remove(ledger.LeafListPath(path)); err != nil {
		t.Fatalf("remove list: %v", err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := run(tornOpts(path, false, &out)); err != nil {
		t.Fatalf("run with flag: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "no torn tail") {
		t.Fatalf("clean log after append must report no torn tail: %q", out.String())
	}
	for _, name := range dirNames(t, filepath.Dir(path)) {
		if strings.Contains(name, tornInfix) {
			t.Fatalf("no torn tail, yet a torn-tail backup was made: %s", name)
		}
	}
	if now, _ := os.ReadFile(path); !bytes.Equal(now, before) {
		t.Fatal("flag changed a clean log that holds every record")
	}
	reopened, err := ledger.Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer reopened.Close()
	if reopened.Broken() || reopened.Len() != 4 {
		t.Fatalf("after run broken=%v len=%d, want writable with 4 records", reopened.Broken(), reopened.Len())
	}
}

// A complete last record whose newline was lost, with no append after it, is not a
// torn tail. The flag must say so, cut nothing, leave the log byte-identical and make
// no torn-tail backup. Nothing is appended first, so the newline is still missing.
func TestTruncateFlagOnCompleteRecordWithoutNewlineMakesNoBackup(t *testing.T) {
	path := legacyLog(t)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	noNL := raw[:len(raw)-1]
	if err := os.WriteFile(path, noNL, 0600); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := run(tornOpts(path, false, &out)); err != nil {
		t.Fatalf("run with flag: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "no torn tail") {
		t.Fatalf("complete record without newline must report no torn tail: %q", out.String())
	}
	for _, name := range dirNames(t, filepath.Dir(path)) {
		if strings.Contains(name, tornInfix) {
			t.Fatalf("no torn tail, yet a torn-tail backup was made: %s", name)
		}
	}
	if now, _ := os.ReadFile(path); !bytes.Equal(now, noNL) {
		t.Fatalf("flag changed a complete record without newline: %d bytes before, %d after", len(noNL), len(now))
	}
	reopened, err := ledger.Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer reopened.Close()
	if reopened.Broken() {
		t.Fatalf("complete record without newline must reopen clean, broken: %v", reopened.Broken())
	}
}
