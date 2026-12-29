package workflowrec

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sync"

	keyring "github.com/zalando/go-keyring"
)

// OS keystore backend for the store key (T-1019). go-keyring picks the
// platform backend at build time: macOS Keychain (via /usr/bin/security),
// Windows Credential Manager, and the Secret Service D-Bus API on Linux and
// the BSDs. Any other platform returns an error, which fails closed.

const (
	keystoreService = "knirv.workflowrec"
	keystoreAccount = "store-key-v1"
)

// ErrKeyConflict means the keystore and the T-1013 profile file hold different
// keys. Neither is touched; recordings sealed under either key stay readable.
var ErrKeyConflict = errors.New("workflowrec: keystore and profile keys differ; migration refused")

// secretStore is the subset of go-keyring the provider uses. Tests inject a fake.
type secretStore interface {
	Get(service, user string) (string, error)
	Set(service, user, password string) error
}

type goKeyringStore struct{}

func (goKeyringStore) Get(service, user string) (string, error) {
	return keyring.Get(service, user)
}

func (goKeyringStore) Set(service, user, password string) error {
	return keyring.Set(service, user, password)
}

// OSKeyProvider keeps the store key in the OS keystore. Nothing is written to
// disk. Every keystore failure is ErrKeyUnavailable, so recording is refused.
type OSKeyProvider struct {
	store secretStore
	mu    sync.Mutex
	key   []byte
}

// NewOSKeyProvider returns a provider backed by the platform keystore.
func NewOSKeyProvider() *OSKeyProvider {
	return &OSKeyProvider{store: goKeyringStore{}}
}

func newOSKeyProvider(s secretStore) *OSKeyProvider {
	return &OSKeyProvider{store: s}
}

// Key returns the store key. With create set it generates and stores a key
// when none exists, then reads it back to confirm the write.
func (p *OSKeyProvider) Key(create bool) ([]byte, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.key != nil {
		return p.key, nil
	}
	k, err := p.load(create)
	if err != nil {
		return nil, err
	}
	p.key = k
	return k, nil
}

func (p *OSKeyProvider) load(create bool) ([]byte, error) {
	enc, err := p.store.Get(keystoreService, keystoreAccount)
	switch {
	case err == nil:
		return decodeStoreKey(enc)
	case errors.Is(err, keyring.ErrNotFound):
		if !create {
			return nil, ErrKeyUnavailable
		}
		k := make([]byte, storeKeySize)
		if _, err := rand.Read(k); err != nil {
			return nil, ErrKeyUnavailable
		}
		if err := p.store.Set(keystoreService, keystoreAccount, base64.StdEncoding.EncodeToString(k)); err != nil {
			return nil, keystoreErr("write failed", err)
		}
		enc, err := p.store.Get(keystoreService, keystoreAccount)
		if err != nil {
			return nil, keystoreErr("read-back failed", err)
		}
		got, err := decodeStoreKey(enc)
		if err != nil {
			return nil, err
		}
		if subtle.ConstantTimeCompare(got, k) != 1 {
			return nil, keystoreErr("read-back mismatch", errors.New("stored key differs"))
		}
		return got, nil
	default:
		return nil, keystoreErr("read failed", err)
	}
}

// keystoreErr wraps a keystore error. The message holds no key bytes.
func keystoreErr(stage string, err error) error {
	return fmt.Errorf("%w: OS keystore %s: %s", ErrKeyUnavailable, stage, err.Error())
}

func decodeStoreKey(enc string) ([]byte, error) {
	k, err := base64.StdEncoding.DecodeString(enc)
	if err != nil || len(k) != storeKeySize {
		return nil, ErrKeyUnavailable
	}
	return k, nil
}

// MigrateProfileKeyToKeystore moves the T-1013 profile key into the keystore.
// It is idempotent. The profile file is zeroed and removed only after the
// keystore is confirmed to hold the same key. On any failure the profile file
// stays, so the call can be retried.
func MigrateProfileKeyToKeystore(profilePath string, p *OSKeyProvider) error {
	profile, err := os.ReadFile(profilePath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil || len(profile) != storeKeySize {
		return ErrKeyUnavailable
	}
	enc, gerr := p.store.Get(keystoreService, keystoreAccount)
	switch {
	case gerr == nil:
		cur, err := decodeStoreKey(enc)
		if err != nil {
			return err
		}
		if subtle.ConstantTimeCompare(cur, profile) != 1 {
			return ErrKeyConflict
		}
	case errors.Is(gerr, keyring.ErrNotFound):
		if err := p.store.Set(keystoreService, keystoreAccount, base64.StdEncoding.EncodeToString(profile)); err != nil {
			return keystoreErr("write failed", err)
		}
		enc, err := p.store.Get(keystoreService, keystoreAccount)
		if err != nil {
			return keystoreErr("read-back failed", err)
		}
		cur, err := decodeStoreKey(enc)
		if err != nil {
			return err
		}
		if subtle.ConstantTimeCompare(cur, profile) != 1 {
			return keystoreErr("read-back mismatch", errors.New("stored key differs"))
		}
	default:
		return keystoreErr("read failed", gerr)
	}
	return zeroAndRemove(profilePath, len(profile))
}

func zeroAndRemove(path string, n int) error {
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	if _, err := f.Write(make([]byte, n)); err != nil {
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
	return os.Remove(path)
}

// NewKeystoreRecorder creates a recorder whose store key lives in the OS
// keystore. Capture is refused, with the reason, when no keystore is usable
// (for example headless Linux without a Secret Service). A T-1013 profile key
// is migrated into the keystore first.
func NewKeystoreRecorder(dir string, redactor *Redactor) (*Recorder, error) {
	return newKeystoreRecorderWith(dir, redactor, goKeyringStore{})
}

func newKeystoreRecorderWith(dir string, redactor *Redactor, s secretStore) (*Recorder, error) {
	p := newOSKeyProvider(s)
	// Migrate before any key is created. Key(true) on an empty keystore would
	// store a fresh random key, and the legacy profile key would then conflict.
	if profilePath, err := DefaultProfileKeyPath(); err == nil {
		if err := MigrateProfileKeyToKeystore(profilePath, p); err != nil {
			return nil, fmt.Errorf("capture refused: profile key migration: %w", err)
		}
	}
	if _, err := p.Key(true); err != nil {
		return nil, fmt.Errorf("capture refused: %w", err)
	}
	return NewRecorderWithKeys(dir, redactor, p)
}
