package connection

import (
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func durableStore(t *testing.T) Store {
	t.Helper()
	f, err := OpenFileStore(filepath.Join(t.TempDir(), "state", "connections.json"))
	if err != nil {
		t.Fatalf("OpenFileStore: %v", err)
	}
	return f
}

func TestFileStoreContract(t *testing.T) { storeContract(t, durableStore) }

func fileSum(t *testing.T, path string) [32]byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return sha256.Sum256(b)
}

// The restart test: bind, drop the service, rebuild from the store file. The
// rules must still hold, and the connection must still authorize.
func TestRestartKeepsConnectionGrantAndPairRules(t *testing.T) {
	path := filepath.Join(t.TempDir(), "connections.json")
	v := fakeVerifier{
		"G1": grant("g1", "cortex-a", "stem-1"),
		"G2": grant("g2", "cortex-a", "stem-1"),
		"G3": grant("g3", "cortex-b", "stem-1"),
	}
	st1, err := OpenFileStore(path)
	if err != nil {
		t.Fatal(err)
	}
	s1 := prefixedService(t, st1, v, nil, "one")
	bound, err := s1.Bind(BindRequest{CortexID: "cortex-a", StemID: "stem-1", Grant: []byte("G1"), HoldID: "hold-1"}, testNow)
	if err != nil {
		t.Fatal(err)
	}

	// "Restart": a new store and a new service over the same file.
	st2, err := OpenFileStore(path)
	if err != nil {
		t.Fatal(err)
	}
	s2 := prefixedService(t, st2, v, nil, "two")
	if err := s2.Authorize(bound.ConnectionID, "stem-1", testNow); err != nil {
		t.Fatalf("Authorize after restart: %v", err)
	}
	if err := s2.Authorize(bound.ConnectionID, "stem-other", testNow); !errors.Is(err, ErrStemMismatch) {
		t.Fatalf("other stem after restart: %v", err)
	}
	got, ok := s2.Get(bound.ConnectionID)
	if !ok || got.HoldID != "hold-1" || got.Proctor.ProctorID != bound.Proctor.ProctorID {
		t.Fatalf("restored connection = %+v", got)
	}
	if _, err := s2.Bind(BindRequest{CortexID: "cortex-a", StemID: "stem-1", Grant: []byte("G1")}, testNow); !errors.Is(err, ErrGrantAlreadyBound) {
		t.Fatalf("same grant after restart: got %v, want ErrGrantAlreadyBound", err)
	}
	if _, err := s2.Bind(BindRequest{CortexID: "cortex-a", StemID: "stem-1", Grant: []byte("G2")}, testNow); !errors.Is(err, ErrPairAlreadyBound) {
		t.Fatalf("second grant on the pair after restart: got %v, want ErrPairAlreadyBound", err)
	}
	// Another cortex on the same stem is a different pair: fine.
	if _, err := s2.Bind(BindRequest{CortexID: "cortex-b", StemID: "stem-1", Grant: []byte("G3")}, testNow); err != nil {
		t.Fatalf("different pair after restart: %v", err)
	}
}

func TestDisconnectPersistsAcrossRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "connections.json")
	v := fakeVerifier{"G1": grant("g1", "cortex-a", "stem-1"), "G2": grant("g2", "cortex-a", "stem-1")}
	st1, _ := OpenFileStore(path)
	rel := &fakeReleaser{}
	s1 := prefixedService(t, st1, v, rel, "one")
	c, err := s1.Bind(BindRequest{CortexID: "cortex-a", StemID: "stem-1", Grant: []byte("G1")}, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if err := s1.Disconnect(c.ConnectionID, testNow); err != nil {
		t.Fatal(err)
	}
	st2, _ := OpenFileStore(path)
	rel2 := &fakeReleaser{}
	s2 := prefixedService(t, st2, v, rel2, "two")
	if err := s2.Authorize(c.ConnectionID, "stem-1", testNow); !errors.Is(err, ErrDisconnected) {
		t.Fatalf("a disconnected connection authorizes after restart: %v", err)
	}
	got, _ := s2.Get(c.ConnectionID)
	if got.Status != StatusDisconnected || got.DisconnectedAtUnix == 0 || !got.AllowanceReleased {
		t.Fatalf("restored disconnect = %+v", got)
	}
	// The allowance was already released: a second Disconnect after restart does not release again.
	if err := s2.Disconnect(c.ConnectionID, testNow); err != nil || len(rel2.calls) != 0 {
		t.Fatalf("second disconnect: %v, calls=%v", err, rel2.calls)
	}
	// The grant stays spent; the pair is free for a fresh grant.
	if _, err := s2.Bind(BindRequest{CortexID: "cortex-a", StemID: "stem-1", Grant: []byte("G1")}, testNow); !errors.Is(err, ErrGrantAlreadyBound) {
		t.Fatalf("spent grant after restart: %v", err)
	}
	if _, err := s2.Bind(BindRequest{CortexID: "cortex-a", StemID: "stem-1", Grant: []byte("G2")}, testNow); err != nil {
		t.Fatalf("fresh grant on a freed pair after restart: %v", err)
	}
}

func TestFileStoreCorruptFileFailsClosed(t *testing.T) {
	good := `{"version":1,"connections":[]}`
	two := func(g1, g2, c1, c2 string) string {
		row := func(id, grant string) string {
			return `{"connection_id":"` + id + `","cortex_id":"cortex-a","stem_id":"stem-1","grant_id":"` + grant + `","grant_expires_at":9,"status":"active","bound_at":1,"allowance_released":false,"proctor":{"connection_id":"` + id + `","proctor_id":"p","server_id":"s","assigned_at":1}}`
		}
		return `{"version":1,"connections":[` + row(c1, g1) + `,` + row(c2, g2) + `]}`
	}
	cases := map[string]string{
		"garbage":                "not json at all",
		"empty file":             "",
		"truncated":              good[:len(good)-5],
		"wrong version":          `{"version":2,"connections":[]}`,
		"unknown field":          `{"version":1,"connections":[],"extra":1}`,
		"trailing data":          good + `{"version":1}`,
		"duplicate connection":   two("g1", "g2", "c1", "c1"),
		"grant bound twice":      two("g1", "g1", "c1", "c2"),
		"two active on one pair": two("g1", "g2", "c1", "c2"),
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "connections.json")
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			before := fileSum(t, path)
			if _, err := OpenFileStore(path); !errors.Is(err, ErrCorruptStore) {
				t.Fatalf("open: got %v, want ErrCorruptStore", err)
			}
			if fileSum(t, path) != before {
				t.Fatal("the corrupt file was modified (it must be left for the operator)")
			}
		})
	}
}

// A file that turns corrupt WHILE running: every operation refuses, nothing is
// authorized and nothing is overwritten.
func TestFileStoreCorruptAfterOpenRefusesEverything(t *testing.T) {
	path := filepath.Join(t.TempDir(), "connections.json")
	v := fakeVerifier{"G1": grant("g1", "cortex-a", "stem-1"), "G2": grant("g2", "cortex-b", "stem-1")}
	st, _ := OpenFileStore(path)
	s := prefixedService(t, st, v, nil, "one")
	c, err := s.Bind(BindRequest{CortexID: "cortex-a", StemID: "stem-1", Grant: []byte("G1")}, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"version":1,"conn`), 0o600); err != nil {
		t.Fatal(err)
	}
	before := fileSum(t, path)
	if err := s.Authorize(c.ConnectionID, "stem-1", testNow); !errors.Is(err, ErrCorruptStore) {
		t.Fatalf("Authorize on a corrupt file must refuse: %v", err)
	}
	if _, err := s.Bind(BindRequest{CortexID: "cortex-b", StemID: "stem-1", Grant: []byte("G2")}, testNow); !errors.Is(err, ErrCorruptStore) {
		t.Fatalf("Bind on a corrupt file must refuse: %v", err)
	}
	if err := s.Disconnect(c.ConnectionID, testNow); !errors.Is(err, ErrCorruptStore) {
		t.Fatalf("Disconnect on a corrupt file must refuse: %v", err)
	}
	if fileSum(t, path) != before {
		t.Fatal("a refused operation rewrote the corrupt file")
	}
}

// A write that fails before the rename must leave the previous file intact and
// leave no temporary file behind.
func TestFileStorePartialWriteKeepsPreviousState(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "connections.json")
	st, err := OpenFileStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Put(storedConn("c1", "cortex-a", "stem-1", "g1")); err != nil {
		t.Fatal(err)
	}
	before := fileSum(t, path)

	st.beforeRename = func(tmp string) error {
		// The temp file exists and holds the complete NEW table, but the rename never happens.
		if b, err := os.ReadFile(tmp); err != nil || !strings.Contains(string(b), `"c2"`) {
			t.Errorf("temp file before rename: %v", err)
		}
		return errors.New("power cut")
	}
	if err := st.Put(storedConn("c2", "cortex-b", "stem-1", "g2")); !errors.Is(err, ErrStore) {
		t.Fatalf("failed write: %v", err)
	}
	st.beforeRename = nil
	if fileSum(t, path) != before {
		t.Fatal("a failed write changed the stored file")
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp-") {
			t.Fatalf("temporary file left behind: %s", e.Name())
		}
	}
	reopened, err := OpenFileStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := reopened.Get("c1"); !ok {
		t.Fatal("previous state lost")
	}
	if _, ok, _ := reopened.Get("c2"); ok {
		t.Fatal("the failed write became visible")
	}
}

// A temp file left by a crash is never read as the table, and open removes it, but
// only files of this store's own prefix.
func TestOpenRemovesOnlyOwnStaleTempFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "connections.json")
	st, err := OpenFileStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Put(storedConn("c1", "cortex-a", "stem-1", "g1")); err != nil {
		t.Fatal(err)
	}
	own := filepath.Join(dir, "connections.json.tmp-crashed")
	keep := []string{"connections.json.bak", "other.json.tmp-1", "connections.jsonx.tmp-1", "notes.txt"}
	if err := os.WriteFile(own, []byte(`{"version":1,"conn`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, k := range keep {
		if err := os.WriteFile(filepath.Join(dir, k), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// A directory with the prefix is not a regular file: left alone.
	if err := os.Mkdir(filepath.Join(dir, "connections.json.tmp-dir"), 0o700); err != nil {
		t.Fatal(err)
	}
	re, err := OpenFileStore(path)
	if err != nil {
		t.Fatalf("a stale temp file broke open: %v", err)
	}
	if _, err := os.Stat(own); !os.IsNotExist(err) {
		t.Fatalf("own stale temp file not removed: %v", err)
	}
	for _, k := range append(keep, "connections.json.tmp-dir") {
		if _, err := os.Stat(filepath.Join(dir, k)); err != nil {
			t.Fatalf("%s must be left alone: %v", k, err)
		}
	}
	if _, ok, _ := re.Get("c1"); !ok {
		t.Fatal("state lost")
	}
}

// After a successful rename, a directory-fsync failure is NOT a write failure: the
// new state is on disk and visible; the error is kept for SyncError.
func TestDirSyncFailureAfterRenameStillSucceeds(t *testing.T) {
	path := filepath.Join(t.TempDir(), "connections.json")
	st, err := OpenFileStore(path)
	if err != nil {
		t.Fatal(err)
	}
	st.syncDirFn = func(string) error { return errors.New("dir sync boom") }
	if err := st.Put(storedConn("c1", "cortex-a", "stem-1", "g1")); err != nil {
		t.Fatalf("a persisted write was reported as failed: %v", err)
	}
	if st.SyncError() == nil {
		t.Fatal("the directory sync failure was not recorded")
	}
	st.syncDirFn = nil
	re, _ := OpenFileStore(path)
	if _, ok, _ := re.Get("c1"); !ok {
		t.Fatal("the connection is not in the file")
	}
	// The state is authoritative: the grant is spent, the pair is taken.
	if err := re.Put(storedConn("c2", "cortex-a", "stem-1", "g1")); !errors.Is(err, ErrGrantAlreadyBound) {
		t.Fatalf("persisted grant must be spent: %v", err)
	}
	if err := re.Put(storedConn("c3", "cortex-a", "stem-1", "g3")); !errors.Is(err, ErrPairAlreadyBound) {
		t.Fatalf("persisted pair must be taken: %v", err)
	}
	// A later good write clears the recorded error.
	if err := st.Put(storedConn("c4", "cortex-z", "stem-9", "g4")); err != nil || st.SyncError() != nil {
		t.Fatalf("later write: %v, sync error %v", err, st.SyncError())
	}
}

// holdLock takes the store's lock file the way another process would.
func holdLock(t *testing.T, path string, how int) func() {
	t.Helper()
	lf, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(lf.Fd()), how); err != nil {
		t.Fatal(err)
	}
	return func() { _ = syscall.Flock(int(lf.Fd()), syscall.LOCK_UN); _ = lf.Close() }
}

// A lock held too long makes every operation fail closed within the bound, not hang.
func TestLockTimeoutFailsClosed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "connections.json")
	st, err := OpenFileStoreWith(path, FileStoreOptions{LockTimeout: 150 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Put(storedConn("c1", "cortex-a", "stem-1", "g1")); err != nil {
		t.Fatal(err)
	}
	before := fileSum(t, path)
	release := holdLock(t, path, syscall.LOCK_EX)
	start := time.Now()
	if err := st.Put(storedConn("c2", "cortex-b", "stem-1", "g2")); !errors.Is(err, ErrLockTimeout) || !errors.Is(err, ErrStore) {
		t.Fatalf("Put under a held lock: %v", err)
	}
	if _, _, err := st.Get("c1"); !errors.Is(err, ErrLockTimeout) {
		t.Fatalf("Get under a held lock: %v", err)
	}
	if _, err := OpenFileStoreWith(path, FileStoreOptions{LockTimeout: 100 * time.Millisecond}); !errors.Is(err, ErrLockTimeout) {
		t.Fatalf("open under a held lock: %v", err)
	}
	if el := time.Since(start); el > 3*time.Second {
		t.Fatalf("operations were not bounded by the timeout: %v", el)
	}
	// Service refuses, never authorizes, while the store is locked.
	v := fakeVerifier{"G1": grant("g1", "cortex-a", "stem-1")}
	s := prefixedService(t, st, v, nil, "x")
	if err := s.Authorize("c1", "stem-1", testNow); !errors.Is(err, ErrLockTimeout) {
		t.Fatalf("Authorize under a held lock must refuse: %v", err)
	}
	release()
	if fileSum(t, path) != before {
		t.Fatal("a timed-out operation changed the file")
	}
	// A shared holder blocks writers but not readers.
	releaseShared := holdLock(t, path, syscall.LOCK_SH)
	if _, ok, err := st.Get("c1"); err != nil || !ok {
		t.Fatalf("read next to a shared lock: %v %v", ok, err)
	}
	if err := st.Put(storedConn("c2", "cortex-b", "stem-1", "g2")); !errors.Is(err, ErrLockTimeout) {
		t.Fatalf("write next to a shared lock: %v", err)
	}
	releaseShared()
	if err := st.Put(storedConn("c2", "cortex-b", "stem-1", "g2")); err != nil {
		t.Fatalf("after release: %v", err)
	}
}

// Lookup tells "not found" from "unreadable"; Get hides the error.
func TestLookupDistinguishesMissingFromUnreadable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "connections.json")
	st, _ := OpenFileStore(path)
	v := fakeVerifier{"G1": grant("g1", "cortex-a", "stem-1")}
	s := prefixedService(t, st, v, nil, "one")
	c, err := s.Bind(BindRequest{CortexID: "cortex-a", StemID: "stem-1", Grant: []byte("G1")}, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok, err := s.Lookup(c.ConnectionID); err != nil || !ok || got.ConnectionID != c.ConnectionID {
		t.Fatalf("Lookup = %+v %v %v", got, ok, err)
	}
	if _, ok, err := s.Lookup("nope"); err != nil || ok {
		t.Fatalf("missing: ok=%v err=%v", ok, err)
	}
	if err := os.WriteFile(path, []byte("garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.Lookup(c.ConnectionID); !errors.Is(err, ErrCorruptStore) || ok {
		t.Fatalf("unreadable: ok=%v err=%v", ok, err)
	}
	if _, ok := s.Get(c.ConnectionID); ok {
		t.Fatal("Get must keep failing closed")
	}
}

// A Disconnect whose write fails is not recorded and is reported.
func TestDisconnectWriteFailureIsReportedAndNotRecorded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "connections.json")
	v := fakeVerifier{"G1": grant("g1", "cortex-a", "stem-1")}
	st, _ := OpenFileStore(path)
	s := prefixedService(t, st, v, nil, "one")
	c, err := s.Bind(BindRequest{CortexID: "cortex-a", StemID: "stem-1", Grant: []byte("G1")}, testNow)
	if err != nil {
		t.Fatal(err)
	}
	st.beforeRename = func(string) error { return errors.New("disk full") }
	if err := s.Disconnect(c.ConnectionID, testNow); !errors.Is(err, ErrStore) {
		t.Fatalf("Disconnect with a failing write: %v", err)
	}
	st.beforeRename = nil
	if err := s.Authorize(c.ConnectionID, "stem-1", testNow); err != nil {
		t.Fatalf("the connection must still be active (nothing was persisted): %v", err)
	}
}

func TestFileStoreFilePermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s", "connections.json")
	st, err := OpenFileStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Put(storedConn("c1", "cortex-a", "stem-1", "g1")); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("file mode = %v, %v", fi.Mode().Perm(), err)
	}
	di, _ := os.Stat(filepath.Dir(path))
	if di.Mode().Perm() != 0o700 {
		t.Fatalf("directory mode = %v", di.Mode().Perm())
	}
}

func TestOpenFileStoreRefusesEmptyPath(t *testing.T) {
	if _, err := OpenFileStore(""); !errors.Is(err, ErrStore) {
		t.Fatalf("empty path: %v", err)
	}
}

// One Service per store instance, all on ONE file: the winner is decided by the
// store (flock + re-read), not by an in-process mutex. Run with -race.
func TestConcurrentBindDurableStoresOnOneFileOneWinner(t *testing.T) {
	path := filepath.Join(t.TempDir(), "connections.json")
	v := fakeVerifier{"G1": grant("g1", "cortex-a", "stem-1")}
	concurrentBind(t, func(prefix string) *Service {
		st, err := OpenFileStore(path)
		if err != nil {
			t.Fatal(err)
		}
		return prefixedService(t, st, v, nil, prefix)
	})
	st, _ := OpenFileStore(path)
	if _, ok, _ := st.ByGrant("g1"); !ok {
		t.Fatal("the winning bind is not in the file")
	}
}

// Same pair, different grants: one winner for the pair.
func TestConcurrentBindOnePairOneWinnerDurable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "connections.json")
	v := fakeVerifier{}
	reqs := make([]BindRequest, 0, 8)
	for i := 0; i < 8; i++ {
		g := "g" + string(rune('a'+i))
		v["G"+g] = grant(g, "cortex-a", "stem-1")
		reqs = append(reqs, BindRequest{CortexID: "cortex-a", StemID: "stem-1", Grant: []byte("G" + g)})
	}
	wins := make(chan bool, len(reqs))
	done := make(chan struct{})
	for i, r := range reqs {
		go func() {
			st, err := OpenFileStore(path)
			if err != nil {
				t.Error(err)
				wins <- false
				return
			}
			_, err = prefixedService(t, st, v, nil, string(rune('a'+i))).Bind(r, testNow)
			if err != nil && !errors.Is(err, ErrPairAlreadyBound) {
				t.Errorf("unexpected: %v", err)
			}
			wins <- err == nil
		}()
	}
	go func() {
		n := 0
		for i := 0; i < len(reqs); i++ {
			if <-wins {
				n++
			}
		}
		if n != 1 {
			t.Errorf("%d binds won the pair, want exactly 1", n)
		}
		close(done)
	}()
	<-done
}
