package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/knirvcorp/knirvoracle/internal/oracle/ledger"
)

var fixedNow = func() time.Time { return time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC) }

const fixedStamp = "20261116T120000Z"

// legacyLog builds a state log the way a pre-PI_R2 node left it: records, no list.
func legacyLog(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state_log.json")
	lg, err := ledger.Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if _, err := lg.Append("mint", map[string]string{"to": "fixture-a"}); err != nil {
		t.Fatalf("append: %v", err)
	}
	if _, err := lg.AppendBatch([]ledger.BatchEntry{{Kind: "transfer", Payload: 1}, {Kind: "transfer", Payload: 2}}); err != nil {
		t.Fatalf("batch: %v", err)
	}
	lg.Close()
	if err := os.Remove(ledger.LeafListPath(path)); err != nil {
		t.Fatalf("remove list: %v", err)
	}
	return path
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func opts(path string, dry, force bool, out *bytes.Buffer) options {
	return options{LogPath: path, DryRun: dry, Force: force, Now: fixedNow, Out: out}
}

func assertOpensClean(t *testing.T, path string) {
	t.Helper()
	lg, err := ledger.Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer lg.Close()
	if err := lg.VerifyLeafList(); err != nil {
		t.Fatalf("leaf list must verify: %v", err)
	}
}

func TestLegacyLogIsBrokenBeforeRebuild(t *testing.T) {
	path := legacyLog(t)
	lg, err := ledger.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer lg.Close()
	if err := lg.VerifyLeafList(); err == nil {
		t.Fatal("legacy log with no list must fail the startup check")
	}
}

func TestDryRunWritesNothing(t *testing.T) {
	path := legacyLog(t)
	dir := filepath.Dir(path)
	before := dirNames(t, dir)
	raw, _ := os.ReadFile(path)
	var out bytes.Buffer
	if err := run(opts(path, true, false, &out)); err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if got := dirNames(t, dir); strings.Join(got, ",") != strings.Join(before, ",") {
		t.Fatalf("dry run changed the directory: before %v after %v", before, got)
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(raw, after) {
		t.Fatal("dry run changed the state log")
	}
	if !strings.Contains(out.String(), "dry run: nothing written") {
		t.Fatalf("dry run must say so: %q", out.String())
	}
}

func TestRealRunBacksUpThenWritesListAndLedgerOpensClean(t *testing.T) {
	path := legacyLog(t)
	var out bytes.Buffer
	if err := run(opts(path, false, false, &out)); err != nil {
		t.Fatalf("rebuild: %v", err)
	}
	if _, err := os.Stat(path + backupInfix + fixedStamp); err != nil {
		t.Fatalf("state log backup missing: %v", err)
	}
	if _, err := os.Stat(ledger.LeafListPath(path)); err != nil {
		t.Fatalf("leaf list not written: %v", err)
	}
	assertOpensClean(t, path)
}

func TestRefusesWhenNonEmptyLeafListExists(t *testing.T) {
	path := legacyLog(t)
	if err := os.WriteFile(ledger.LeafListPath(path), []byte("stale\n"), 0600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(path)
	before := dirNames(t, dir)
	var out bytes.Buffer
	err := run(opts(path, false, false, &out))
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("want refusal, got %v", err)
	}
	if got := dirNames(t, dir); strings.Join(got, ",") != strings.Join(before, ",") {
		t.Fatal("refusal must not write or back up anything")
	}
}

// An empty list is still a list that exists (an older node start leaves one behind).
// Owner decision Q91: refuse it without -force, the same as any other list.
func TestEmptyLeafListIsRefusedWithoutForce(t *testing.T) {
	path := legacyLog(t)
	if err := os.WriteFile(ledger.LeafListPath(path), nil, 0600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(path)
	before := dirNames(t, dir)
	var out bytes.Buffer
	err := run(opts(path, false, false, &out))
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("empty list without -force must be refused, got %v", err)
	}
	if got := dirNames(t, dir); strings.Join(got, ",") != strings.Join(before, ",") {
		t.Fatal("refusal must not write or back up anything")
	}
}

// With -force an empty list is backed up (it is still a list being replaced).
func TestEmptyLeafListNeedsForceAndIsBackedUp(t *testing.T) {
	path := legacyLog(t)
	if err := os.WriteFile(ledger.LeafListPath(path), nil, 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := run(opts(path, false, true, &out)); err != nil {
		t.Fatalf("rebuild over an empty list with -force: %v", err)
	}
	backup, err := os.ReadFile(ledger.LeafListPath(path) + backupInfix + fixedStamp)
	if err != nil {
		t.Fatalf("empty list must be backed up: %v", err)
	}
	if len(backup) != 0 {
		t.Fatalf("backup of the empty list must be empty, got %d bytes", len(backup))
	}
	assertOpensClean(t, path)
}

func TestForceBacksUpExistingListBeforeReplacing(t *testing.T) {
	path := legacyLog(t)
	if err := os.WriteFile(ledger.LeafListPath(path), []byte("stale\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := run(opts(path, false, true, &out)); err != nil {
		t.Fatalf("forced rebuild: %v", err)
	}
	listBackup := ledger.LeafListPath(path) + backupInfix + fixedStamp
	stale, err := os.ReadFile(listBackup)
	if err != nil || string(stale) != "stale\n" {
		t.Fatalf("existing list must be backed up byte-for-byte: %v", err)
	}
	assertOpensClean(t, path)
}

func TestRefusesTamperedLogAndWritesNothing(t *testing.T) {
	path := legacyLog(t)
	raw, _ := os.ReadFile(path)
	tampered := strings.Replace(string(raw), `fixture-a`, `fixture-b`, 1)
	if tampered == string(raw) {
		t.Fatal("fixture edit did not apply")
	}
	if err := os.WriteFile(path, []byte(tampered), 0600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(path)
	before := dirNames(t, dir)
	var out bytes.Buffer
	err := run(opts(path, false, false, &out))
	if err == nil || !strings.Contains(err.Error(), "not repaired") {
		t.Fatalf("want refusal on tampered log, got %v", err)
	}
	if got := dirNames(t, dir); strings.Join(got, ",") != strings.Join(before, ",") {
		t.Fatal("tampered log: nothing may be backed up or written")
	}
	if after, _ := os.ReadFile(path); string(after) != tampered {
		t.Fatal("tampered log must not be modified")
	}
}

func TestRefusesTornTail(t *testing.T) {
	path := legacyLog(t)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(`{"seq":9,"kind":"tr`)
	f.Close()
	var out bytes.Buffer
	if err := run(opts(path, false, false, &out)); err == nil || !strings.Contains(err.Error(), "crash tail") {
		t.Fatalf("want torn-tail refusal, got %v", err)
	}
	if _, err := os.Stat(ledger.LeafListPath(path)); err == nil {
		t.Fatal("torn tail: no leaf list may be written")
	}
}

func TestBackupCollisionRefused(t *testing.T) {
	path := legacyLog(t)
	taken := path + backupInfix + fixedStamp
	if err := os.WriteFile(taken, []byte("operator file"), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err := run(opts(path, false, false, &out))
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("want backup-collision refusal, got %v", err)
	}
	if _, err := os.Stat(ledger.LeafListPath(path)); err == nil {
		t.Fatal("collision: no leaf list may be written")
	}
	if got, _ := os.ReadFile(taken); string(got) != "operator file" {
		t.Fatal("collision: existing backup file must not be touched")
	}
}

func TestStaleTempFileDoesNotCountAsLeafList(t *testing.T) {
	path := legacyLog(t)
	stale := ledger.LeafListPath(path) + ".tmp-crashed"
	if err := os.WriteFile(stale, []byte("half written\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := run(opts(path, false, false, &out)); err != nil {
		t.Fatalf("temp leftover must not block the rebuild: %v", err)
	}
	assertOpensClean(t, path)
}

func TestMissingLogRefused(t *testing.T) {
	var out bytes.Buffer
	err := run(opts(filepath.Join(t.TempDir(), "nope.json"), false, false, &out))
	if err == nil {
		t.Fatal("missing state log must be refused")
	}
}

// N2: a post-check failure must not leave the new list behind.
func TestPostCheckFailureRemovesNewListAndKeepsLogBackup(t *testing.T) {
	path := legacyLog(t)
	raw, _ := os.ReadFile(path)
	o := opts(path, false, false, &bytes.Buffer{})
	o.postCheck = func(string) error { return os.ErrInvalid }
	err := run(o)
	if err == nil || !strings.Contains(err.Error(), "the new leaf list was removed") {
		t.Fatalf("want rolled-back post-check error, got %v", err)
	}
	if _, err := os.Stat(ledger.LeafListPath(path)); !os.IsNotExist(err) {
		t.Fatalf("new leaf list must be removed after a failed post-check (stat err=%v)", err)
	}
	if _, err := os.Stat(path + backupInfix + fixedStamp); err != nil {
		t.Fatalf("state log backup must be kept: %v", err)
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(raw, after) {
		t.Fatal("state log must not be modified")
	}
	// The next run is not blocked by a list the failed run left behind.
	o2 := opts(path, false, false, &bytes.Buffer{})
	o2.Now = func() time.Time { return fixedNow().Add(time.Second) }
	if err := run(o2); err != nil {
		t.Fatalf("rerun after rollback: %v", err)
	}
	assertOpensClean(t, path)
}

// N2: when a list was replaced with -force, a failed post-check puts the old
// list back from its backup.
func TestPostCheckFailureRestoresReplacedList(t *testing.T) {
	path := legacyLog(t)
	if err := os.WriteFile(ledger.LeafListPath(path), []byte("stale\n"), 0600); err != nil {
		t.Fatal(err)
	}
	o := opts(path, false, true, &bytes.Buffer{})
	o.postCheck = func(string) error { return os.ErrInvalid }
	err := run(o)
	if err == nil || !strings.Contains(err.Error(), "restored") {
		t.Fatalf("want restored error, got %v", err)
	}
	got, err := os.ReadFile(ledger.LeafListPath(path))
	if err != nil || string(got) != "stale\n" {
		t.Fatalf("replaced list must be restored from its backup: %q %v", got, err)
	}
}

// N2 + the real check: a list that does not match the log fails the default
// post-check, which is what startup runs.
func TestDefaultPostCheckRejectsWrongList(t *testing.T) {
	path := legacyLog(t)
	if err := os.WriteFile(ledger.LeafListPath(path), []byte(strings.Repeat("0", 64)+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := defaultPostCheck(path); err == nil {
		t.Fatal("default post-check must reject a list that does not match the log")
	}
}

// Q3: a state log that changes after it was verified is refused and nothing is
// written; the log is not touched.
func TestStateLogChangedAfterVerificationRefused(t *testing.T) {
	path := legacyLog(t)
	o := opts(path, false, false, &bytes.Buffer{})
	o.afterPlan = func() { appendByte(t, path) }
	dir := filepath.Dir(path)
	before := dirNames(t, dir)
	err := run(o)
	if err == nil || !strings.Contains(err.Error(), "changed while it was verified") {
		t.Fatalf("want refusal after a change at plan time, got %v", err)
	}
	if got := dirNames(t, dir); strings.Join(got, ",") != strings.Join(before, ",") {
		t.Fatal("plan-time change: nothing may be backed up or written")
	}
}

// Q3: a state log that changes between the backups and the write is refused;
// the backups are kept and no list is written.
func TestStateLogChangedBeforeWriteRefused(t *testing.T) {
	path := legacyLog(t)
	o := opts(path, false, false, &bytes.Buffer{})
	o.beforeWrite = func() { appendByte(t, path) }
	err := run(o)
	if err == nil || !strings.Contains(err.Error(), "changed after it was verified") {
		t.Fatalf("want refusal after a change before the write, got %v", err)
	}
	if _, err := os.Stat(ledger.LeafListPath(path)); err == nil {
		t.Fatal("changed log: no leaf list may be written")
	}
	if _, err := os.Stat(path + backupInfix + fixedStamp); err != nil {
		t.Fatalf("backups are kept after the guard refuses: %v", err)
	}
}

// Q3 (mtime half): a change that leaves the size alone but moves the modification
// time is still a change, so the run is refused and nothing is written.
func TestStateLogMtimeOnlyChangeRefused(t *testing.T) {
	path := legacyLog(t)
	o := opts(path, false, false, &bytes.Buffer{})
	o.beforeWrite = func() {
		old := time.Unix(1000000000, 0)
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	err := run(o)
	if err == nil || !strings.Contains(err.Error(), "changed after it was verified") {
		t.Fatalf("want refusal after an mtime-only change, got %v", err)
	}
	if _, err := os.Stat(ledger.LeafListPath(path)); err == nil {
		t.Fatal("mtime-only change: no leaf list may be written")
	}
}

// R1: a list that appears after the plan, so that WriteLeafList refuses to
// replace it, belongs to someone else. The run returns the refusal and must not
// roll back (delete) that list.
func TestForeignListNotDeletedWhenWriteRefused(t *testing.T) {
	path := legacyLog(t)
	o := opts(path, false, false, &bytes.Buffer{})
	o.beforeWrite = func() {
		if err := os.WriteFile(ledger.LeafListPath(path), []byte("foreign\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	err := run(o)
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("run must refuse when a list appears before the write, got %v", err)
	}
	if strings.Contains(err.Error(), "removed") || strings.Contains(err.Error(), "restored") {
		t.Fatalf("a refused write must not report a rollback: %v", err)
	}
	got, rerr := os.ReadFile(ledger.LeafListPath(path))
	if rerr != nil || string(got) != "foreign\n" {
		t.Fatalf("foreign list was deleted or changed: content=%q err=%v", got, rerr)
	}
}

func appendByte(t *testing.T, path string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("\n"); err != nil {
		t.Fatal(err)
	}
	f.Close()
}

// installThenFail stands in for ledger.WriteLeafList when the directory fsync
// fails after the rename. The real list is installed first, and the error is
// reported the way WriteLeafList reports a post-rename failure.
func installThenFail(t *testing.T) func(string, []ledger.Record, bool) error {
	return func(logPath string, records []ledger.Record, replace bool) error {
		if err := ledger.WriteLeafList(logPath, records, replace); err != nil {
			t.Fatalf("install: %v", err)
		}
		return fmt.Errorf("%w: fsync dir: injected post-rename failure", ledger.ErrListInstalled)
	}
}

// R3: a failure after the rename leaves the new list in place. The run must roll
// it back, as for a failed post-check: the replaced list comes back from its
// backup, and the post-check is not reached.
func TestPostRenameFailureRestoresReplacedList(t *testing.T) {
	path := legacyLog(t)
	if err := os.WriteFile(ledger.LeafListPath(path), []byte("stale\n"), 0600); err != nil {
		t.Fatal(err)
	}
	o := opts(path, false, true, &bytes.Buffer{})
	o.writeList = installThenFail(t)
	o.postCheck = func(string) error { t.Error("post-check must not run after a failed write"); return nil }
	err := run(o)
	if err == nil || !strings.Contains(err.Error(), "after install") || !strings.Contains(err.Error(), "restored") {
		t.Fatalf("want a rolled-back post-rename error, got %v", err)
	}
	got, rerr := os.ReadFile(ledger.LeafListPath(path))
	if rerr != nil || string(got) != "stale\n" {
		t.Fatalf("replaced list must be restored after a post-rename failure: %q %v", got, rerr)
	}
	if _, err := os.Stat(path + backupInfix + fixedStamp); err != nil {
		t.Fatalf("state log backup must be kept: %v", err)
	}
}

// R3: when no list existed, a failure after the rename removes the list this run
// installed.
func TestPostRenameFailureRemovesNewListWhenNoneExisted(t *testing.T) {
	path := legacyLog(t)
	o := opts(path, false, false, &bytes.Buffer{})
	o.writeList = installThenFail(t)
	err := run(o)
	if err == nil || !strings.Contains(err.Error(), "the new leaf list was removed") {
		t.Fatalf("want a rolled-back post-rename error, got %v", err)
	}
	if _, err := os.Stat(ledger.LeafListPath(path)); !os.IsNotExist(err) {
		t.Fatalf("new leaf list must be removed after a post-rename failure (stat err=%v)", err)
	}
}

// R3: a failure before the rename installs nothing, so the run does not roll back
// and the list that was there stays as it was.
func TestPreRenameFailureDoesNotRollBack(t *testing.T) {
	path := legacyLog(t)
	if err := os.WriteFile(ledger.LeafListPath(path), []byte("stale\n"), 0600); err != nil {
		t.Fatal(err)
	}
	o := opts(path, false, true, &bytes.Buffer{})
	o.writeList = func(string, []ledger.Record, bool) error {
		return fmt.Errorf("ledger: create temp leaf list: injected")
	}
	err := run(o)
	if err == nil || !strings.Contains(err.Error(), "nothing rewritten") {
		t.Fatalf("want a pre-rename refusal, got %v", err)
	}
	if strings.Contains(err.Error(), "restored") || strings.Contains(err.Error(), "removed") {
		t.Fatalf("a pre-rename failure must not report a rollback: %v", err)
	}
	got, rerr := os.ReadFile(ledger.LeafListPath(path))
	if rerr != nil || string(got) != "stale\n" {
		t.Fatalf("pre-rename failure must leave the list alone: %q %v", got, rerr)
	}
}
