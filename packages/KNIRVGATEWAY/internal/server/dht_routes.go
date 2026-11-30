package server

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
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

// dhtRateLimiter is a fixed-window counter keyed by subject or client IP. The
// number of tracked keys is bounded by dhtRateMaxTrackedKeys: when the table is
// full, unknown keys are refused until expired windows are swept, so a flood of
// distinct keys cannot grow memory or force a scan on every request.
type dhtRateLimiter struct {
	mu        sync.Mutex
	now       func() time.Time
	windows   map[string]dhtWindow
	lastSweep time.Time
}

type dhtWindow struct {
	start time.Time
	count int
}

func newDHTRateLimiter(now func() time.Time) *dhtRateLimiter {
	if now == nil {
		now = time.Now
	}
	return &dhtRateLimiter{now: now, windows: make(map[string]dhtWindow)}
}

// sweepExpiredLocked drops expired windows. It runs at most once per window, so
// a full table costs one scan per window rather than one scan per request.
// The caller must hold l.mu.
func (l *dhtRateLimiter) sweepExpiredLocked(now time.Time) {
	if !l.lastSweep.IsZero() && now.Sub(l.lastSweep) < dhtRateWindow {
		return
	}
	l.lastSweep = now
	for k, v := range l.windows {
		if now.Sub(v.start) >= dhtRateWindow {
			delete(l.windows, k)
		}
	}
}

// allow records one request for key and reports whether it is within limit
// requests per window. A new key is refused when the table is full and no
// expired window could be swept.
func (l *dhtRateLimiter) allow(key string, limit int) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now()
	w, ok := l.windows[key]
	if !ok && len(l.windows) >= dhtRateMaxTrackedKeys {
		l.sweepExpiredLocked(now)
		if len(l.windows) >= dhtRateMaxTrackedKeys {
			return false
		}
	}
	if !ok || now.Sub(w.start) >= dhtRateWindow {
		w = dhtWindow{start: now}
	}
	allowed := w.count < limit
	if allowed {
		w.count++
	}
	l.windows[key] = w
	return allowed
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

// dhtClientIP keys read rate limits on the TCP peer address. X-Forwarded-For is
// not trusted here because the gateway may be reached directly.
func dhtClientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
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
		if !limiter.allow("read|"+dhtClientIP(r), dhtAPIReadLimitPerMinute) {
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
