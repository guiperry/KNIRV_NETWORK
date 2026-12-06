package server

import (
	"strconv"
	"testing"
	"time"
)

// These tests drive dhtRateLimiter with a synthetic clock. They cover the
// shared limiter used by the DHT, Xion and TURN routes.

// trackedKeys counts the entries held by all shards in both generations.
func (l *dhtRateLimiter) trackedKeys() int {
	n := 0
	for i := range l.shards {
		s := &l.shards[i]
		s.mu.Lock()
		if s.cur != nil {
			n += s.cur.lru.Len() + s.prev.lru.Len()
		}
		s.mu.Unlock()
	}
	return n
}

// isTracked reports whether key currently holds an entry in either generation.
func (l *dhtRateLimiter) isTracked(key string) bool {
	s := l.shard(key)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cur == nil {
		return false
	}
	w, _, _ := s.lookupLocked(key)
	return w != nil
}

// shardKeys returns n distinct keys with the given prefix that all hash to the
// shard at index idx.
func shardKeys(l *dhtRateLimiter, idx int, prefix string, n int) []string {
	keys := make([]string, 0, n)
	for i := 0; len(keys) < n; i++ {
		k := prefix + strconv.Itoa(i)
		if l.shard(k) == &l.shards[idx] {
			keys = append(keys, k)
		}
	}
	return keys
}

func newRateTestLimiter() (*fakeClock, *dhtRateLimiter) {
	clock := &fakeClock{t: time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)}
	return clock, newDHTRateLimiter(clock.now)
}

func TestDHTRateFloodCannotResetSaturatedKey(t *testing.T) {
	_, l := newRateTestLimiter()
	const limit = 3
	for i := 0; i < limit; i++ {
		if !l.allow("read|victim", limit) {
			t.Fatalf("victim request %d refused inside its budget", i+1)
		}
	}
	if l.allow("read|victim", limit) {
		t.Fatal("victim admitted past its budget before the flood")
	}

	// Flood the victim's own shard so it is under pressure, then the whole table.
	victimShard := l.shard("read|victim")
	idx := 0
	for i := range l.shards {
		if &l.shards[i] == victimShard {
			idx = i
		}
	}
	for _, k := range shardKeys(l, idx, "read|flood-own-", 3*dhtRateShardCap) {
		l.allow(k, limit)
	}
	for i := 0; i < 5*dhtRateMaxTrackedKeys; i++ {
		l.allow("read|flood-"+strconv.Itoa(i), limit)
	}

	if ev, _ := l.pressure(); ev == 0 {
		t.Fatal("flood did not exercise pressure eviction; the test proves nothing")
	}
	if l.allow("read|victim", limit) {
		t.Error("saturated key regained budget after a distinct-key flood")
	}
}

func TestDHTRateFloodNewKeysStillLimited(t *testing.T) {
	_, l := newRateTestLimiter()
	const limit = 2
	for i := 0; i < 5*dhtRateMaxTrackedKeys; i++ {
		l.allow("read|flood-"+strconv.Itoa(i), limit)
	}
	if !l.allow("read|fresh", limit) || !l.allow("read|fresh", limit) {
		t.Fatal("new key refused inside its budget while the table was under pressure")
	}
	if l.allow("read|fresh", limit) {
		t.Error("new key admitted past its budget while the table was under pressure")
	}
}

func TestDHTRateLimiterMemoryBounded(t *testing.T) {
	clock, l := newRateTestLimiter()
	const limit = 2
	for i := 0; i < 5*dhtRateMaxTrackedKeys; i++ {
		l.allow("read|a-"+strconv.Itoa(i), limit)
	}
	if n := l.trackedKeys(); n > dhtRateMaxTrackedKeys {
		t.Errorf("one window: tracked keys = %d, want <= %d", n, dhtRateMaxTrackedKeys)
	}

	clock.t = clock.t.Add(dhtRateWindow)
	for i := 0; i < 5*dhtRateMaxTrackedKeys; i++ {
		l.allow("read|b-"+strconv.Itoa(i), limit)
	}
	if n := l.trackedKeys(); n > 2*dhtRateMaxTrackedKeys {
		t.Errorf("two generations: tracked keys = %d, want <= %d", n, 2*dhtRateMaxTrackedKeys)
	}
}

func TestDHTRateFloodAdmitsFirstRequestOfEveryNewKey(t *testing.T) {
	_, l := newRateTestLimiter()
	const limit = 2
	for i := 0; i < 2*dhtRateMaxTrackedKeys; i++ {
		if !l.allow("read|flood-"+strconv.Itoa(i), limit) {
			t.Fatalf("first request of key %d refused: table pressure must not refuse new keys", i)
		}
	}
}

func TestDHTRateRotationExpiresEntries(t *testing.T) {
	clock, l := newRateTestLimiter()
	if !l.allow("write|k", 1) {
		t.Fatal("first request refused")
	}
	if l.allow("write|k", 1) {
		t.Fatal("second request admitted inside the window")
	}

	clock.t = clock.t.Add(dhtRateWindow)
	if !l.allow("write|k", 1) {
		t.Fatal("key still refused after its window ended")
	}
	if l.allow("write|k", 1) {
		t.Fatal("promoted key lost its count after rotation")
	}

	for i := 0; i < 100; i++ {
		l.allow("write|old-"+strconv.Itoa(i), 1)
	}
	clock.t = clock.t.Add(2 * dhtRateWindow)
	l.allow("write|other", 1)
	if n := l.trackedKeys(); n != 1 {
		t.Errorf("after two windows tracked keys = %d, want 1 (only the new key)", n)
	}
}

// Phase 2 (tla/FINDINGS.md M5): a shard full of saturated keys used to refuse
// every new key. The new key is now counted in the overflow sketch and served
// within its own budget; the full-table bypass stays closed.
func TestDHTRateSaturatedShardRefusesNewKey(t *testing.T) {
	_, l := newRateTestLimiter()
	const limit = 1
	for _, k := range shardKeys(l, 0, "read|sat-", dhtRateShardCap) {
		if !l.allow(k, limit) {
			t.Fatalf("setup: %s refused", k)
		}
	}
	extra := shardKeys(l, 0, "read|extra-", 1)[0]
	if !l.allow(extra, limit) {
		t.Error("first request of a new key refused because its shard is saturated (M5)")
	}
	if l.allow(extra, limit) {
		t.Error("new key admitted past its budget in a shard full of saturated keys (full-table bypass)")
	}
	_, denied := l.pressure()
	if denied == 0 {
		t.Error("saturated-shard pressure was not counted")
	}
}

func TestDHTRateLimiterEvictsLeastRecentlySeen(t *testing.T) {
	_, l := newRateTestLimiter()
	const limit = 3
	keys := shardKeys(l, 0, "read|lru-", dhtRateShardCap)
	for _, k := range keys {
		if !l.allow(k, limit) {
			t.Fatalf("setup: %s refused", k)
		}
	}
	// Touch the oldest key so it is no longer the least recently seen.
	if !l.allow(keys[0], limit) {
		t.Fatal("touch of oldest key refused")
	}
	extra := shardKeys(l, 0, "read|lru-new-", 1)[0]
	if !l.allow(extra, limit) {
		t.Fatal("new key refused although the shard holds non-saturated entries")
	}
	if !l.isTracked(keys[0]) {
		t.Error("recently seen key was evicted")
	}
	if l.isTracked(keys[1]) {
		t.Error("least recently seen key was not evicted")
	}
	if !l.isTracked(extra) {
		t.Error("new key not tracked after admission")
	}
}

func TestDHTRateLimiterZeroLimitDenies(t *testing.T) {
	_, l := newRateTestLimiter()
	if l.allow("read|zero", 0) {
		t.Error("limit 0 admitted a request")
	}
}
