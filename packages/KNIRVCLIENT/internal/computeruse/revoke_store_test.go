package computeruse

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// newRevokeCore builds a Core over store whose verifier grants for pairing.
func newRevokeCore(t *testing.T, store RevokeStore, pairing string) *Core {
	t.Helper()
	c, err := NewCore(Config{
		Verifier: localVerifier(pairing),
		Drivers:  []Driver{&HostShellDriver{Runner: &fakeRunner{}}},
		Clock:    testClock,
		Revoked:  store,
	})
	if err != nil {
		t.Fatalf("NewCore: %v", err)
	}
	return c
}

// memRevokeStore is a RevokeStore whose Save can be made to fail.
type memRevokeStore struct {
	ids      []string
	loadErr  error
	saveFail bool
}

func (m *memRevokeStore) Load() ([]string, error) { return m.ids, m.loadErr }

func (m *memRevokeStore) Save(ids []string) error {
	if m.saveFail {
		return errors.New("disk full")
	}
	m.ids = append([]string(nil), ids...)
	return nil
}

func TestRevokeSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "revoked-pairings.json")
	c1 := newRevokeCore(t, FileRevokeStore{Path: path}, "p1")
	if _, err := c1.Handle([]byte("x")); err != nil {
		t.Fatalf("granted before revoke: %v", err)
	}
	if err := c1.RevokePairing("p1"); err != nil {
		t.Fatalf("RevokePairing: %v", err)
	}

	// New process: same store, no in-memory state carried over.
	c2 := newRevokeCore(t, FileRevokeStore{Path: path}, "p1")
	if _, err := c2.Handle([]byte("x")); err == nil || !strings.Contains(err.Error(), "pairing revoked") {
		t.Fatalf("revoked pairing granted after restart: %v", err)
	}
	c3 := newRevokeCore(t, FileRevokeStore{Path: path}, "p2")
	if _, err := c3.Handle([]byte("x")); err != nil {
		t.Fatalf("other pairing refused after restart: %v", err)
	}
}

func TestRevokeListMissingFileStartsEmpty(t *testing.T) {
	path := filepath.Join(t.TempDir(), "absent.json")
	c := newRevokeCore(t, FileRevokeStore{Path: path}, "p1")
	if _, err := c.Handle([]byte("x")); err != nil {
		t.Fatalf("missing store must start empty, got %v", err)
	}
}

func TestRevokeListCorruptFailsClosed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "revoked-pairings.json")
	const garbage = "{not json"
	if err := os.WriteFile(path, []byte(garbage), 0o600); err != nil {
		t.Fatal(err)
	}
	c := newRevokeCore(t, FileRevokeStore{Path: path}, "p2")
	if _, err := c.Handle([]byte("x")); err == nil || !strings.Contains(err.Error(), "revoke list unavailable") {
		t.Fatalf("corrupt store must refuse grants, got %v", err)
	}
	// Stop still works with the store broken.
	c.Stop("s1")
	// A revoke must not overwrite the unreadable file (that would drop its entries).
	if err := c.RevokePairing("p3"); err == nil {
		t.Fatal("revoke over a corrupt store must report the error")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != garbage {
		t.Fatalf("corrupt store was overwritten: %q", data)
	}
}

func TestRevokeListRejectsBadVersionAndEmptyID(t *testing.T) {
	cases := map[string]string{
		"version":  `{"version":2,"pairings":["p1"]}`,
		"empty id": `{"version":1,"pairings":[""]}`,
	}
	for name, body := range cases {
		path := filepath.Join(t.TempDir(), "revoked-pairings.json")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := (FileRevokeStore{Path: path}).Load(); err == nil {
			t.Fatalf("%s: Load accepted %s", name, body)
		}
	}
}

func TestRevokeSaveFailureFailsClosedUntilWritten(t *testing.T) {
	store := &memRevokeStore{saveFail: true}
	c := newRevokeCore(t, store, "p1")
	if err := c.RevokePairing("p1"); err == nil {
		t.Fatal("failed save must be reported")
	}
	// The revoke holds for this run.
	if _, err := c.Handle([]byte("x")); err == nil || !strings.Contains(err.Error(), "revoke list unavailable") {
		t.Fatalf("grants must be refused while the revoke is unsaved, got %v", err)
	}
	// A later successful write clears the fail-closed state.
	store.saveFail = false
	if err := c.RevokePairing("p2"); err != nil {
		t.Fatalf("retry revoke: %v", err)
	}
	if _, err := c.Handle([]byte("x")); err == nil || !strings.Contains(err.Error(), "pairing revoked") {
		t.Fatalf("p1 must stay revoked after retry, got %v", err)
	}
	c2 := newRevokeCore(t, store, "p3")
	if _, err := c2.Handle([]byte("x")); err != nil {
		t.Fatalf("after successful write, unrelated pairing refused: %v", err)
	}
}

func TestRevokeStoreFileIs0600AndLeavesNoTemp(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "revoked-pairings.json")
	if err := (FileRevokeStore{Path: path}).Save([]string{"p2", "p1"}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("store mode %o, want 0600", st.Mode().Perm())
	}
	if _, err := os.Stat(path + ".tmp"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("temp file left behind: %v", err)
	}
	ids, err := (FileRevokeStore{Path: path}).Load()
	if err != nil || len(ids) != 2 || ids[0] != "p1" || ids[1] != "p2" {
		t.Fatalf("Load = %v, %v", ids, err)
	}
}

func TestLocalRevokeSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "revoked-pairings.json")
	l1 := newLocal(t, LocalConfig{Verifier: localVerifier("p1"), RevokePath: path})
	if err := l1.RevokePairing("p1"); err != nil {
		t.Fatalf("RevokePairing: %v", err)
	}
	l2 := newLocal(t, LocalConfig{Verifier: localVerifier("p1"), RevokePath: path})
	if _, err := l2.Handle([]byte("x")); err == nil || !strings.Contains(err.Error(), "pairing revoked") {
		t.Fatalf("revoked pairing granted after restart: %v", err)
	}
}
