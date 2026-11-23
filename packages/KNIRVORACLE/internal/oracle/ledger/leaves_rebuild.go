package ledger

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ErrListInstalled marks a WriteLeafList failure that happened after the rename.
// The new list is already in place under the list's name when this is returned,
// so the caller must roll it back. Failures before the rename do not wrap it:
// nothing was installed.
var ErrListInstalled = errors.New("ledger: leaf list is installed but its directory fsync failed")

// fsyncDirFn fsyncs the directory that holds the leaf list after the rename.
// Production always uses the real fsync. The seam lets a test make the post-rename
// step fail.
var fsyncDirFn = func(d *os.File) error { return d.Sync() }

// openDirFn opens the directory that holds the leaf list so it can be fsynced
// after the rename. Production always uses os.Open. The seam lets a test make
// the open fail after the list is installed.
var openDirFn = func(dir string) (*os.File, error) { return os.Open(dir) }

// This file holds the read-only and atomic-write helpers used by the one-time
// leaf-list rebuild tool (cmd/ledger-leaves-rewrite). Startup never calls them.
// Inspection does not go through Open, so it has no side effects on the state log
// or the leaf list. The tool's post-check does use Open, after the list is written.

// InspectLog reads the state log at path without creating or modifying any file.
// It runs the same integrity checks as Open (per-record hash, hash chain, batch
// checksum). A tampered, truncated-in-the-middle or otherwise unverifiable log is
// an error and nothing is repaired. tornTail reports an undecodable final line,
// which readRecords silently drops at startup; the rebuild tool refuses such a
// log rather than guessing what the operator wants done with it.
func InspectLog(path string) (records []Record, tornTail bool, err error) {
	records, _, err = readRecords(path)
	if err != nil {
		return nil, false, err
	}
	tornTail, err = lastLineUndecodable(path)
	if err != nil {
		return nil, false, err
	}
	return records, tornTail, nil
}

// lastLineUndecodable reports whether the last non-empty line of the log cannot
// be decoded as a record or a batch frame.
func lastLineUndecodable(path string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, fmt.Errorf("ledger: read %s: %w", path, err)
	}
	defer f.Close()

	var last []byte
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		if len(scanner.Bytes()) == 0 {
			continue
		}
		last = append(last[:0], scanner.Bytes()...)
	}
	if err := scanner.Err(); err != nil {
		return false, fmt.Errorf("ledger: scan %s: %w", path, err)
	}
	if len(last) == 0 {
		return false, nil
	}
	return !lineDecodes(last), nil
}

// WriteLeafList atomically replaces (or creates) the leaf-hash list for logPath
// with one hash per record, in sequence order. The bytes go to a uniquely named
// temporary file in the same directory, are fsynced, renamed over the target, and
// the directory is fsynced. A temporary file left behind by a crash is never read
// as the list. If replaceExisting is false and the list already exists, nothing
// is written.
//
// An error that wraps ErrListInstalled means the rename already happened, so the
// new list is in place and the caller must roll it back. Any other error means
// no list was installed by this call.
func WriteLeafList(logPath string, records []Record, replaceExisting bool) error {
	target := LeafListPath(logPath)
	if !replaceExisting {
		if _, err := os.Lstat(target); err == nil {
			return fmt.Errorf("ledger: leaf list %s already exists", filepath.Base(target))
		} else if !os.IsNotExist(err) {
			return fmt.Errorf("ledger: stat leaf list: %w", err)
		}
	}

	var b strings.Builder
	for _, r := range records {
		b.WriteString(r.Hash)
		b.WriteByte('\n')
	}

	dir := filepath.Dir(target)
	tmp, err := os.CreateTemp(dir, filepath.Base(target)+".tmp-*")
	if err != nil {
		return fmt.Errorf("ledger: create temp leaf list: %w", err)
	}
	tmpName := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			tmp.Close()
			os.Remove(tmpName)
		}
	}()

	if err := writeAll(tmp, []byte(b.String())); err != nil {
		return fmt.Errorf("ledger: write temp leaf list: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		return fmt.Errorf("ledger: fsync temp leaf list: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("ledger: close temp leaf list: %w", err)
	}
	if err := os.Rename(tmpName, target); err != nil {
		return fmt.Errorf("ledger: rename leaf list: %w", err)
	}
	committed = true

	// Both failures below come after the rename, so they wrap ErrListInstalled.
	d, err := openDirFn(dir)
	if err != nil {
		return fmt.Errorf("%w: open dir for fsync: %w", ErrListInstalled, err)
	}
	defer d.Close()
	if err := fsyncDirFn(d); err != nil {
		return fmt.Errorf("%w: fsync dir: %w", ErrListInstalled, err)
	}
	return nil
}
