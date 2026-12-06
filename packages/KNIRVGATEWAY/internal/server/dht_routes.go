package server

import (
	"container/list"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"hash/fnv"
	"log"
	"net"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/mux"
)

// /api/dht/* is the gateway-owned public name for the libp2p DHT handlers. It
// serves the same in-process handlers as the bare /dht/* routes (which stay
// registered and unauthenticated for the internal callers listed in
// DIRECT_GwxDht) and adds the gateway proxy conventions:
//
//   - writes (announce, bootstrap, cache-resource, announce-all-cached) need the
//     gateway internal token, an admin JWT, or a valid KNIRV session that
//     backend_server confirms through /api/auth/me;
//   - reads (find, peers, cache-status) are public, cache-status keeps the gated
//     cache headers;
//   - every route is rate limited: writes per authenticated subject, reads per
//     client IP;
//   - write bodies are capped in size.
//
// The DHT's own libp2p listener is not affected; it is a raw protocol exception.

const (
	dhtAPIWriteLimitPerMinute = 60
	dhtAPIReadLimitPerMinute  = 120
	dhtAPIMaxWriteBodyBytes   = 1 << 20
	dhtRateWindow             = time.Minute
	dhtRateMaxTrackedKeys     = 10000
	dhtMaxDecodePasses        = 5
)

// dhtAPIDeps are the inputs the /api/dht/* routes need. They are passed in
// explicitly so the contract tests can use synthetic fixtures.
type dhtAPIDeps struct {
	internalToken string
	authorizer    sessionAuthorizer // nil when no backend socket is configured
	now           func() time.Time  // nil means time.Now
}

// dhtRateShards splits the limiter table by key hash. A flood on one shard
// takes only that shard's lock and only scans that shard's entries.
const dhtRateShards = 16

// dhtRateShardCap is the number of keys one shard may hold in one generation.
const dhtRateShardCap = dhtRateMaxTrackedKeys / dhtRateShards

// dhtRateLimiter is a fixed-window counter keyed by subject or client IP.
//
// The table is never allowed to be full in the sense of disabling service and
// never grows without bound:
//
//   - Each key has its own window that starts at its first counted request and
//     lasts dhtRateWindow, as before.
//   - Entries live in two generations per shard, current and previous. A
//     generation rotates every dhtRateWindow and the previous one is dropped, so
//     entries whose window has ended age out. Lookups check both generations.
//   - A shard holds at most dhtRateShardCap entries per generation. When a new
//     key needs room, the least-recently-seen entry whose window is not
//     saturated (count < limit) is evicted and the new key is still counted.
//   - A saturated entry (count >= limit inside its window) is never evicted and
//     never reset, so a flood of distinct keys cannot re-open a key that is
//     already limited. Only when every entry of a full shard is saturated is a
//     new key refused. That refusal is per key and is not a table-wide bypass.
//   - Evictions and refusals under pressure are counted and logged at most once
//     per window per shard. Logs carry no keys, tokens or digests.
//
// Phase 2 (tla/FINDINGS.md M5): each generation also has a small count-min
// overflow sketch. Evicting a live entry spills its count into the current
// sketch, and a key without a table slot is charged the sketch estimate of the
// current and previous generation, so eviction no longer resets a key's
// budget. When every entry of a full shard is saturated, a new key is counted
// in the sketch and served instead of refused, so a flood of saturated keys
// cannot lock out unrelated keys. A count-min sketch never under-counts; hash
// collisions can over-count, which can refuse an innocent key, but only while
// its shard is under pressure.
type dhtRateLimiter struct {
	now      func() time.Time
	rotMu    sync.Mutex
	genStart atomic.Int64 // unix nanos when the current generation began; 0 = unset
	shards   [dhtRateShards]dhtRateShard
}

type dhtRateShard struct {
	idx     int
	mu      sync.Mutex
	cur     *dhtGeneration
	prev    *dhtGeneration
	evicted uint64
	denied  uint64
	logged  time.Time
}

type dhtGeneration struct {
	index  map[string]*list.Element // key -> element holding *dhtWindow
	lru    list.List                // front = most recently seen
	sketch *dhtSketch               // overflow counts; nil until first used
}

// dhtSketchRows x dhtSketchWidth saturating 16-bit counters per shard per
// generation: 96 KiB, allocated only once the shard evicts a live entry or
// overflows, so at most 3 MiB per limiter under a sustained flood. The width
// keeps over-counting rare: with a 5x-table flood of single-request keys
// (~2,500 spills per shard) a fresh key is over-charged with probability
// about 0.2%.
const (
	dhtSketchRows  = 3
	dhtSketchWidth = 16384
)

// dhtSketch is a count-min sketch (with conservative update) of requests
// counted outside the table.
type dhtSketch struct {
	cells [dhtSketchRows][dhtSketchWidth]uint16
}

func dhtSketchIndex(row int, key string) int {
	h := fnv.New64a()
	_, _ = h.Write([]byte{byte(row), 0x9e})
	_, _ = h.Write([]byte(key))
	return int(h.Sum64() % dhtSketchWidth)
}

func (g *dhtGeneration) sketchAdd(key string, n int) {
	if n <= 0 {
		return
	}
	if g.sketch == nil {
		g.sketch = &dhtSketch{}
	}
	// Conservative update: raise each cell only up to the new estimate. The
	// estimate (the row minimum) still never under-counts the key.
	target := g.sketchEstimate(key) + n
	if target > int(^uint16(0)) {
		target = int(^uint16(0))
	}
	for row := 0; row < dhtSketchRows; row++ {
		c := &g.sketch.cells[row][dhtSketchIndex(row, key)]
		if int(*c) < target {
			*c = uint16(target)
		}
	}
}

func (g *dhtGeneration) sketchEstimate(key string) int {
	if g.sketch == nil {
		return 0
	}
	est := ^uint16(0)
	for row := 0; row < dhtSketchRows; row++ {
		if c := g.sketch.cells[row][dhtSketchIndex(row, key)]; c < est {
			est = c
		}
	}
	return int(est)
}

// sketchEstimateLocked is the overflow count charged to key: the current plus
// the previous generation (a key's window can straddle a rotation). The caller
// must hold s.mu.
func (s *dhtRateShard) sketchEstimateLocked(key string) int {
	return s.cur.sketchEstimate(key) + s.prev.sketchEstimate(key)
}

type dhtWindow struct {
	key   string
	start time.Time
	count int
}

func newDHTGeneration() *dhtGeneration {
	return &dhtGeneration{index: make(map[string]*list.Element)}
}

func newDHTRateLimiter(now func() time.Time) *dhtRateLimiter {
	if now == nil {
		now = time.Now
	}
	l := &dhtRateLimiter{now: now}
	for i := range l.shards {
		l.shards[i].idx = i
		l.shards[i].cur = newDHTGeneration()
		l.shards[i].prev = newDHTGeneration()
	}
	return l
}

// shard returns the shard that owns key.
func (l *dhtRateLimiter) shard(key string) *dhtRateShard {
	h := fnv.New32a()
	_, _ = h.Write([]byte(key))
	return &l.shards[h.Sum32()%dhtRateShards]
}

// rotateIfDue ages every shard together. A generation lasts one window: after
// one window the current generation becomes the previous one, and after two
// windows the previous one is dropped as well. Rotating all shards at once means
// stale entries age out even in shards that no later request touches.
func (l *dhtRateLimiter) rotateIfDue(now time.Time) {
	if start := l.genStart.Load(); start != 0 && now.Sub(time.Unix(0, start)) < dhtRateWindow {
		return
	}
	l.rotMu.Lock()
	defer l.rotMu.Unlock()
	start := l.genStart.Load()
	if start == 0 {
		l.genStart.Store(now.UnixNano())
		return
	}
	age := now.Sub(time.Unix(0, start))
	if age < dhtRateWindow {
		return
	}
	drop := age >= 2*dhtRateWindow
	for i := range l.shards {
		l.shards[i].rotate(drop)
	}
	l.genStart.Store(now.UnixNano())
}

// rotate moves the current generation to previous, or drops both when drop is
// set. It takes the shard lock itself.
func (s *dhtRateShard) rotate(drop bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if drop {
		s.prev = newDHTGeneration()
	} else {
		s.prev = s.cur
	}
	s.cur = newDHTGeneration()
}

// lookupLocked finds key in either generation. The caller must hold s.mu and
// must have rotated first.
func (s *dhtRateShard) lookupLocked(key string) (*dhtWindow, *dhtGeneration, *list.Element) {
	if el, ok := s.cur.index[key]; ok {
		return el.Value.(*dhtWindow), s.cur, el
	}
	if el, ok := s.prev.index[key]; ok {
		return el.Value.(*dhtWindow), s.prev, el
	}
	return nil, nil, nil
}

// makeRoomLocked returns true when the current generation can take one more
// key, evicting the least-recently-seen non-saturated entry if it is full. The
// caller must hold s.mu.
func (s *dhtRateShard) makeRoomLocked(limit int, now time.Time) bool {
	if s.cur.lru.Len() < dhtRateShardCap {
		return true
	}
	for el := s.cur.lru.Back(); el != nil; el = el.Prev() {
		w := el.Value.(*dhtWindow)
		live := now.Sub(w.start) < dhtRateWindow
		if live && w.count >= limit {
			continue // saturated: keep it limited
		}
		s.cur.lru.Remove(el)
		delete(s.cur.index, w.key)
		if live {
			// M5: the evicted key keeps its count in the overflow sketch.
			s.cur.sketchAdd(w.key, w.count)
			s.evicted++
			s.logPressureLocked(now, "evicted")
		}
		return true
	}
	s.denied++
	s.logPressureLocked(now, "every entry is saturated; new keys are counted in the overflow sketch")
	return false
}

// logPressureLocked writes one line per shard per window. It never includes a
// key, a token or a digest. The caller must hold s.mu.
func (s *dhtRateShard) logPressureLocked(now time.Time, action string) {
	if !s.logged.IsZero() && now.Sub(s.logged) < dhtRateWindow {
		return
	}
	s.logged = now
	log.Printf("dht rate limiter: shard %d at capacity (%d per generation): %s; evicted=%d refused=%d",
		s.idx, dhtRateShardCap, action, s.evicted, s.denied)
}

// allow records one request for key and reports whether it is within limit
// requests per window. It never fails open: a request is either counted or
// refused, even when the table is under pressure.
func (l *dhtRateLimiter) allow(key string, limit int) bool {
	if limit <= 0 {
		return false
	}
	now := l.now()
	l.rotateIfDue(now)
	s := l.shard(key)
	s.mu.Lock()
	defer s.mu.Unlock()

	w, gen, el := s.lookupLocked(key)
	if w != nil && gen == s.cur {
		s.cur.lru.MoveToFront(el)
		if now.Sub(w.start) >= dhtRateWindow {
			w.start, w.count = now, 1
			return true
		}
		if w.count >= limit {
			return false
		}
		w.count++
		return true
	}

	// The key is absent or only in the previous generation: it needs a slot in
	// the current generation before it can be counted.
	expired := w == nil || now.Sub(w.start) >= dhtRateWindow
	if w != nil && !expired && w.count >= limit {
		return false // saturated in the previous generation: leave it there
	}
	// M5: charge what the key already used while it had no table slot.
	base := 0
	if w != nil && !expired {
		base = w.count
	}
	est := s.sketchEstimateLocked(key)
	if base+est >= limit {
		return false
	}
	if !s.makeRoomLocked(limit, now) {
		// Every entry is saturated: count the key in the sketch and serve it.
		s.cur.sketchAdd(key, 1)
		return true
	}
	if w != nil {
		s.prev.lru.Remove(el)
		delete(s.prev.index, key)
		if expired {
			w.start, w.count = now, 0
		}
	} else {
		w = &dhtWindow{key: key, start: now}
	}
	w.count += est + 1
	s.cur.index[key] = s.cur.lru.PushFront(w)
	return true
}

// release refunds one request previously counted for key by allow, when the
// caller learns the request should not have been charged (TURN: a valid
// credential, or the identity service being down; FINDINGS L1). Only a table
// entry inside its window is refunded; a count held in the overflow sketch is
// left in place (conservative).
func (l *dhtRateLimiter) release(key string) {
	now := l.now()
	l.rotateIfDue(now)
	s := l.shard(key)
	s.mu.Lock()
	defer s.mu.Unlock()
	if w, _, _ := s.lookupLocked(key); w != nil && w.count > 0 && now.Sub(w.start) < dhtRateWindow {
		w.count--
	}
}

// blocked reports whether key has used its budget of limit in the current
// window. It does not count a request.
func (l *dhtRateLimiter) blocked(key string, limit int) bool {
	now := l.now()
	l.rotateIfDue(now)
	s := l.shard(key)
	s.mu.Lock()
	defer s.mu.Unlock()
	w, gen, _ := s.lookupLocked(key)
	if w != nil && now.Sub(w.start) < dhtRateWindow && w.count >= limit {
		return true
	}
	if w != nil && gen == s.cur {
		return false
	}
	base := 0
	if w != nil && now.Sub(w.start) < dhtRateWindow {
		base = w.count
	}
	return base+s.sketchEstimateLocked(key) >= limit
}

// pressure returns the totals of pressure evictions and refusals over all
// shards.
func (l *dhtRateLimiter) pressure() (evicted, denied uint64) {
	for i := range l.shards {
		s := &l.shards[i]
		s.mu.Lock()
		evicted += s.evicted
		denied += s.denied
		s.mu.Unlock()
	}
	return evicted, denied
}

// dhtSubjectDigest returns a short, non-reversible identifier for a credential,
// so the limiter and logs never hold the token itself.
func dhtSubjectDigest(credential string) string {
	sum := sha256.Sum256([]byte(credential))
	return hex.EncodeToString(sum[:8])
}

// dhtWriteSubject authenticates a DHT write request. It returns a rate-limit
// subject and true when the request is allowed to write.
func dhtWriteSubject(r *http.Request, deps dhtAPIDeps) (string, bool) {
	if deps.internalToken != "" {
		supplied := strings.TrimSpace(r.Header.Get("X-KNIRV-Internal-Token"))
		if supplied != "" && subtle.ConstantTimeCompare([]byte(supplied), []byte(deps.internalToken)) == 1 {
			return "internal", true
		}
	}

	authorization := strings.TrimSpace(r.Header.Get("Authorization"))
	if authorization == "" {
		return "", false
	}
	if status, _ := verifyAdminBearer(r); status == 0 {
		return "admin:" + dhtSubjectDigest(authorization), true
	}
	if deps.authorizer != nil {
		if err := deps.authorizer.Authorize(r.Context(), authorization); err == nil {
			return "session:" + dhtSubjectDigest(authorization), true
		}
	}
	return "", false
}

// dhtClientIP is the TCP peer address. X-Forwarded-For is not trusted here
// because the gateway may be reached directly.  Rate-limit keys use
// dhtClientKey instead.
func dhtClientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// dhtClientKey is the rate-limit key for a client: the IPv4 address, or the
// IPv6 /64 the peer address belongs to, so one host cannot rotate through the
// addresses of its own /64 to multiply its budget (FINDINGS L3; the same rule
// as turnPeerKey).
func dhtClientKey(r *http.Request) string {
	return turnPeerKey(r)
}

// withDHTWrite wraps a state-changing DHT handler with auth, rate limit and a
// body size cap.
func withDHTWrite(deps dhtAPIDeps, limiter *dhtRateLimiter, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		subject, ok := dhtWriteSubject(r, deps)
		if !ok {
			w.Header().Set("Cache-Control", gatedCacheControl)
			w.Header().Add("Vary", "Authorization")
			http.Error(w, `{"error":"DHT write requires an internal token, an admin token or a valid session"}`, http.StatusUnauthorized)
			return
		}
		if !limiter.allow("write|"+subject, dhtAPIWriteLimitPerMinute) {
			w.Header().Set("Retry-After", "60")
			http.Error(w, `{"error":"rate limit exceeded"}`, http.StatusTooManyRequests)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, dhtAPIMaxWriteBodyBytes)
		next(w, r)
	}
}

// withDHTRead wraps a public DHT read handler with a per-IP rate limit.
func withDHTRead(limiter *dhtRateLimiter, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !limiter.allow("read|"+dhtClientKey(r), dhtAPIReadLimitPerMinute) {
			w.Header().Set("Retry-After", "60")
			http.Error(w, `{"error":"rate limit exceeded"}`, http.StatusTooManyRequests)
			return
		}
		next(w, r)
	}
}

// dhtKnownPaths are the /api/dht/* routes registered below. A request to one of
// them with the wrong method gets 405; anything else under /api/dht gets 404.
var dhtKnownPaths = map[string]bool{
	"/api/dht/announce":            true,
	"/api/dht/bootstrap":           true,
	"/api/dht/cache-resource":      true,
	"/api/dht/announce-all-cached": true,
	"/api/dht/find":                true,
	"/api/dht/peers":               true,
	"/api/dht/cache-status":        true,
}

// dhtUnmatched answers /api/dht requests that no DHT route accepted. It exists
// so they are never forwarded by the /api/ catch-all to backend_server.
func dhtUnmatched(w http.ResponseWriter, r *http.Request) {
	if dhtKnownPaths[r.URL.Path] {
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
		return
	}
	http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
}

func dhtCleanPath(p string) string {
	if p == "" {
		return "/"
	}
	if p[0] != '/' {
		p = "/" + p
	}
	np := path.Clean(p)
	if p[len(p)-1] == '/' && np != "/" {
		np += "/"
	}
	return np
}

func dhtInNamespace(p string) bool {
	lower := strings.ToLower(p)
	return lower == "/api/dht" || strings.HasPrefix(lower, "/api/dht/")
}

// dhtDecodedPaths returns the wire path and every bounded unescape of it. A
// percent-encoded percent can hide the DHT namespace behind several layers of
// escaping, so the guard inspects each intermediate spelling.
func dhtDecodedPaths(r *http.Request) []string {
	p := r.URL.EscapedPath()
	paths := make([]string, 0, dhtMaxDecodePasses+2)
	for i := 0; i <= dhtMaxDecodePasses; i++ {
		paths = append(paths, p)
		next, err := url.PathUnescape(p)
		if err != nil || next == p {
			break
		}
		p = next
	}
	return paths
}

func dhtVariantPath(r *http.Request) bool {
	p := r.URL.Path
	clean := dhtCleanPath(p)
	if dhtInNamespace(p) || dhtInNamespace(clean) {
		return p != strings.ToLower(p) || r.URL.EscapedPath() != p || clean != p
	}
	for _, candidate := range dhtDecodedPaths(r) {
		if dhtInNamespace(candidate) || dhtInNamespace(dhtCleanPath(candidate)) {
			return true
		}
	}
	return false
}

func dhtRedirectUncleanPath(w http.ResponseWriter, r *http.Request) {
	u := *r.URL
	u.Path = dhtCleanPath(r.URL.Path)
	w.Header().Set("Location", u.String())
	w.WriteHeader(http.StatusMovedPermanently)
}

// registerDHTAPIRoutes adds the /api/dht/* group to r, serving the Server's
// in-process DHT handlers. Writes and reads have separate rate limiters, so a
// flood of anonymous read IPs cannot exhaust the table that authenticated
// writes need.
func (s *Server) registerDHTAPIRoutes(r *mux.Router, deps dhtAPIDeps) {
	writeLimiter := newDHTRateLimiter(deps.now)
	readLimiter := newDHTRateLimiter(deps.now)

	r.SkipClean(true)
	r.MatcherFunc(func(req *http.Request, _ *mux.RouteMatch) bool {
		return dhtVariantPath(req)
	}).HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
	})
	r.MatcherFunc(func(req *http.Request, _ *mux.RouteMatch) bool {
		return dhtCleanPath(req.URL.Path) != req.URL.Path
	}).HandlerFunc(dhtRedirectUncleanPath)

	r.HandleFunc("/api/dht/announce", withDHTWrite(deps, writeLimiter, s.handleDHTAnnounce)).Methods("POST")
	r.HandleFunc("/api/dht/bootstrap", withDHTWrite(deps, writeLimiter, s.handleDHTBootstrap)).Methods("POST")
	r.HandleFunc("/api/dht/cache-resource", withDHTWrite(deps, writeLimiter, s.handleCacheResource)).Methods("POST")
	r.HandleFunc("/api/dht/announce-all-cached", withDHTWrite(deps, writeLimiter, s.handleAnnounceAllCached)).Methods("POST")

	r.HandleFunc("/api/dht/find", withDHTRead(readLimiter, s.handleDHTFind)).Methods("GET")
	r.HandleFunc("/api/dht/peers", withDHTRead(readLimiter, s.handleDHTPeers)).Methods("GET")
	r.HandleFunc("/api/dht/cache-status", withDHTRead(readLimiter, withGatedCacheHeaders(s.handleCacheStatus))).Methods("GET")

	// Must stay after the routes above: anything under /api/dht that no route
	// accepted is answered here and never reaches the /api/ backend catch-all.
	r.PathPrefix("/api/dht").HandlerFunc(dhtUnmatched)
}
