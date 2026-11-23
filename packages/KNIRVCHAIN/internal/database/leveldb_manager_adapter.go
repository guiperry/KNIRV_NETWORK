package database

import (
	"errors"
	"fmt"
	"os"

	"github.com/syndtr/goleveldb/leveldb"
	"github.com/syndtr/goleveldb/leveldb/iterator"
	"github.com/syndtr/goleveldb/leveldb/opt"
	"github.com/syndtr/goleveldb/leveldb/util"
)

// LevelDBAdapter implements LevelDBManager over a goleveldb handle. It is the
// live wiring for interfaces the graph and mining layers are written against;
// *LevelDB (leveldb.go) does not implement that interface on its own.
//
// The adapter owns the handle: Close closes the underlying database.
type LevelDBAdapter struct {
	db *leveldb.DB
}

// Compile-time guards: the adapter and its helpers must keep satisfying the interfaces.
var (
	_ LevelDBManager = (*LevelDBAdapter)(nil)
	_ Batch          = (*levelDBBatch)(nil)
	_ Iterator       = (*levelDBIterator)(nil)
)

// NewLevelDBAdapter wraps an already-open goleveldb handle.
func NewLevelDBAdapter(db *leveldb.DB) (*LevelDBAdapter, error) {
	if db == nil {
		return nil, errors.New("leveldb adapter: nil database handle")
	}
	return &LevelDBAdapter{db: db}, nil
}

// OpenLevelDBAdapter opens an existing LevelDB directory. It never creates one:
// a missing directory or a directory without a LevelDB manifest is an error.
func OpenLevelDBAdapter(path string) (*LevelDBAdapter, error) {
	// goleveldb creates the directory before it checks ErrorIfMissing, so the
	// existence check has to happen here.
	fi, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("open leveldb %s: %w", path, err)
	}
	if !fi.IsDir() {
		return nil, fmt.Errorf("open leveldb %s: not a directory", path)
	}
	db, err := leveldb.OpenFile(path, &opt.Options{ErrorIfMissing: true})
	if err != nil {
		return nil, fmt.Errorf("open leveldb %s: %w", path, err)
	}
	return &LevelDBAdapter{db: db}, nil
}

// Put stores key and value.
func (a *LevelDBAdapter) Put(key, value []byte) error {
	return a.db.Put(key, value, nil)
}

// Get returns the value for key. A missing key returns an error that satisfies
// errors.Is(err, leveldb.ErrNotFound).
func (a *LevelDBAdapter) Get(key []byte) ([]byte, error) {
	return a.db.Get(key, nil)
}

// Delete removes key. Deleting a missing key is not an error.
func (a *LevelDBAdapter) Delete(key []byte) error {
	return a.db.Delete(key, nil)
}

// Has reports whether key is present.
func (a *LevelDBAdapter) Has(key []byte) (bool, error) {
	return a.db.Has(key, nil)
}

// NewBatch returns an empty batch. Nothing is written until WriteBatch.
func (a *LevelDBAdapter) NewBatch() Batch {
	return &levelDBBatch{b: new(leveldb.Batch)}
}

// WriteBatch applies every operation in batch in one atomic write: either all
// of them are visible afterwards or none are. Only batches created by NewBatch
// on this adapter are accepted; anything else is refused without writing.
func (a *LevelDBAdapter) WriteBatch(batch Batch) error {
	lb, ok := batch.(*levelDBBatch)
	if !ok || lb == nil {
		return fmt.Errorf("leveldb adapter: refusing foreign batch type %T", batch)
	}
	return a.db.Write(lb.b, nil)
}

// NewIterator iterates every key that starts with prefix, in byte order. An
// empty prefix iterates the whole database. Release the iterator when done.
func (a *LevelDBAdapter) NewIterator(prefix []byte) Iterator {
	return &levelDBIterator{it: a.db.NewIterator(util.BytesPrefix(prefix), nil)}
}

// Close closes the database. After Close every operation returns leveldb.ErrClosed.
func (a *LevelDBAdapter) Close() error {
	return a.db.Close()
}

// CompactRange compacts the key range [start, limit). A nil bound is open-ended.
func (a *LevelDBAdapter) CompactRange(start, limit []byte) error {
	return a.db.CompactRange(util.Range{Start: start, Limit: limit})
}

// GetProperty returns a goleveldb property such as "leveldb.stats".
func (a *LevelDBAdapter) GetProperty(property string) (string, error) {
	return a.db.GetProperty(property)
}

// levelDBBatch adapts goleveldb's batch to the Batch interface.
type levelDBBatch struct {
	b *leveldb.Batch
}

func (b *levelDBBatch) Put(key, value []byte) { b.b.Put(key, value) }
func (b *levelDBBatch) Delete(key []byte)     { b.b.Delete(key) }
func (b *levelDBBatch) Clear()                { b.b.Reset() }
func (b *levelDBBatch) Count() int            { return b.b.Len() }

// levelDBIterator adapts goleveldb's iterator to the Iterator interface.
//
// The interface positions the iterator on its first element without an explicit
// call: the first Valid, Key, Value, Next or Error positions it at the first
// key. Next then moves past the current element. So the usual loop
// `for it.Valid() { use(it.Key()); it.Next() }` visits every key once.
//
// Key and Value return copies, so they stay valid after Next.
type levelDBIterator struct {
	it      iterator.Iterator
	started bool
}

func (i *levelDBIterator) prime() {
	if !i.started {
		i.started = true
		i.it.First()
	}
}

func (i *levelDBIterator) Valid() bool {
	i.prime()
	return i.it.Valid()
}

func (i *levelDBIterator) Next() {
	i.prime()
	i.it.Next()
}

func (i *levelDBIterator) Key() []byte {
	i.prime()
	return append([]byte(nil), i.it.Key()...)
}

func (i *levelDBIterator) Value() []byte {
	i.prime()
	return append([]byte(nil), i.it.Value()...)
}

func (i *levelDBIterator) Error() error {
	return i.it.Error()
}

func (i *levelDBIterator) Release() {
	i.it.Release()
}
