package promotion

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// File names inside the Oracle data dir, next to replication_heads.json and
// replica_state.json (design §3.2, §3.6).
const (
	RecordFile    = "promotion.json"
	HighWaterFile = "epoch_high_water.json"
)

// The seams keep the durable write path testable (same pattern as
// rental/store.go): a test can fail the flush or record the step order.
// Production always uses the real os functions.
var (
	fsyncFileFn = func(f *os.File) error { return f.Sync() }
	openDirFn   = func(dir string) (*os.File, error) { return os.Open(dir) }
	fsyncDirFn  = func(d *os.File) error { return d.Sync() }
	renameFn    = os.Rename
)

// WriteRecord validates rec and writes it to dir/promotion.json durably: temp
// file, fsync, directory fsync, rename, directory fsync. On any error the old
// file (if any) is unchanged.
func WriteRecord(dir string, rec Record) error {
	body, err := Encode(rec)
	if err != nil {
		return err
	}
	return writeDurable(filepath.Join(dir, RecordFile), body)
}

// ReadRecord reads dir/promotion.json. It returns (nil, nil) when the file
// does not exist, and an error for anything unreadable or invalid (fail
// closed: a corrupt record never reads as "no promotion").
func ReadRecord(dir string) (*Record, error) {
	path := filepath.Join(dir, RecordFile)
	data, err := readCapped(path, MaxRecordBytes)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("promotion: read record: %w", err)
	}
	rec, err := Decode(data)
	if err != nil {
		return nil, err
	}
	return &rec, nil
}

func readCapped(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	if st.Size() > limit {
		return nil, fmt.Errorf("%s is %d bytes, limit %d", path, st.Size(), limit)
	}
	buf := make([]byte, st.Size())
	if _, err := f.ReadAt(buf, 0); err != nil && st.Size() > 0 {
		return nil, err
	}
	return buf, nil
}

func writeDurable(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	closed, committed := false, false
	defer func() {
		if !closed {
			f.Close()
		}
		if !committed {
			os.Remove(tmp)
		}
	}()
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := fsyncFileFn(f); err != nil {
		return fmt.Errorf("promotion: fsync %s: %w", filepath.Base(path), err)
	}
	if err := f.Close(); err != nil {
		return err
	}
	closed = true
	if err := syncDir(dir); err != nil {
		return err
	}
	if err := renameFn(tmp, path); err != nil {
		return err
	}
	committed = true
	return syncDir(dir)
}

func syncDir(dir string) error {
	d, err := openDirFn(dir)
	if err != nil {
		return fmt.Errorf("promotion: open dir: %w", err)
	}
	if err := fsyncDirFn(d); err != nil {
		d.Close()
		return fmt.Errorf("promotion: fsync dir: %w", err)
	}
	return d.Close()
}
