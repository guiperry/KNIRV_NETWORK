package connection

// FileStore is the durable Store (Q499 O-3 A: server-local, fail closed).
//
// The whole table is one JSON file. Every write goes to a temporary file in the
// same directory, is fsynced, then renamed over the real file and the directory
// is fsynced, so a crash or a failed write leaves either the old file or the new
// one, never a mix. A lock file (flock) serialises writers across processes, and
// every operation re-reads the file under the lock, so two FileStores on one path
// see each other's writes and the binding rules hold between them.
//
// Fail closed: a file that is empty, truncated, not strictly the expected JSON,
// of another version, or that breaks an invariant (a duplicate id, a grant bound
// twice, two active connections for one pair) is refused with ErrCorruptStore.
// It is never repaired or overwritten. A missing file is an empty table.
//
// Lock wait is bounded (default 5 s, FileStoreOptions.LockTimeout): a process
// that holds the lock for longer makes the others fail closed with ErrLockTimeout
// instead of hanging every request.
//
// After the rename the new file IS the stored state. If the directory fsync that
// follows fails, the write is reported as SUCCESS (the state is on disk and
// visible), and the sync error is kept for SyncError(): reporting a failure for a
// persisted state would leave a Connection nobody was told about.
//
// flock is a Unix call; this store targets the Linux KNIRVSERVER.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	fileStoreVersion   = 1
	defaultLockTimeout = 5 * time.Second
	lockPollInterval   = 10 * time.Millisecond
)

// ErrLockTimeout is returned when the store lock could not be taken in time. It
// wraps ErrStore, so Service refuses (fail closed).
var ErrLockTimeout = fmt.Errorf("%w: timed out waiting for the store lock", ErrStore)

// FileStoreOptions tunes a FileStore. The zero value is the default.
type FileStoreOptions struct {
	// LockTimeout bounds the wait for the file lock. Zero means 5 s.
	LockTimeout time.Duration
}

type fileDoc struct {
	Version     int          `json:"version"`
	Connections []Connection `json:"connections"`
}

// FileStore is a Store kept in one file.
type FileStore struct {
	path        string
	lockTimeout time.Duration
	mu          sync.Mutex
	syncErr     error // last directory-fsync failure after a successful rename
	// beforeRename is a test seam: it runs after the temporary file is written and
	// synced, and before the rename. An error aborts the write.
	beforeRename func(tmpPath string) error
	// syncDirFn is a test seam replacing syncDir.
	syncDirFn func(dir string) error
}

// OpenFileStore opens (and validates) the store at path with default options.
func OpenFileStore(path string) (*FileStore, error) {
	return OpenFileStoreWith(path, FileStoreOptions{})
}

// OpenFileStoreWith opens (and validates) the store at path. It fails closed on a
// corrupt file. The parent directory is created with mode 0700. Temporary files
// left by an earlier crashed write (named <file>.tmp-*, this store's own prefix)
// are removed, under the exclusive lock so a live writer's file is never touched.
func OpenFileStoreWith(path string, opts FileStoreOptions) (*FileStore, error) {
	if path == "" {
		return nil, fmt.Errorf("%w: empty store path", ErrStore)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrStore, err)
	}
	f := &FileStore{path: path, lockTimeout: opts.LockTimeout}
	if f.lockTimeout <= 0 {
		f.lockTimeout = defaultLockTimeout
	}
	unlock, err := f.lock(true)
	if err != nil {
		return nil, err
	}
	defer unlock()
	if _, err := f.read(); err != nil {
		return nil, err
	}
	f.removeStaleTemps()
	return f, nil
}

// SyncError returns the last directory-fsync error that followed a successful
// rename (nil if none). The write that hit it was reported as a success.
func (f *FileStore) SyncError() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.syncErr
}

// removeStaleTemps deletes leftover temp files of this store (same directory,
// prefix <file>.tmp-, regular files only). The caller holds the exclusive lock.
func (f *FileStore) removeStaleTemps() {
	entries, err := os.ReadDir(filepath.Dir(f.path))
	if err != nil {
		return
	}
	prefix := filepath.Base(f.path) + ".tmp-"
	for _, e := range entries {
		if e.Type().IsRegular() && strings.HasPrefix(e.Name(), prefix) {
			_ = os.Remove(filepath.Join(filepath.Dir(f.path), e.Name()))
		}
	}
}

func (f *FileStore) lock(exclusive bool) (func(), error) {
	lf, err := os.OpenFile(f.path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("%w: lock file: %v", ErrStore, err)
	}
	how := syscall.LOCK_SH
	if exclusive {
		how = syscall.LOCK_EX
	}
	deadline := time.Now().Add(f.lockTimeout)
	for {
		err := syscall.Flock(int(lf.Fd()), how|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			lf.Close()
			return nil, fmt.Errorf("%w: lock: %v", ErrStore, err)
		}
		if time.Now().After(deadline) {
			lf.Close()
			return nil, ErrLockTimeout
		}
		time.Sleep(lockPollInterval)
	}
	return func() {
		_ = syscall.Flock(int(lf.Fd()), syscall.LOCK_UN)
		_ = lf.Close()
	}, nil
}

// read loads and validates the file. The caller holds the lock.
func (f *FileStore) read() (*table, error) {
	raw, err := os.ReadFile(f.path)
	if errors.Is(err, os.ErrNotExist) {
		return newTable(), nil
	}
	if err != nil {
		return nil, fmt.Errorf("%w: read: %v", ErrStore, err)
	}
	var doc fileDoc
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrCorruptStore, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: trailing data after the table", ErrCorruptStore)
	}
	if doc.Version != fileStoreVersion {
		return nil, fmt.Errorf("%w: unsupported version %d", ErrCorruptStore, doc.Version)
	}
	return loadTable(doc.Connections)
}

// write replaces the file with t, atomically. The caller holds the exclusive lock.
func (f *FileStore) write(t *table) error {
	data, err := json.MarshalIndent(fileDoc{Version: fileStoreVersion, Connections: t.list()}, "", "  ")
	if err != nil {
		return fmt.Errorf("%w: encode: %v", ErrStore, err)
	}
	dir := filepath.Dir(f.path)
	tmp, err := os.CreateTemp(dir, filepath.Base(f.path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("%w: temp file: %v", ErrStore, err)
	}
	tmpPath := tmp.Name()
	fail := func(err error) error {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("%w: %v", ErrStore, err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		return fail(err)
	}
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		return fail(err)
	}
	if err := tmp.Sync(); err != nil {
		return fail(err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("%w: %v", ErrStore, err)
	}
	if f.beforeRename != nil {
		if err := f.beforeRename(tmpPath); err != nil {
			_ = os.Remove(tmpPath)
			return fmt.Errorf("%w: %v", ErrStore, err)
		}
	}
	if err := os.Rename(tmpPath, f.path); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("%w: rename: %v", ErrStore, err)
	}
	// The rename happened: the new file is the stored state. A failure below does
	// not undo it, so it is recorded, not returned (see the header comment).
	syncFn := syncDir
	if f.syncDirFn != nil {
		syncFn = f.syncDirFn
	}
	f.syncErr = syncFn(dir)
	return nil
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("%w: open directory: %v", ErrStore, err)
	}
	defer d.Close()
	if err := d.Sync(); err != nil {
		return fmt.Errorf("%w: sync directory: %v", ErrStore, err)
	}
	return nil
}

func (f *FileStore) view(fn func(t *table)) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	unlock, err := f.lock(false)
	if err != nil {
		return err
	}
	defer unlock()
	t, err := f.read()
	if err != nil {
		return err
	}
	fn(t)
	return nil
}

// Put implements Store. The check and the write happen under the exclusive lock on
// the freshly read file.
func (f *FileStore) Put(c Connection) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	unlock, err := f.lock(true)
	if err != nil {
		return err
	}
	defer unlock()
	t, err := f.read()
	if err != nil {
		return err
	}
	if err := t.put(c); err != nil {
		return err
	}
	return f.write(t)
}

// Get implements Store.
func (f *FileStore) Get(connectionID string) (c Connection, ok bool, err error) {
	err = f.view(func(t *table) { c, ok = t.get(connectionID) })
	return c, ok, err
}

// ByGrant implements Store.
func (f *FileStore) ByGrant(grantID string) (id string, ok bool, err error) {
	err = f.view(func(t *table) { id, ok = t.byGrant[grantID] })
	return id, ok, err
}

// ByPair implements Store.
func (f *FileStore) ByPair(cortexID, stemID string) (id string, ok bool, err error) {
	err = f.view(func(t *table) { id, ok = t.byPair[pairKey(cortexID, stemID)] })
	return id, ok, err
}
