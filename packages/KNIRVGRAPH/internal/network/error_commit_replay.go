package network

import (
	"errors"
	"sync"
)

// ErrErrorCommitReplayed refuses an error commit whose (signer address, nonce)
// was already accepted and is still inside its validity window.
var ErrErrorCommitReplayed = errors.New("error commit replayed: this signed nonce was already accepted for this signer within its validity window")

// ErrErrorCommitReplayCacheFull refuses a new error commit when the bounded
// replay cache is full. It fails closed: the commit is not accepted, and
// capacity returns when entries expire.
var ErrErrorCommitReplayCacheFull = errors.New("error commit replay cache is full: refusing until entries expire (fail closed)")

// defaultErrorCommitReplayCap bounds the cache. Each entry is about 100 bytes,
// so the cap keeps the cache near 1 MB.
const defaultErrorCommitReplayCap = 10000

// errorCommitReplayCache remembers (signer address, nonce) pairs that were
// accepted. An entry lives until the message's ExpiresAtUnix, the last instant
// the SDK accepts it, so no replay can pass once its entry is gone.
type errorCommitReplayCache struct {
	mu      sync.Mutex
	cap     int
	entries map[string]int64 // key: address + NUL + nonce; value: expiry (unix seconds)
}

func newErrorCommitReplayCache(capacity int) *errorCommitReplayCache {
	return &errorCommitReplayCache{cap: capacity, entries: make(map[string]int64)}
}

// admit records (address, nonce) as used until expiresAt. It first evicts
// entries whose expiry is before now. It refuses a duplicate, and it refuses a
// new entry when the cache is still at its cap (fail closed).
func (c *errorCommitReplayCache) admit(address, nonce string, expiresAt, now int64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for key, expiry := range c.entries {
		if now > expiry {
			delete(c.entries, key)
		}
	}
	key := address + "\x00" + nonce
	if _, seen := c.entries[key]; seen {
		return ErrErrorCommitReplayed
	}
	if len(c.entries) >= c.cap {
		return ErrErrorCommitReplayCacheFull
	}
	c.entries[key] = expiresAt
	return nil
}

// size reports the number of live entries (test and diagnostics).
func (c *errorCommitReplayCache) size() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}
