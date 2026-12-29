package workflowrec

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeKeys is an in-memory KeyProvider. Its key never touches disk.
type fakeKeys struct {
	key []byte
	err error
}

func (f *fakeKeys) Key(create bool) ([]byte, error) {
	if f.err != nil {
		return nil, f.err
	}
	if f.key == nil {
		if !create {
			return nil, ErrKeyUnavailable
		}
		f.key = make([]byte, storeKeySize)
		if _, err := rand.Read(f.key); err != nil {
			return nil, err
		}
	}
	return f.key, nil
}

func randomKey(t *testing.T) []byte {
	t.Helper()
	k := make([]byte, storeKeySize)
	if _, err := rand.Read(k); err != nil {
		t.Fatal(err)
	}
	return k
}

// assertNoKeyInDir fails if any file under dir holds key bytes or is a key file.
func assertNoKeyInDir(t *testing.T, dir string, key []byte) {
	t.Helper()
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if d.Name() == legacyKeyFileName {
			t.Fatalf("key file written under the data dir: %s", p)
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if len(key) > 0 && bytes.Contains(raw, key) {
			t.Fatalf("key bytes found in %s", p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func recordOne(t *testing.T, r *Recorder) string {
	t.Helper()
	id, err := r.Start(granted(), "keys")
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := r.Observe(Context{}, "click", "ordinary step"); err != nil {
		t.Fatalf("Observe: %v", err)
	}
	if _, err := r.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	return id
}

func TestKeyNeverUnderDataDir(t *testing.T) {
	r, dir, fk := newTestRecorderKeys(t)
	recordOne(t, r)
	if fk.key == nil {
		t.Fatal("provider key was never used")
	}
	assertNoKeyInDir(t, dir, fk.key)
}

func TestProviderFailureRefusesWrite(t *testing.T) {
	r, dir, fk := newTestRecorderKeys(t)
	fk.err = ErrKeyUnavailable
	if _, err := r.Start(granted(), "no key"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := r.Observe(Context{}, "click", "step"); err != nil {
		t.Fatalf("Observe: %v", err)
	}
	if _, err := r.Stop(); !errors.Is(err, ErrKeyUnavailable) {
		t.Fatalf("Stop without key: %v; want ErrKeyUnavailable", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".json") || strings.HasSuffix(e.Name(), ".tmp") {
			t.Fatalf("write happened without a key: %s", e.Name())
		}
	}
}

func TestNilProviderFailsClosed(t *testing.T) {
	if _, err := NewRecorderWithKeys(t.TempDir(), nil, nil); !errors.Is(err, ErrKeyUnavailable) {
		t.Fatalf("nil provider: %v; want ErrKeyUnavailable", err)
	}
}

func TestDataFolderAloneCannotDecrypt(t *testing.T) {
	r, dir, fk := newTestRecorderKeys(t)
	id := recordOne(t, r)
	raw, err := os.ReadFile(filepath.Join(dir, id+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := open(fk.key, raw); err != nil {
		t.Fatalf("sanity: own key cannot open record: %v", err)
	}
	stolen, err := NewRecorderWithKeys(dir, nil, &fakeKeys{key: randomKey(t)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stolen.Load(id); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("Load with a foreign key: %v; want ErrDecrypt", err)
	}
}

func TestProfileKeyOutsideRecordingsDir(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "rec")
	if _, err := NewRecorderWithKeys(dir, nil, NewProfileKeyProvider(filepath.Join(dir, "k"))); err == nil {
		t.Fatal("profile key inside the recordings dir was accepted")
	}

	keyPath := filepath.Join(base, "cfg", "workflowrec.key")
	r, err := NewRecorderWithKeys(dir, nil, NewProfileKeyProvider(keyPath))
	if err != nil {
		t.Fatalf("NewRecorderWithKeys: %v", err)
	}
	id := recordOne(t, r)

	info, err := os.Stat(keyPath)
	if err != nil {
		t.Fatalf("profile key missing: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("profile key mode %o; want 0600", info.Mode().Perm())
	}
	key, err := NewProfileKeyProvider(keyPath).Key(false)
	if err != nil {
		t.Fatal(err)
	}
	assertNoKeyInDir(t, dir, key)

	again, err := NewRecorderWithKeys(dir, nil, NewProfileKeyProvider(keyPath))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := again.Load(id); err != nil {
		t.Fatalf("Load after restart with same profile key: %v", err)
	}
}

func writeRecording(t *testing.T, dir, id string, key []byte, text string) {
	t.Helper()
	rec := Recording{ID: id, Status: StatusPendingReview, Events: []Event{{Kind: "click", Text: text}}}
	data, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	blob, err := seal(key, data)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, id+".json"), blob, 0o600); err != nil {
		t.Fatal(err)
	}
}

const (
	idOne = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	idTwo = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

func TestMigrationFromLegacyKey(t *testing.T) {
	dir := t.TempDir()
	legacy := randomKey(t)
	if err := os.WriteFile(filepath.Join(dir, legacyKeyFileName), legacy, 0o600); err != nil {
		t.Fatal(err)
	}
	writeRecording(t, dir, idOne, legacy, "legacy text")

	fk := &fakeKeys{}
	r, err := NewRecorderWithKeys(dir, nil, fk)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.MigrateLegacyKey(); err != nil {
		t.Fatalf("MigrateLegacyKey: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, legacyKeyFileName)); !os.IsNotExist(err) {
		t.Fatalf("legacy key still on disk: %v", err)
	}
	got, err := r.Load(idOne)
	if err != nil {
		t.Fatalf("Load after migration: %v", err)
	}
	if len(got.Events) != 1 || got.Events[0].Text != "legacy text" {
		t.Fatalf("migrated content changed: %+v", got.Events)
	}
	raw, err := os.ReadFile(filepath.Join(dir, idOne+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := open(legacy, raw); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("legacy key still opens migrated record: %v", err)
	}
	assertNoKeyInDir(t, dir, fk.key)
	if err := r.MigrateLegacyKey(); err != nil {
		t.Fatalf("second MigrateLegacyKey: %v", err)
	}
}

func TestMigrationFailureKeepsLegacyKey(t *testing.T) {
	dir := t.TempDir()
	legacy := randomKey(t)
	if err := os.WriteFile(filepath.Join(dir, legacyKeyFileName), legacy, 0o600); err != nil {
		t.Fatal(err)
	}
	writeRecording(t, dir, idOne, legacy, "readable")
	writeRecording(t, dir, idTwo, randomKey(t), "sealed under an unknown key")

	r, err := NewRecorderWithKeys(dir, nil, &fakeKeys{})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.MigrateLegacyKey(); err == nil {
		t.Fatal("MigrateLegacyKey succeeded with an unreadable recording")
	}
	kept, err := os.ReadFile(filepath.Join(dir, legacyKeyFileName))
	if err != nil {
		t.Fatalf("legacy key removed after failed migration: %v", err)
	}
	if !bytes.Equal(kept, legacy) {
		t.Fatal("legacy key changed after failed migration")
	}
}

func TestMigrationWithoutProviderKeepsLegacyKey(t *testing.T) {
	dir := t.TempDir()
	legacy := randomKey(t)
	if err := os.WriteFile(filepath.Join(dir, legacyKeyFileName), legacy, 0o600); err != nil {
		t.Fatal(err)
	}
	writeRecording(t, dir, idOne, legacy, "text")
	r, err := NewRecorderWithKeys(dir, nil, &fakeKeys{err: ErrKeyUnavailable})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.MigrateLegacyKey(); !errors.Is(err, ErrKeyUnavailable) {
		t.Fatalf("MigrateLegacyKey without provider key: %v; want ErrKeyUnavailable", err)
	}
	if _, err := os.Stat(filepath.Join(dir, legacyKeyFileName)); err != nil {
		t.Fatalf("legacy key removed without a new key: %v", err)
	}
}
