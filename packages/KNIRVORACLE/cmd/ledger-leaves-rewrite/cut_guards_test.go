package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/knirvcorp/knirvoracle/internal/oracle/ledger"
)

// Q91b V4 (run-level window): a torn log that changes between verification and the
// torn-tail backup is refused. Nothing is backed up, nothing is cut, and the log is
// left as the change made it. The window is the existing afterPlan seam.
func TestTornCutRefusedWhenLogChangesAfterVerification(t *testing.T) {
	path, full, _ := tornFixture(t, 10)
	dir := filepath.Dir(path)
	before := dirNames(t, dir)
	o := tornOpts(path, false, &bytes.Buffer{})
	o.afterPlan = func() { appendByte(t, path) }
	err := run(o)
	if err == nil || !strings.Contains(err.Error(), "changed while it was verified") {
		t.Fatalf("want refusal after a change before the torn-tail backup, got %v", err)
	}
	if got := dirNames(t, dir); strings.Join(got, ",") != strings.Join(before, ",") {
		t.Fatalf("refused torn cut must not back up or write anything: before %v after %v", before, got)
	}
	now, rerr := os.ReadFile(path)
	if rerr != nil {
		t.Fatal(rerr)
	}
	if len(now) != len(full)+1 || !bytes.HasPrefix(now, full) {
		t.Fatalf("refused torn cut changed the log beyond the external change: %d bytes, want %d", len(now), len(full)+1)
	}
}

// Q91b m7 (run-level): a CreateTemp failure before the rename must not be reported
// as an installed list. The directory turns read-only after the backups, so the
// real WriteLeafList fails at CreateTemp. The run must say nothing was rewritten,
// must not roll anything back, and must leave no list behind. Skipped as root,
// which ignores directory permissions.
func TestCreateTempFailureBeforeRenameIsNotReportedAsInstalled(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	path := legacyLog(t)
	raw, _ := os.ReadFile(path)
	dir := filepath.Dir(path)
	o := opts(path, false, false, &bytes.Buffer{})
	o.beforeWrite = func() {
		if err := os.Chmod(dir, 0500); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { os.Chmod(dir, 0700) })
	err := run(o)
	os.Chmod(dir, 0700)
	if err == nil {
		t.Fatal("CreateTemp in a read-only directory must fail the run")
	}
	if !strings.Contains(err.Error(), "create temp leaf list") {
		t.Fatalf("want the CreateTemp failure, got %v", err)
	}
	if !strings.Contains(err.Error(), "nothing rewritten") {
		t.Fatalf("pre-rename failure must say nothing was rewritten: %v", err)
	}
	if strings.Contains(err.Error(), "after install") || strings.Contains(err.Error(), "restored") || strings.Contains(err.Error(), "removed") {
		t.Fatalf("pre-rename failure must not report an installed list or a rollback: %v", err)
	}
	if _, serr := os.Stat(ledger.LeafListPath(path)); !os.IsNotExist(serr) {
		t.Fatalf("no leaf list may exist after a pre-rename failure (stat err=%v)", serr)
	}
	if now, _ := os.ReadFile(path); !bytes.Equal(now, raw) {
		t.Fatal("state log changed by a failed list write")
	}
	if _, serr := os.Stat(path + backupInfix + fixedStamp); serr != nil {
		t.Fatalf("the state log backup must be kept: %v", serr)
	}
}

// Seam V4 (cut-level, production guard in cutTornTail): the log changes after the
// planned check and right before the torn-tail cut. cutTornTail must refuse before
// it backs anything up, so no backup exists and the log holds only the external change.
func TestTornCutRefusedWhenLogChangesBeforeBackup(t *testing.T) {
	path, full, _ := tornFixture(t, 10)
	dir := filepath.Dir(path)
	before := dirNames(t, dir)
	o := tornOpts(path, false, &bytes.Buffer{})
	o.beforeCut = func() { appendByte(t, path) }
	err := run(o)
	if err == nil || !strings.Contains(err.Error(), "changed before the torn-tail backup") {
		t.Fatalf("want cut-level refusal after a change before the backup, got %v", err)
	}
	if got := dirNames(t, dir); strings.Join(got, ",") != strings.Join(before, ",") {
		t.Fatalf("refused cut must not back up or write anything: before %v after %v", before, got)
	}
	now, rerr := os.ReadFile(path)
	if rerr != nil {
		t.Fatal(rerr)
	}
	if len(now) != len(full)+1 || !bytes.HasPrefix(now, full) {
		t.Fatalf("refused cut changed the log beyond the external change: %d bytes, want %d", len(now), len(full)+1)
	}
}

// Seam V3 (backup byte-compare, production guard in cutTornTail): a torn-tail backup
// that does not match the state log must refuse the cut. The log stays exactly as it
// was, and the bad backup is kept for the operator.
func TestTornCutRefusedWhenBackupDiffersFromLog(t *testing.T) {
	path, full, _ := tornFixture(t, 10)
	o := tornOpts(path, false, &bytes.Buffer{})
	o.tornCopy = func(src, dst string) error {
		data, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		return os.WriteFile(dst, data[:len(data)/2], 0600) // short backup
	}
	err := run(o)
	if err == nil || !strings.Contains(err.Error(), "differs from the state log; nothing truncated (backup kept)") {
		t.Fatalf("want refusal for a short torn-tail backup, got %v", err)
	}
	now, rerr := os.ReadFile(path)
	if rerr != nil {
		t.Fatal(rerr)
	}
	if !bytes.Equal(now, full) {
		t.Fatalf("log changed by a refused cut: %d bytes, want %d", len(now), len(full))
	}
	if _, serr := os.Stat(path + tornInfix + fixedStamp); serr != nil {
		t.Fatalf("the bad torn-tail backup must be kept: %v", serr)
	}
}

// F1 (LedgerHard): a torn-tail backup of the same length as the state log but with
// different bytes must refuse the cut. A length-only comparison would pass it.
func TestTornCutRefusedWhenBackupSameLengthDiffers(t *testing.T) {
	path, full, _ := tornFixture(t, 10)
	o := tornOpts(path, false, &bytes.Buffer{})
	o.tornCopy = func(src, dst string) error {
		data, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		bad := append([]byte(nil), data...)
		bad[0] ^= 0xff
		return os.WriteFile(dst, bad, 0600)
	}
	err := run(o)
	if err == nil || !strings.Contains(err.Error(), "differs from the state log; nothing truncated (backup kept)") {
		t.Fatalf("want refusal for same-length corrupt torn-tail backup, got %v", err)
	}
	now, rerr := os.ReadFile(path)
	if rerr != nil {
		t.Fatal(rerr)
	}
	if !bytes.Equal(now, full) {
		t.Fatalf("log changed by a refused cut: %d bytes, want %d", len(now), len(full))
	}
}

// F3 (LedgerHard): the log changes after the torn-tail byte compare and before the
// truncate. The stat recheck must refuse: the log keeps the external change, the
// torn-tail backup (the pre-change bytes) is kept, and nothing is cut.
func TestTornCutRefusedWhenLogGrowsAfterBackupCompare(t *testing.T) {
	path, full, _ := tornFixture(t, 10)
	o := tornOpts(path, false, &bytes.Buffer{})
	o.beforeTruncate = func() { appendByte(t, path) }
	err := run(o)
	if err == nil || !strings.Contains(err.Error(), "changed after the torn-tail backup check") {
		t.Fatalf("want refusal after a change between the compare and the truncate, got %v", err)
	}
	now, rerr := os.ReadFile(path)
	if rerr != nil {
		t.Fatal(rerr)
	}
	if len(now) != len(full)+1 || !bytes.HasPrefix(now, full) {
		t.Fatalf("refused cut changed the log beyond the external change: %d bytes, want %d", len(now), len(full)+1)
	}
	backup, serr := os.ReadFile(path + tornInfix + fixedStamp)
	if serr != nil {
		t.Fatalf("the torn-tail backup must be kept: %v", serr)
	}
	if !bytes.Equal(backup, full) {
		t.Fatalf("torn-tail backup must hold the bytes verified before the change (%d vs %d)", len(backup), len(full))
	}
}

// F3 (LedgerHard), mtime-only: the log is rewritten with the same size but a later
// mtime between the compare and the truncate. A size-only recheck would truncate.
func TestTornCutRefusedWhenLogTouchedAfterBackupCompare(t *testing.T) {
	path, full, _ := tornFixture(t, 10)
	o := tornOpts(path, false, &bytes.Buffer{})
	o.beforeTruncate = func() {
		later := time.Now().Add(time.Hour)
		if err := os.Chtimes(path, later, later); err != nil {
			t.Fatal(err)
		}
	}
	err := run(o)
	if err == nil || !strings.Contains(err.Error(), "changed after the torn-tail backup check") {
		t.Fatalf("want refusal when only the mtime changed after the compare, got %v", err)
	}
	now, rerr := os.ReadFile(path)
	if rerr != nil {
		t.Fatal(rerr)
	}
	if !bytes.Equal(now, full) {
		t.Fatalf("log truncated despite mtime change: %d bytes, want %d", len(now), len(full))
	}
}

// Seam O5: the torn-tail backup copy must never overwrite an existing file. The
// O_EXCL guard in copyExclusive is what keeps a racing backup from clobbering data.
func TestCopyExclusiveRefusesExistingDst(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	dst := filepath.Join(dir, "dst")
	if err := os.WriteFile(src, []byte("new log bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, []byte("keep me"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := copyExclusive(src, dst); err == nil {
		t.Fatal("copyExclusive must refuse an existing destination")
	}
	got, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "keep me" {
		t.Fatalf("existing destination was overwritten: %q", got)
	}
}

// LedgerTest3 T3: the log is removed between the byte compare and the truncate. The
// stat recheck must refuse with its own message (a stat error is a refusal).
func TestTornCutRefusedWhenLogRemovedAfterCompare(t *testing.T) {
	path, _, _ := tornFixture(t, 10)
	o := tornOpts(path, false, &bytes.Buffer{})
	o.beforeTruncate = func() {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	err := run(o)
	if err == nil || !strings.Contains(err.Error(), "changed after the torn-tail backup check") {
		t.Fatalf("want refusal when the log vanishes after the compare, got %v", err)
	}
}

// LedgerTest3 T1: the size grows after the compare and the mtime is restored to the
// inspected value. A mtime-only recheck would truncate; the size check must refuse.
func TestTornCutRefusedWhenSizeChangesWithMtimeRestored(t *testing.T) {
	path, full, _ := tornFixture(t, 10)
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	orig := st.ModTime()
	o := tornOpts(path, false, &bytes.Buffer{})
	o.beforeTruncate = func() {
		appendByte(t, path)
		if err := os.Chtimes(path, orig, orig); err != nil {
			t.Fatal(err)
		}
	}
	err = run(o)
	if err == nil || !strings.Contains(err.Error(), "changed after the torn-tail backup check") {
		t.Fatalf("want refusal when size changed with mtime restored, got %v", err)
	}
	now, rerr := os.ReadFile(path)
	if rerr != nil {
		t.Fatal(rerr)
	}
	if len(now) != len(full)+1 {
		t.Fatalf("log truncated despite a size change: %d bytes", len(now))
	}
}

// LedgerTest3 T2: the mtime is touched between the backup copy and the byte compare
// (content identical). A recheck baseline re-taken after the copy would miss it.
func TestTornCutRefusedWhenMtimeTouchedBetweenBackupAndCompare(t *testing.T) {
	path, full, _ := tornFixture(t, 10)
	o := tornOpts(path, false, &bytes.Buffer{})
	o.tornCopy = func(src, dst string) error {
		if err := copyExclusive(src, dst); err != nil {
			return err
		}
		later := time.Now().Add(time.Hour)
		return os.Chtimes(src, later, later)
	}
	err := run(o)
	if err == nil || !strings.Contains(err.Error(), "changed after the torn-tail backup check") {
		t.Fatalf("want refusal when mtime is touched after the backup copy, got %v", err)
	}
	now, rerr := os.ReadFile(path)
	if rerr != nil {
		t.Fatal(rerr)
	}
	if !bytes.Equal(now, full) {
		t.Fatalf("log truncated despite mtime touch: %d bytes", len(now))
	}
}
