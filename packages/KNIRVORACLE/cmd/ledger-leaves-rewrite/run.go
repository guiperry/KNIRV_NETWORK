// Command ledger-leaves-rewrite is a one-time, operator-run repair for state logs
// written before the leaf-hash list existed (PI_R2). It builds <log>.leaves from
// the records in an existing state log. It is never called at startup.
//
// Steps: verify the log without repairing it (refusing a torn tail or any
// integrity failure), check the state log has not changed while verifying, back
// up every file the run will touch (refusing if a backup target exists), check
// the state log has not changed since the backups were taken, write the list
// atomically, then reopen the ledger and confirm the list verifies. If that
// post-check fails, the list is put back as it was before the run.
//
// -truncate-torn-tail cuts an undecodable final line (a torn write) out of the
// state log. The log is backed up byte for byte first (refused if that backup
// cannot be written or does not match), and only the torn line is cut. A log with
// no torn tail is left alone. The operator runbook is RUNBOOK.md next to this file.
//
// The node must be stopped first. The tool takes no lock; it only detects a
// change to the state log by size and modification time.
package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/knirvcorp/knirvoracle/internal/oracle/ledger"
)

// options controls one run. Now is injected so tests can fix backup names.
// The hook, postCheck and writeList fields are test seams; they are nil in
// production.
type options struct {
	LogPath          string
	DryRun           bool
	Force            bool
	TruncateTornTail bool
	Now              func() time.Time
	Out              io.Writer

	afterPlan      func()                                                                    // runs after verification, before the first snapshot check
	beforeWrite    func()                                                                    // runs after the backups, before the second snapshot check
	postCheck      func(logPath string) error                                                // reopens and verifies; defaultPostCheck when nil
	writeList      func(logPath string, records []ledger.Record, replaceExisting bool) error // ledger.WriteLeafList when nil
	beforeCut      func()                                                                    // runs after the planned check, right before the torn-tail cut; nil in production
	tornCopy       func(src, dst string) error                                               // copies the state log to the torn-tail backup; copyExclusive when nil
	beforeTruncate func()                                                                    // runs after the torn-tail byte compare, right before the cut's stat recheck; nil in production
}

const backupInfix = ".pre-leafrewrite-"

// tornInfix names the byte-for-byte backup taken before a torn tail is cut.
const tornInfix = ".pre-truncate-torn-"

// tornPlan is the cut that -truncate-torn-tail makes.
type tornPlan struct {
	offset  int64  // byte offset where the torn final line starts
	dropped int64  // bytes the cut removes
	backup  string // full path of the byte-identical backup, made before the cut
}

// logSnapshot is the size and modification time of the state log at one moment.
type logSnapshot struct {
	size  int64
	mtime time.Time
}

func snapshotOf(info os.FileInfo) logSnapshot {
	return logSnapshot{size: info.Size(), mtime: info.ModTime()}
}

// run performs the rebuild described in the package comment. Every refusal
// returns an error before anything is written; once a write starts, a failure
// either rolls the list back or names the file to restore by hand.
func run(opts options) error {
	logPath := filepath.Clean(opts.LogPath)
	leafPath := ledger.LeafListPath(logPath)
	out := opts.Out
	if out == nil {
		out = io.Discard
	}
	postCheck := opts.postCheck
	if postCheck == nil {
		postCheck = defaultPostCheck
	}
	writeList := opts.writeList
	if writeList == nil {
		writeList = ledger.WriteLeafList
	}

	info, err := os.Stat(logPath)
	if err != nil {
		return fmt.Errorf("refused: state log not readable: %w", err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("refused: state log is not a regular file")
	}
	start := snapshotOf(info)

	leafExists, err := exists(leafPath)
	if err != nil {
		return fmt.Errorf("refused: stat leaf list: %w", err)
	}
	// Any existing leaf list blocks the rebuild unless -force is given, including a
	// zero-byte one. An older node start left an empty list behind, so that case
	// needs -force too; with -force the empty list is backed up before it is replaced.
	leafEmpty := false
	if leafExists {
		li, err := os.Lstat(leafPath)
		if err != nil {
			return fmt.Errorf("refused: stat leaf list: %w", err)
		}
		leafEmpty = li.Mode().IsRegular() && li.Size() == 0
	}
	if leafExists && !opts.Force {
		return fmt.Errorf("refused: leaf list already exists; nothing to rebuild (use -force to back it up and replace it)")
	}

	stamp := opts.Now().UTC().Format("20060102T150405Z")

	records, torn, err := ledger.InspectLog(logPath)
	if err != nil {
		return fmt.Errorf("refused: state log cannot be verified, not repaired: %w", err)
	}
	// -truncate-torn-tail plans the cut of a torn final line. The cut itself is made
	// only after verification and the snapshot check, behind a backup, and never by
	// a dry run.
	var tp *tornPlan
	if torn && opts.TruncateTornTail {
		tp, err = planTornTruncation(logPath, info.Size(), stamp)
		if err != nil {
			return err
		}
	}
	if torn && tp == nil {
		return fmt.Errorf("refused: state log ends in an undecodable line (crash tail); decide how to handle it manually first, or rerun with -truncate-torn-tail")
	}
	if opts.TruncateTornTail && !torn {
		fmt.Fprintln(out, "no torn tail: -truncate-torn-tail changed nothing")
	}
	if opts.afterPlan != nil {
		opts.afterPlan()
	}
	planned, err := os.Stat(logPath)
	if err != nil {
		return fmt.Errorf("refused: state log not readable after verification: %w", err)
	}
	if snapshotOf(planned) != start {
		return fmt.Errorf("refused: state log changed while it was verified (is the node still running?); nothing written")
	}

	if tp != nil && !opts.DryRun {
		// Still before any list or log backup: the torn line is cut, and the rest of
		// the run then starts again from the cut log.
		if opts.beforeCut != nil {
			opts.beforeCut()
		}
		cp := opts.tornCopy
		if cp == nil {
			cp = copyExclusive
		}
		if err := cutTornTail(logPath, tp, start, cp, opts.beforeTruncate); err != nil {
			return err
		}
		info, err = os.Stat(logPath)
		if err != nil {
			return fmt.Errorf("refused: state log not readable after torn-tail cut: %w", err)
		}
		start = snapshotOf(info)
		records, torn, err = ledger.InspectLog(logPath)
		if err != nil {
			return fmt.Errorf("refused: state log cannot be verified after the torn-tail cut, not repaired: %w", err)
		}
		if torn {
			return fmt.Errorf("refused: state log still ends in an undecodable line after the cut; nothing rewritten")
		}
		fmt.Fprintf(out, "torn tail backed up to %s and truncated at byte %d (dropped %d bytes)\n", filepath.Base(tp.backup), tp.offset, tp.dropped)
	}

	sources := []string{logPath}
	backups := []string{logPath + backupInfix + stamp}
	listBackup := leafPath + backupInfix + stamp
	if leafExists {
		sources = append(sources, leafPath)
		backups = append(backups, listBackup)
	}
	for _, b := range backups {
		taken, err := exists(b)
		if err != nil {
			return fmt.Errorf("refused: stat backup target: %w", err)
		}
		if taken {
			return fmt.Errorf("refused: backup target %s already exists", filepath.Base(b))
		}
	}

	fmt.Fprintf(out, "verified %d records (hash chain and batch checksums ok)\n", len(records))
	switch {
	case leafEmpty:
		fmt.Fprintln(out, "existing leaf list is empty (0 bytes); it will be backed up and replaced")
	case leafExists:
		fmt.Fprintln(out, "existing leaf list will be backed up and replaced (-force)")
	default:
		fmt.Fprintln(out, "no leaf list present; one will be created")
	}
	for i := range sources {
		fmt.Fprintf(out, "backup %s -> %s\n", filepath.Base(sources[i]), filepath.Base(backups[i]))
	}
	fmt.Fprintf(out, "write %s with %d lines\n", filepath.Base(leafPath), len(records))
	if tp != nil && opts.DryRun {
		fmt.Fprintf(out, "torn tail: %d bytes at byte %d would be backed up to %s and truncated\n", tp.dropped, tp.offset, filepath.Base(tp.backup))
	}

	if opts.DryRun {
		fmt.Fprintln(out, "dry run: nothing written")
		return nil
	}

	for i := range sources {
		if err := copyExclusive(sources[i], backups[i]); err != nil {
			return fmt.Errorf("backup failed, nothing rewritten (backups already made are kept): %w", err)
		}
	}
	fmt.Fprintln(out, "backups written and fsynced")

	if opts.beforeWrite != nil {
		opts.beforeWrite()
	}
	now, err := os.Stat(logPath)
	if err != nil || snapshotOf(now) != start {
		return fmt.Errorf("refused: state log changed after it was verified (is the node still running?); nothing rewritten, backups kept")
	}

	// Roll back only what this run wrote. A failure before the rename returns
	// without a rollback: this run installed no list, so a list that appeared in
	// the meantime is left alone. A failure after the rename wraps
	// ledger.ErrListInstalled: the new list is in place, so it is rolled back the
	// same way as a failed post-check.
	listWritten := false
	if err := writeList(logPath, records, leafExists); err != nil {
		if !errors.Is(err, ledger.ErrListInstalled) {
			return fmt.Errorf("leaf list write failed, nothing rewritten: %w", err)
		}
		listWritten = true
		return rolledBack(leafPath, listBackup, leafExists, fmt.Errorf("leaf list write failed after install: %w", err))
	}
	listWritten = true

	if err := postCheck(logPath); err != nil {
		if listWritten {
			return rolledBack(leafPath, listBackup, leafExists, fmt.Errorf("post-check failed: %w", err))
		}
		return err
	}
	fmt.Fprintf(out, "wrote %s; ledger reopens clean with %d records\n", filepath.Base(leafPath), len(records))
	return nil
}

// rolledBack puts the leaf list back the way it was before this run and returns
// cause, naming what was done. When the list existed, its backup is restored.
// When it did not, the new list is removed. If the rollback itself fails, the
// error tells the operator which file to restore by hand.
func rolledBack(leafPath, listBackup string, existed bool, cause error) error {
	if existed {
		if err := replaceFromBackup(listBackup, leafPath); err != nil {
			return fmt.Errorf("%w; rollback failed (%v): restore %s from %s by hand",
				cause, err, filepath.Base(leafPath), filepath.Base(listBackup))
		}
		return fmt.Errorf("%w; leaf list restored from %s", cause, filepath.Base(listBackup))
	}
	if err := os.Remove(leafPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("%w; rollback failed (%v): remove %s by hand", cause, err, filepath.Base(leafPath))
	}
	if err := syncDir(filepath.Dir(leafPath)); err != nil {
		return fmt.Errorf("%w; leaf list removed (dir fsync failed: %v)", cause, err)
	}
	return fmt.Errorf("%w; the new leaf list was removed", cause)
}

// defaultPostCheck reopens the ledger and checks the leaf list against it, the
// same check startup makes. It never writes.
func defaultPostCheck(logPath string) error {
	lg, err := ledger.Open(logPath)
	if err != nil {
		return fmt.Errorf("reopen failed: %w", err)
	}
	defer lg.Close()
	return lg.VerifyLeafList()
}

func exists(path string) (bool, error) {
	_, err := os.Lstat(path)
	if err == nil {
		return true, nil
	}
	if os.IsNotExist(err) {
		return false, nil
	}
	return false, err
}

// copyExclusive copies src to a new file dst, refusing if dst exists, and fsyncs
// the copy before returning.
func copyExclusive(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// replaceFromBackup atomically replaces dst with the bytes of src (temp file in
// the same directory, fsync, rename, directory fsync). src is left in place.
func replaceFromBackup(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	dir := filepath.Dir(dst)
	tmp, err := os.CreateTemp(dir, filepath.Base(dst)+".tmp-restore-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Rename(name, dst); err != nil {
		os.Remove(name)
		return err
	}
	return syncDir(dir)
}

// planTornTruncation returns the cut for an undecodable final line of a state log
// of size bytes, or nil when the log has no torn tail. It refuses when the backup
// name is taken. Nothing is written.
func planTornTruncation(logPath string, size int64, stamp string) (*tornPlan, error) {
	offset, torn, err := ledger.TornTailOffset(logPath)
	if err != nil {
		return nil, fmt.Errorf("refused: torn tail check: %w", err)
	}
	if !torn {
		return nil, nil
	}
	tp := &tornPlan{offset: offset, dropped: size - offset, backup: logPath + tornInfix + stamp}
	taken, err := exists(tp.backup)
	if err != nil {
		return nil, fmt.Errorf("refused: stat torn-tail backup target: %w", err)
	}
	if taken {
		return nil, fmt.Errorf("refused: backup target %s already exists", filepath.Base(tp.backup))
	}
	return tp, nil
}

// cutTornTail backs the state log up byte for byte, checks that the copy matches,
// and only then cuts the torn line. start is the snapshot the run verified; a log
// that has changed since is refused before anything is written. A refusal or a
// failure before the cut leaves the log unchanged, and the backup, if written, is
// kept. cp makes the backup (copyExclusive in production). The byte compare reads
// the log at one moment, so the log is statted again right before the truncate: a
// size or mtime change since start is refused. beforeTruncate is a test seam, nil
// in production, that runs after the compare and before that re-stat.
func cutTornTail(logPath string, tp *tornPlan, start logSnapshot, cp func(src, dst string) error, beforeTruncate func()) error {
	info, err := os.Stat(logPath)
	if err != nil || snapshotOf(info) != start {
		return fmt.Errorf("refused: state log changed before the torn-tail backup (is the node still running?); nothing truncated")
	}
	if err := cp(logPath, tp.backup); err != nil {
		return fmt.Errorf("torn-tail backup failed, nothing truncated: %w", err)
	}
	if err := syncDir(filepath.Dir(tp.backup)); err != nil {
		return fmt.Errorf("torn-tail backup dir fsync failed, nothing truncated: %w", err)
	}
	want, err := os.ReadFile(logPath)
	if err != nil {
		return fmt.Errorf("refused: read state log for the backup check, nothing truncated: %w", err)
	}
	got, err := os.ReadFile(tp.backup)
	if err != nil {
		return fmt.Errorf("refused: read torn-tail backup, nothing truncated: %w", err)
	}
	if !bytes.Equal(want, got) {
		return fmt.Errorf("refused: torn-tail backup %s differs from the state log; nothing truncated (backup kept)", filepath.Base(tp.backup))
	}
	if beforeTruncate != nil {
		beforeTruncate()
	}
	if now, err := os.Stat(logPath); err != nil || snapshotOf(now) != start {
		return fmt.Errorf("refused: state log changed after the torn-tail backup check (is the node still running?); nothing truncated (backup kept)")
	}
	if err := ledger.TruncateTornTailAt(logPath, tp.offset); err != nil {
		return fmt.Errorf("torn-tail truncate failed (backup %s kept): %w", filepath.Base(tp.backup), err)
	}
	return nil
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
