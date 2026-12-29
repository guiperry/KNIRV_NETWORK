package workflowrec

import (
	"encoding/base64"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	keyring "github.com/zalando/go-keyring"
)

// fakeStore is an in-memory secretStore. Errors are injected per call.
type fakeStore struct {
	items    map[string]string
	getErr   error
	setErr   error
	setCalls int
}

func newFakeStore() *fakeStore { return &fakeStore{items: map[string]string{}} }

func (f *fakeStore) Get(service, user string) (string, error) {
	if f.getErr != nil {
		return "", f.getErr
	}
	v, ok := f.items[service+"/"+user]
	if !ok {
		return "", keyring.ErrNotFound
	}
	return v, nil
}

func (f *fakeStore) Set(service, user, password string) error {
	f.setCalls++
	if f.setErr != nil {
		return f.setErr
	}
	f.items[service+"/"+user] = password
	return nil
}

func isolateConfigHome(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("HOME", dir)
	return dir
}

func TestOSKeyCreateThenReadSameKey(t *testing.T) {
	st := newFakeStore()
	k1, err := newOSKeyProvider(st).Key(true)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if len(k1) != storeKeySize {
		t.Fatalf("key len %d, want %d", len(k1), storeKeySize)
	}
	k2, err := newOSKeyProvider(st).Key(false)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if string(k1) != string(k2) {
		t.Fatal("reopened key differs from created key")
	}
}

func TestOSKeyNoCreateOnEmptyStore(t *testing.T) {
	st := newFakeStore()
	_, err := newOSKeyProvider(st).Key(false)
	if !errors.Is(err, ErrKeyUnavailable) {
		t.Fatalf("want ErrKeyUnavailable, got %v", err)
	}
	if st.setCalls != 0 {
		t.Fatal("Key(false) wrote to the keystore")
	}
}

func TestOSKeyLockedKeystoreFailsClosed(t *testing.T) {
	st := newFakeStore()
	st.getErr = errors.New("org.freedesktop.secrets: collection locked")
	_, err := newOSKeyProvider(st).Key(true)
	if !errors.Is(err, ErrKeyUnavailable) {
		t.Fatalf("want ErrKeyUnavailable, got %v", err)
	}
	if st.setCalls != 0 {
		t.Fatal("locked keystore must not be written")
	}
}

func TestOSKeyWriteFailureRefusesWithoutKeyLeak(t *testing.T) {
	st := newFakeStore()
	st.setErr = errors.New("denied")
	_, err := newOSKeyProvider(st).Key(true)
	if !errors.Is(err, ErrKeyUnavailable) {
		t.Fatalf("want ErrKeyUnavailable, got %v", err)
	}
	for _, v := range st.items {
		if strings.Contains(err.Error(), v) {
			t.Fatal("error message carries key material")
		}
	}
}

func TestOSKeyRejectsMalformedStoredKey(t *testing.T) {
	st := newFakeStore()
	st.items[keystoreService+"/"+keystoreAccount] = base64.StdEncoding.EncodeToString([]byte("short"))
	_, err := newOSKeyProvider(st).Key(true)
	if !errors.Is(err, ErrKeyUnavailable) {
		t.Fatalf("want ErrKeyUnavailable, got %v", err)
	}
}

func TestOSKeyNeverWritesDataOrProfileFiles(t *testing.T) {
	home := isolateConfigHome(t)
	st := newFakeStore()
	if _, err := newOSKeyProvider(st).Key(true); err != nil {
		t.Fatal(err)
	}
	var found []string
	_ = filepath.Walk(home, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			found = append(found, p)
		}
		return nil
	})
	if len(found) != 0 {
		t.Fatalf("keystore provider wrote files: %v", found)
	}
}

func TestCaptureRefusedWhenNoKeystore(t *testing.T) {
	isolateConfigHome(t)
	st := newFakeStore()
	st.getErr = errors.New("The name org.freedesktop.secrets was not provided by any .service files")
	dir := t.TempDir()
	rec, err := newKeystoreRecorderWith(dir, nil, st)
	if err == nil || rec != nil {
		t.Fatal("capture must refuse when no keystore is available")
	}
	if !errors.Is(err, ErrKeyUnavailable) {
		t.Fatalf("want ErrKeyUnavailable, got %v", err)
	}
	if !strings.Contains(err.Error(), "secrets") {
		t.Fatalf("refusal should say why: %v", err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Fatal("refused capture wrote into the recordings dir")
	}
}

func TestCaptureEnabledWithKeystore(t *testing.T) {
	isolateConfigHome(t)
	st := newFakeStore()
	rec, err := newKeystoreRecorderWith(t.TempDir(), nil, st)
	if err != nil || rec == nil {
		t.Fatalf("capture should enable: %v", err)
	}
}

func TestMigrateProfileKeyMovesToKeystore(t *testing.T) {
	dir := t.TempDir()
	profile := filepath.Join(dir, "workflowrec.key")
	key := randomKey(t)
	if err := os.WriteFile(profile, key, 0o600); err != nil {
		t.Fatal(err)
	}
	st := newFakeStore()
	if err := MigrateProfileKeyToKeystore(profile, newOSKeyProvider(st)); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	got, err := newOSKeyProvider(st).Key(false)
	if err != nil || string(got) != string(key) {
		t.Fatal("keystore does not hold the profile key after migration")
	}
	if _, err := os.Stat(profile); !os.IsNotExist(err) {
		t.Fatal("profile key file still present after migration")
	}
}

func TestMigrateSameKeyAlreadyInStoreRemovesProfile(t *testing.T) {
	dir := t.TempDir()
	profile := filepath.Join(dir, "workflowrec.key")
	key := randomKey(t)
	if err := os.WriteFile(profile, key, 0o600); err != nil {
		t.Fatal(err)
	}
	st := newFakeStore()
	st.items[keystoreService+"/"+keystoreAccount] = base64.StdEncoding.EncodeToString(key)
	if err := MigrateProfileKeyToKeystore(profile, newOSKeyProvider(st)); err != nil {
		t.Fatalf("idempotent migrate: %v", err)
	}
	if _, err := os.Stat(profile); !os.IsNotExist(err) {
		t.Fatal("profile key should be removed once the store holds it")
	}
}

func TestMigrateConflictKeepsBothKeys(t *testing.T) {
	dir := t.TempDir()
	profile := filepath.Join(dir, "workflowrec.key")
	if err := os.WriteFile(profile, randomKey(t), 0o600); err != nil {
		t.Fatal(err)
	}
	st := newFakeStore()
	st.items[keystoreService+"/"+keystoreAccount] = base64.StdEncoding.EncodeToString(randomKey(t))
	err := MigrateProfileKeyToKeystore(profile, newOSKeyProvider(st))
	if !errors.Is(err, ErrKeyConflict) {
		t.Fatalf("want ErrKeyConflict, got %v", err)
	}
	if _, err := os.Stat(profile); err != nil {
		t.Fatal("profile key must survive a conflict")
	}
}

func TestMigrateWriteFailureKeepsProfile(t *testing.T) {
	dir := t.TempDir()
	profile := filepath.Join(dir, "workflowrec.key")
	if err := os.WriteFile(profile, randomKey(t), 0o600); err != nil {
		t.Fatal(err)
	}
	st := newFakeStore()
	st.setErr = errors.New("denied")
	if err := MigrateProfileKeyToKeystore(profile, newOSKeyProvider(st)); err == nil {
		t.Fatal("migration must fail when the keystore write fails")
	}
	if _, err := os.Stat(profile); err != nil {
		t.Fatal("profile key must survive a failed migration")
	}
}

func TestMigrateNoProfileIsNoop(t *testing.T) {
	st := newFakeStore()
	if err := MigrateProfileKeyToKeystore(filepath.Join(t.TempDir(), "none.key"), newOSKeyProvider(st)); err != nil {
		t.Fatalf("no profile key should be a no-op: %v", err)
	}
	if st.setCalls != 0 {
		t.Fatal("no-op migration wrote to the keystore")
	}
}

// Exercises the real go-keyring wrapper through its in-memory mock backend.
func TestRealKeyringMockRoundTrip(t *testing.T) {
	keyring.MockInit()
	k1, err := NewOSKeyProvider().Key(true)
	if err != nil {
		t.Fatalf("create via mock keyring: %v", err)
	}
	k2, err := NewOSKeyProvider().Key(false)
	if err != nil || string(k1) != string(k2) {
		t.Fatalf("mock keyring round trip failed: %v", err)
	}
}

// Regression (T-1019 rework): a legacy profile key must migrate into an empty
// keystore before any random key is generated, and no second Set may happen.
func TestRecorderMigratesLegacyProfileFirst(t *testing.T) {
	isolateConfigHome(t)
	profile, err := DefaultProfileKeyPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(profile), 0o700); err != nil {
		t.Fatal(err)
	}
	key := randomKey(t)
	if err := os.WriteFile(profile, key, 0o600); err != nil {
		t.Fatal(err)
	}
	st := newFakeStore()
	rec, err := newKeystoreRecorderWith(t.TempDir(), nil, st)
	if err != nil || rec == nil {
		t.Fatalf("legacy migration must enable capture: %v", err)
	}
	if got := st.items[keystoreService+"/"+keystoreAccount]; got != base64.StdEncoding.EncodeToString(key) {
		t.Fatal("keystore does not hold the legacy profile key")
	}
	if st.setCalls != 1 {
		t.Fatalf("expected exactly one keystore write (migration), got %d", st.setCalls)
	}
	if _, err := os.Stat(profile); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("profile key file not removed after migration")
	}
}

// Regression: a keystore holding a different key refuses migration and keeps
// both keys; capture is refused, not silently switched to a new key.
func TestRecorderConflictKeepsProfileKey(t *testing.T) {
	isolateConfigHome(t)
	profile, err := DefaultProfileKeyPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(profile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(profile, randomKey(t), 0o600); err != nil {
		t.Fatal(err)
	}
	st := newFakeStore()
	st.items[keystoreService+"/"+keystoreAccount] = base64.StdEncoding.EncodeToString(randomKey(t))
	rec, err := newKeystoreRecorderWith(t.TempDir(), nil, st)
	if rec != nil || !errors.Is(err, ErrKeyConflict) {
		t.Fatalf("want ErrKeyConflict refusal, got rec=%v err=%v", rec != nil, err)
	}
	if _, err := os.Stat(profile); err != nil {
		t.Fatal("profile key removed despite conflict")
	}
}
