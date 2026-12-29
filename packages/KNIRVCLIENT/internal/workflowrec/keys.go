package workflowrec

import (
	"crypto/rand"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// ErrKeyUnavailable means no store key can be obtained. Writes are refused and
// reads fail. The error never carries key material.
var ErrKeyUnavailable = errors.New("workflowrec: store key unavailable; recording refused")

// legacyKeyFileName is the key file that Part 1 kept beside the recordings. It
// is read only by MigrateLegacyKey and removed once migration succeeds.
const legacyKeyFileName = ".key"

// KeyProvider supplies the 256-bit key that seals every recording (T-1013).
// Key(true) may generate and persist a key on first use. Key(false) never
// creates one. A provider must never write key material into the recordings
// directory.
type KeyProvider interface {
	Key(create bool) ([]byte, error)
}

// ProfileKeyProvider keeps the store key in a per-user file outside the
// recordings directory, mode 0600. A copied recordings folder alone cannot be
// decrypted. This is the fallback provider; OS keystore backends are a follow-up.
type ProfileKeyProvider struct {
	path string
	mu   sync.Mutex
	key  []byte
}

// NewProfileKeyProvider returns a provider that keeps its key at path.
func NewProfileKeyProvider(path string) *ProfileKeyProvider {
	return &ProfileKeyProvider{path: path}
}

// DefaultProfileKeyPath is <user config dir>/knirv/workflowrec.key.
func DefaultProfileKeyPath() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", ErrKeyUnavailable
	}
	return filepath.Join(base, "knirv", "workflowrec.key"), nil
}

// Key returns the profile key. With create set it generates the key when none
// exists. Errors never include key bytes or the path's contents.
func (p *ProfileKeyProvider) Key(create bool) ([]byte, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.key != nil {
		return p.key, nil
	}
	b, err := os.ReadFile(p.path)
	switch {
	case err == nil:
	case errors.Is(err, fs.ErrNotExist) && create:
		b, err = createKeyFile(p.path)
		if err != nil {
			return nil, ErrKeyUnavailable
		}
	default:
		return nil, ErrKeyUnavailable
	}
	if len(b) != storeKeySize {
		return nil, ErrKeyUnavailable
	}
	p.key = b
	return b, nil
}

// createKeyFile writes a new random key with O_EXCL. If another writer created
// it first, that key is read back.
func createKeyFile(p string) ([]byte, error) {
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return nil, err
	}
	k := make([]byte, storeKeySize)
	if _, err := rand.Read(k); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return os.ReadFile(p)
	}
	if err != nil {
		return nil, err
	}
	if _, err := f.Write(k); err != nil {
		_ = f.Close()
		return nil, err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	return k, nil
}

// storeKey returns the provider key. A recorder without a provider fails closed.
func (r *Recorder) storeKey(create bool) ([]byte, error) {
	if r.keys == nil {
		return nil, ErrKeyUnavailable
	}
	return r.keys.Key(create)
}

// insideDir reports whether p is dir or lies under it. Any path error counts
// as inside, so the check fails closed.
func insideDir(dir, p string) bool {
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return true
	}
	absP, err := filepath.Abs(p)
	if err != nil {
		return true
	}
	rel, err := filepath.Rel(absDir, absP)
	if err != nil {
		return true
	}
	return rel == "." || !strings.HasPrefix(rel, "..")
}

// MigrateLegacyKey re-seals recordings written under the legacy key file that
// sat in the recordings directory. Each recording is re-encrypted under the
// provider key and replaced atomically. The legacy file is overwritten with
// zeros and removed only after every recording opens under the new key. On any
// failure the legacy file stays and the call can be retried. Migration is
// idempotent: recordings already under the provider key are skipped.
func (r *Recorder) MigrateLegacyKey() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	legacyPath := filepath.Join(r.dir, legacyKeyFileName)
	legacy, err := os.ReadFile(legacyPath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(legacy) != storeKeySize {
		return ErrDecrypt
	}
	newKey, err := r.storeKey(true)
	if err != nil {
		return err
	}
	ids, err := r.listIDsLocked()
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := r.migrateOneLocked(id, legacy, newKey); err != nil {
			return errors.New("workflowrec: migrate " + id + ": " + err.Error())
		}
	}
	return overwriteAndRemove(legacyPath)
}

// migrateOneLocked re-seals one recording. Callers must hold r.mu.
func (r *Recorder) migrateOneLocked(id string, legacy, newKey []byte) error {
	p, err := r.path(id)
	if err != nil {
		return err
	}
	blob, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	if _, err := open(newKey, blob); err == nil {
		return nil
	}
	plain, err := open(legacy, blob)
	if err != nil {
		return err
	}
	sealed, err := seal(newKey, plain)
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, sealed, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// overwriteAndRemove zeroes a key file in place, syncs it, then removes it.
func overwriteAndRemove(p string) error {
	info, err := os.Stat(p)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(p, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	if _, err := f.Write(make([]byte, info.Size())); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Remove(p)
}
