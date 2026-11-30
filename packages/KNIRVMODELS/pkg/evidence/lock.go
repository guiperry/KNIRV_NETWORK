package evidence

// Advisory writer lock on an index directory.
//
// One process at a time may write an index. The writer (the models daemon for its
// lifetime, or an evidence submit/ontology CLI for its batch) takes the lock with
// OpenWritable. A plain Open takes it briefly for its own repair; if another process holds
// it, the Open is read-only and repairs nothing. Every write (Ingest, Compact) holds it for
// the write, so a writable handle never writes while another process does.
//
// The lock is an flock(2) on <dir>/index.lock (Linux and darwin). On other platforms
// (Windows included) no lock is taken: the models daemon's socket probe in the CLI is then
// the only guard against a second writer.

import (
	"errors"
	"time"
)

const lockFileName = "index.lock"

// writerLockWait is how long OpenWritable waits for a held lock before it gives up.
// Readers only probe the lock briefly, so the wait is for a writer that is mid-batch.
const writerLockWait = 2 * time.Second

// ErrIndexLocked is returned when another process holds the index writer lock.
var ErrIndexLocked = errors.New("evidence: the index is held by another writer (a models daemon or an evidence submit); retry when it finishes")

// ErrReadOnly is returned by writes on a handle opened while another process held the lock.
var ErrReadOnly = errors.New("evidence: the index is open read-only because another process holds its writer lock")

// WriterLock is a held writer lock. The zero value and a nil *WriterLock are no-ops.
type WriterLock struct {
	release func()
}

// Release drops the lock. It is safe to call on nil and more than once.
func (l *WriterLock) Release() {
	if l == nil || l.release == nil {
		return
	}
	r := l.release
	l.release = nil
	r()
}
