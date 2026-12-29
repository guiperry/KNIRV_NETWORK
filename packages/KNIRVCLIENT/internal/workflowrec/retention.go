package workflowrec

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// SetRetention sets how long a recording is kept. The clock starts at the stop
// time, or at the start time for a recording that never stopped. d must be
// positive.
func (r *Recorder) SetRetention(d time.Duration) error {
	if d <= 0 {
		return errors.New("workflowrec: retention must be positive")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.retention = d
	return nil
}

// AddAdapterRemover registers a hook that deletes everything derived from one
// recording, such as trained adapters. Delete and purge run every hook before
// they remove the recording, and a failing hook keeps the recording so the
// delete can be retried. Hooks must be idempotent.
func (r *Recorder) AddAdapterRemover(fn func(id string) error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.removers = append(r.removers, fn)
}

// PurgeExpired removes recordings older than the retention period. It returns
// how many were removed. A file that cannot be decrypted is judged by its
// modification time.
func (r *Recorder) PurgeExpired() (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	ids, err := r.listIDsLocked()
	if err != nil {
		return 0, err
	}
	cutoff := r.now().Add(-r.retention)
	removed := 0
	var errs []error
	for _, id := range ids {
		expired, err := r.expiredLocked(id, cutoff)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !expired {
			continue
		}
		if err := r.removeLocked(id); err != nil {
			errs = append(errs, err)
			continue
		}
		removed++
	}
	return removed, errors.Join(errs...)
}

func (r *Recorder) expiredLocked(id string, cutoff time.Time) (bool, error) {
	rec, err := r.loadLocked(id)
	if err == nil {
		ref := rec.StoppedAt
		if ref.IsZero() {
			ref = rec.StartedAt
		}
		return ref.Before(cutoff), nil
	}
	p, perr := r.path(id)
	if perr != nil {
		return false, perr
	}
	info, serr := os.Stat(p)
	if errors.Is(serr, fs.ErrNotExist) {
		return false, nil
	}
	if serr != nil {
		return false, serr
	}
	return info.ModTime().Before(cutoff), nil
}

// DeleteAll removes every recording, cancels the active one, and runs the
// adapter removers for each recording. It also removes any legacy key file left
// in the recordings directory, and only when every recording was removed. The
// provider key is per user and is kept. If anything fails, the failed
// recordings are kept and the error is returned, so the delete can be retried.
func (r *Recorder) DeleteAll() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.active = nil
	r.activeBytes = 0
	ids, err := r.listIDsLocked()
	if err != nil {
		return err
	}
	var errs []error
	for _, id := range ids {
		if err := r.removeLocked(id); err != nil {
			errs = append(errs, err)
		}
	}
	if err := r.removeTempFilesLocked(); err != nil {
		errs = append(errs, err)
	}
	if len(errs) == 0 {
		if err := os.Remove(filepath.Join(r.dir, legacyKeyFileName)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// removeLocked runs the adapter removers, then deletes the recording file.
// Callers must hold r.mu.
func (r *Recorder) removeLocked(id string) error {
	p, err := r.path(id)
	if err != nil {
		return err
	}
	for _, fn := range r.removers {
		if err := fn(id); err != nil {
			return fmt.Errorf("workflowrec: adapter removal for %s: %w", id, err)
		}
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// listIDsLocked returns the ids of every well-formed recording file.
func (r *Recorder) listIDsLocked() ([]string, error) {
	entries, err := os.ReadDir(r.dir)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, recordingFileExt) {
			continue
		}
		id := strings.TrimSuffix(name, recordingFileExt)
		if idPattern.MatchString(id) {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

func (r *Recorder) removeTempFilesLocked() error {
	entries, err := os.ReadDir(r.dir)
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".tmp") {
			if err := os.Remove(filepath.Join(r.dir, e.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}
