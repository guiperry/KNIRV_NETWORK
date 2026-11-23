package database

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/syndtr/goleveldb/leveldb"
	"github.com/syndtr/goleveldb/leveldb/storage"
)

// newMemAdapter returns an adapter over goleveldb's in-memory storage. No file is touched.
func newMemAdapter(t *testing.T) *LevelDBAdapter {
	t.Helper()
	db, err := leveldb.Open(storage.NewMemStorage(), nil)
	if err != nil {
		t.Fatalf("open mem leveldb: %v", err)
	}
	a, err := NewLevelDBAdapter(db)
	if err != nil {
		t.Fatalf("NewLevelDBAdapter: %v", err)
	}
	t.Cleanup(func() { _ = a.Close() })
	return a
}

// collect drains an iterator and returns its keys and values, releasing it.
func collect(it Iterator) (keys, vals []string) {
	defer it.Release()
	for it.Valid() {
		keys = append(keys, string(it.Key()))
		vals = append(vals, string(it.Value()))
		it.Next()
	}
	return keys, vals
}

func TestAdapterPutGetDeleteHas(t *testing.T) {
	a := newMemAdapter(t)
	if err := a.Put([]byte("k"), []byte("v")); err != nil {
		t.Fatalf("Put: %v", err)
	}
	got, err := a.Get([]byte("k"))
	if err != nil || string(got) != "v" {
		t.Fatalf("Get = %q, %v", got, err)
	}
	if ok, err := a.Has([]byte("k")); err != nil || !ok {
		t.Fatalf("Has = %v, %v", ok, err)
	}
	if err := a.Delete([]byte("k")); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if ok, _ := a.Has([]byte("k")); ok {
		t.Fatal("key still present after Delete")
	}
}

func TestAdapterMissingKeyIsErrNotFound(t *testing.T) {
	a := newMemAdapter(t)
	_, err := a.Get([]byte("absent"))
	if !errors.Is(err, leveldb.ErrNotFound) {
		t.Fatalf("Get(absent) error = %v, want leveldb.ErrNotFound", err)
	}
}

func TestAdapterBatchAppliesAllOperationsTogether(t *testing.T) {
	a := newMemAdapter(t)
	if err := a.Put([]byte("old"), []byte("x")); err != nil {
		t.Fatal(err)
	}

	b := a.NewBatch()
	b.Put([]byte("a"), []byte("1"))
	b.Put([]byte("b"), []byte("2"))
	b.Put([]byte("c"), []byte("3"))
	b.Delete([]byte("old"))
	if b.Count() != 4 {
		t.Fatalf("Count = %d, want 4", b.Count())
	}

	// Nothing is visible until WriteBatch.
	if ok, _ := a.Has([]byte("a")); ok {
		t.Fatal("batch op visible before WriteBatch")
	}
	if ok, _ := a.Has([]byte("old")); !ok {
		t.Fatal("delete visible before WriteBatch")
	}

	if err := a.WriteBatch(b); err != nil {
		t.Fatalf("WriteBatch: %v", err)
	}
	for _, k := range []string{"a", "b", "c"} {
		if ok, _ := a.Has([]byte(k)); !ok {
			t.Fatalf("batch put %q missing after WriteBatch", k)
		}
	}
	if ok, _ := a.Has([]byte("old")); ok {
		t.Fatal("batch delete not applied")
	}
}

func TestAdapterBatchClearEmptiesBatch(t *testing.T) {
	a := newMemAdapter(t)
	b := a.NewBatch()
	b.Put([]byte("a"), []byte("1"))
	b.Clear()
	if b.Count() != 0 {
		t.Fatalf("Count after Clear = %d", b.Count())
	}
	if err := a.WriteBatch(b); err != nil {
		t.Fatalf("WriteBatch(empty): %v", err)
	}
	if ok, _ := a.Has([]byte("a")); ok {
		t.Fatal("cleared op was written")
	}
}

func TestAdapterWriteBatchRefusesForeignBatch(t *testing.T) {
	a := newMemAdapter(t)
	err := a.WriteBatch(foreignBatch{})
	if err == nil {
		t.Fatal("WriteBatch accepted a foreign batch type")
	}
	if ok, _ := a.Has([]byte("x")); ok {
		t.Fatal("foreign batch wrote data")
	}
}

type foreignBatch struct{}

func (foreignBatch) Put(key, value []byte) {}
func (foreignBatch) Delete(key []byte)     {}
func (foreignBatch) Clear()                {}
func (foreignBatch) Count() int            { return 0 }

// The prefix range must include exactly the keys that start with the prefix.
// "a;0" (0x3b) and "a/9" (0x2f) sit just outside "a:" (0x3a) and must be excluded.
func TestAdapterIteratorPrefixRangeIsExact(t *testing.T) {
	a := newMemAdapter(t)
	for _, k := range []string{"a/9", "a:", "a:1", "a:2", "a:\xff", "a;0", "b:0"} {
		if err := a.Put([]byte(k), []byte("v-"+k)); err != nil {
			t.Fatal(err)
		}
	}
	keys, vals := collect(a.NewIterator([]byte("a:")))
	want := []string{"a:", "a:1", "a:2", "a:\xff"}
	if len(keys) != len(want) {
		t.Fatalf("keys = %q, want %q", keys, want)
	}
	for i := range want {
		if keys[i] != want[i] {
			t.Fatalf("keys[%d] = %q, want %q", i, keys[i], want[i])
		}
		if vals[i] != "v-"+want[i] {
			t.Fatalf("value for %q = %q", keys[i], vals[i])
		}
	}
}

func TestAdapterIteratorOrderAndEmptyPrefix(t *testing.T) {
	a := newMemAdapter(t)
	for _, k := range []string{"c", "a", "b"} {
		_ = a.Put([]byte(k), []byte(k))
	}
	keys, _ := collect(a.NewIterator(nil))
	if len(keys) != 3 || keys[0] != "a" || keys[1] != "b" || keys[2] != "c" {
		t.Fatalf("empty-prefix order = %q", keys)
	}
}

func TestAdapterIteratorEmptyRangeAndRelease(t *testing.T) {
	a := newMemAdapter(t)
	_ = a.Put([]byte("x"), []byte("1"))
	it := a.NewIterator([]byte("nomatch:"))
	if it.Valid() {
		t.Fatal("iterator over empty range is valid")
	}
	it.Release()
	if it.Valid() {
		t.Fatal("released iterator still valid")
	}
}

func TestAdapterIteratorReturnsCopies(t *testing.T) {
	a := newMemAdapter(t)
	_ = a.Put([]byte("k"), []byte("value"))
	it := a.NewIterator([]byte("k"))
	defer it.Release()
	if !it.Valid() {
		t.Fatal("no entry")
	}
	k := it.Key()
	v := it.Value()
	it.Next()
	if string(k) != "k" || string(v) != "value" {
		t.Fatalf("copies changed after Next: %q %q", k, v)
	}
}

// Keys and values from the iterator must stay valid after Next. newMemAdapter's in-memory
// storage never reuses buffers, so it cannot show aliasing. This test uses a compacted
// on-disk database, where goleveldb reuses block buffers during iteration, and holds every
// Key and Value until the end. A Key or Value that aliases those buffers gets overwritten.
func TestAdapterIteratorKeysAndValuesSurviveFullIteration(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "db")
	db, err := leveldb.OpenFile(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	a, err := NewLevelDBAdapter(db)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()

	const n = 3000
	wantK := make([][]byte, 0, n)
	wantV := make([][]byte, 0, n)
	for i := 0; i < n; i++ {
		k := []byte(fmt.Sprintf("error_node:%06d-%s", i, bytes.Repeat([]byte("k"), i%37)))
		v := []byte(fmt.Sprintf(`{"id":"%06d","pad":"%s"}`, i, bytes.Repeat([]byte("v"), 100+i%211)))
		if err := a.Put(k, v); err != nil {
			t.Fatal(err)
		}
		wantK = append(wantK, k)
		wantV = append(wantV, v)
	}
	if err := a.CompactRange(nil, nil); err != nil {
		t.Fatal(err)
	}

	it := a.NewIterator([]byte("error_node:"))
	var gotK, gotV [][]byte
	for it.Valid() {
		gotK = append(gotK, it.Key())
		gotV = append(gotV, it.Value())
		it.Next()
	}
	it.Release()

	if len(gotK) != n {
		t.Fatalf("iterated %d keys, want %d", len(gotK), n)
	}
	for i := 0; i < n; i++ {
		if !bytes.Equal(gotK[i], wantK[i]) {
			t.Fatalf("key %d changed after iteration: %q want %q", i, gotK[i], wantK[i])
		}
		if !bytes.Equal(gotV[i], wantV[i]) {
			t.Fatalf("value %d changed after iteration", i)
		}
	}
}

// An existing empty directory is not a LevelDB. OpenLevelDBAdapter must refuse it and must not
// initialise it: no CURRENT or MANIFEST file may appear. goleveldb can leave LOCK and LOG behind
// on a refused open, so only the database files are asserted.
func TestOpenLevelDBAdapterRefusesExistingEmptyDirectory(t *testing.T) {
	dir := t.TempDir()
	a, err := OpenLevelDBAdapter(dir)
	if err == nil {
		_ = a.Close()
		t.Fatal("OpenLevelDBAdapter initialised an existing empty directory")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() == "CURRENT" || strings.HasPrefix(e.Name(), "MANIFEST") {
			t.Fatalf("refused open created database file %s", e.Name())
		}
	}
}

func TestAdapterCloseSemantics(t *testing.T) {
	a := newMemAdapter(t)
	_ = a.Put([]byte("k"), []byte("v"))
	if err := a.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := a.Get([]byte("k")); !errors.Is(err, leveldb.ErrClosed) {
		t.Fatalf("Get after Close = %v, want ErrClosed", err)
	}
	if err := a.Put([]byte("k"), []byte("v")); !errors.Is(err, leveldb.ErrClosed) {
		t.Fatalf("Put after Close = %v, want ErrClosed", err)
	}
	if err := a.Close(); !errors.Is(err, leveldb.ErrClosed) {
		t.Fatalf("second Close = %v, want ErrClosed", err)
	}
}

func TestAdapterCompactAndProperty(t *testing.T) {
	a := newMemAdapter(t)
	_ = a.Put([]byte("k"), []byte("v"))
	if err := a.CompactRange(nil, nil); err != nil {
		t.Fatalf("CompactRange: %v", err)
	}
	if _, err := a.GetProperty("leveldb.stats"); err != nil {
		t.Fatalf("GetProperty(stats): %v", err)
	}
	if _, err := a.GetProperty("no.such.property"); err == nil {
		t.Fatal("unknown property returned no error")
	}
}

func TestNewLevelDBAdapterRejectsNil(t *testing.T) {
	if _, err := NewLevelDBAdapter(nil); err == nil {
		t.Fatal("nil handle accepted")
	}
}

// OpenLevelDBAdapter must never create a database: a missing directory stays missing.
func TestOpenLevelDBAdapterNeverCreates(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "does-not-exist")
	if _, err := OpenLevelDBAdapter(missing); err == nil {
		t.Fatal("opened a missing directory")
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("missing directory was created (stat err %v)", err)
	}
}

// A real on-disk round trip: create with goleveldb, close, reopen through the adapter.
func TestOpenLevelDBAdapterReopensExistingDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "chain")
	db, err := leveldb.OpenFile(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Put([]byte("error_node:e1"), []byte("row"), nil); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	a, err := OpenLevelDBAdapter(dir)
	if err != nil {
		t.Fatalf("OpenLevelDBAdapter: %v", err)
	}
	defer a.Close()
	got, err := a.Get([]byte("error_node:e1"))
	if err != nil || string(got) != "row" {
		t.Fatalf("Get after reopen = %q, %v", got, err)
	}
}

// errInjectedWrite is returned by faultStorage once its write budget is spent.
var errInjectedWrite = errors.New("injected write failure")

// faultStorage wraps goleveldb storage and fails every file write after budget
// writes have succeeded. It lets a test cut a batch write off at any point.
type faultStorage struct {
	storage.Storage
	budget int
}

func (s *faultStorage) Create(fd storage.FileDesc) (storage.Writer, error) {
	w, err := s.Storage.Create(fd)
	if err != nil {
		return nil, err
	}
	return &faultWriter{Writer: w, s: s}, nil
}

type faultWriter struct {
	storage.Writer
	s *faultStorage
}

func (w *faultWriter) Write(p []byte) (int, error) {
	if w.s.budget <= 0 {
		return 0, errInjectedWrite
	}
	w.s.budget--
	return w.Writer.Write(p)
}

// TestAdapterBatchIsAtomicUnderWriteFailure cuts a three-put batch off at every
// write budget from 0 to 40. At each cut the batch must either fail with every
// key absent, or succeed with every key present. A partially applied batch
// (for example, operations applied one at a time) fails this test.
func TestAdapterBatchIsAtomicUnderWriteFailure(t *testing.T) {
	keys := []string{"atomic-a", "atomic-b", "atomic-c"}
	value := make([]byte, 40<<10) // large values so the batch spans several journal writes
	for i := range value {
		value[i] = byte(i)
	}

	sawFailure, sawSuccess := false, false
	for budget := 0; budget <= 40; budget++ {
		fs := &faultStorage{Storage: storage.NewMemStorage(), budget: 1 << 30}
		db, err := leveldb.Open(fs, nil)
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		a, err := NewLevelDBAdapter(db)
		if err != nil {
			t.Fatal(err)
		}

		b := a.NewBatch()
		for _, k := range keys {
			b.Put([]byte(k), value)
		}
		fs.budget = budget
		werr := a.WriteBatch(b)

		visible := 0
		for _, k := range keys {
			ok, herr := a.Has([]byte(k))
			if herr != nil {
				t.Fatalf("budget %d: Has(%s): %v", budget, k, herr)
			}
			if ok {
				visible++
			}
		}
		if werr != nil {
			sawFailure = true
			if visible != 0 {
				t.Fatalf("budget %d: WriteBatch failed (%v) but %d of %d keys are visible", budget, werr, visible, len(keys))
			}
		} else {
			sawSuccess = true
			if visible != len(keys) {
				t.Fatalf("budget %d: WriteBatch succeeded but only %d of %d keys are visible", budget, visible, len(keys))
			}
		}
		_ = a.Close()
	}
	if !sawFailure || !sawSuccess {
		t.Fatalf("budget sweep did not cover both outcomes (failure=%v success=%v); widen the sweep", sawFailure, sawSuccess)
	}
}
