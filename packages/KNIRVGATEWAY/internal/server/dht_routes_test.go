package server

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/config"
	"github.com/golang-jwt/jwt/v5"
	"github.com/gorilla/mux"
)

const (
	dhtTestInternalToken = "synthetic-internal-token-for-tests"
	dhtTestJWTSecret     = "synthetic-jwt-secret-for-tests"
	dhtTestSession       = "Bearer synthetic-session-token"
)

// fakeSessionAuthorizer accepts exactly one synthetic session header.
type fakeSessionAuthorizer struct{ accepted string }

func (f fakeSessionAuthorizer) Authorize(_ context.Context, authorization string) error {
	if authorization == f.accepted {
		return nil
	}
	return errInvalidSession
}

func (f fakeSessionAuthorizer) AuthorizeWithWallet(ctx context.Context, authorization string) (string, error) {
	return "", f.Authorize(ctx, authorization)
}

// fakeClock is a settable time source for the rate limiter.
type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time { return c.t }

func newDHTTestRouter(t *testing.T, clock *fakeClock) *mux.Router {
	t.Helper()
	t.Setenv("KNIRV_JWT_SECRET", dhtTestJWTSecret)
	r := mux.NewRouter()
	// dhtManager is nil, so an authorised request reaches the handler and gets 503.
	// config is set because handleCacheStatus reads the internal token from it.
	s := &Server{config: &config.Config{InternalAuthToken: dhtTestInternalToken}}
	deps := dhtAPIDeps{
		internalToken: dhtTestInternalToken,
		authorizer:    fakeSessionAuthorizer{accepted: dhtTestSession},
	}
	if clock != nil {
		deps.now = clock.now
	}
	s.registerDHTAPIRoutes(r, deps)
	return r
}

func dhtTestAdminToken(t *testing.T) string {
	t.Helper()
	claims := &adminClaims{
		Role: "admin",
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   "synthetic-admin",
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		},
	}
	tok, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(dhtTestJWTSecret))
	if err != nil {
		t.Fatalf("sign synthetic admin token: %v", err)
	}
	return "Bearer " + tok
}

func serveDHT(r http.Handler, method, target, remote string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(`{"id":"x","type":"y"}`))
	req.RemoteAddr = remote
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

var dhtWriteRoutes = []string{
	"/api/dht/announce",
	"/api/dht/bootstrap",
	"/api/dht/cache-resource",
	"/api/dht/announce-all-cached",
}

func TestDHTWriteRoutesRejectAnonymousCallers(t *testing.T) {
	r := newDHTTestRouter(t, nil)
	for _, route := range dhtWriteRoutes {
		rec := serveDHT(r, http.MethodPost, route, "192.0.2.1:1000", nil)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s anonymous: got %d, want 401", route, rec.Code)
		}
		if !strings.Contains(rec.Header().Get("Vary"), "Authorization") {
			t.Errorf("%s 401 response must vary on Authorization", route)
		}
	}
}

func TestDHTWriteRoutesAcceptEachCredentialClass(t *testing.T) {
	r := newDHTTestRouter(t, nil)
	admin := dhtTestAdminToken(t)
	cases := map[string]map[string]string{
		"internal token": {"X-KNIRV-Internal-Token": dhtTestInternalToken},
		"admin JWT":      {"Authorization": admin},
		"session":        {"Authorization": dhtTestSession},
	}
	for name, headers := range cases {
		for _, route := range dhtWriteRoutes {
			rec := serveDHT(r, http.MethodPost, route, "192.0.2.2:1000", headers)
			// 503 proves auth passed and the in-process handler ran (no DHT in tests).
			if rec.Code != http.StatusServiceUnavailable {
				t.Errorf("%s via %s: got %d, want 503 from handler", route, name, rec.Code)
			}
		}
	}
}

func TestDHTWriteRoutesRejectWrongCredentials(t *testing.T) {
	r := newDHTTestRouter(t, nil)
	bad := map[string]map[string]string{
		"wrong internal token": {"X-KNIRV-Internal-Token": "not-the-token"},
		"unknown session":      {"Authorization": "Bearer someone-else"},
		"malformed admin":      {"Authorization": "Bearer not.a.jwt"},
	}
	for name, headers := range bad {
		rec := serveDHT(r, http.MethodPost, "/api/dht/announce", "192.0.2.3:1000", headers)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: got %d, want 401", name, rec.Code)
		}
	}
}

func TestDHTWriteWithoutSessionAuthorizerStillAcceptsInternalToken(t *testing.T) {
	t.Setenv("KNIRV_JWT_SECRET", dhtTestJWTSecret)
	r := mux.NewRouter()
	s := &Server{}
	s.registerDHTAPIRoutes(r, dhtAPIDeps{internalToken: dhtTestInternalToken, authorizer: nil})

	if rec := serveDHT(r, http.MethodPost, "/api/dht/announce", "192.0.2.4:1000", map[string]string{"Authorization": dhtTestSession}); rec.Code != http.StatusUnauthorized {
		t.Errorf("session with no authorizer configured: got %d, want 401", rec.Code)
	}
	if rec := serveDHT(r, http.MethodPost, "/api/dht/announce", "192.0.2.4:1000", map[string]string{"X-KNIRV-Internal-Token": dhtTestInternalToken}); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("internal token with no authorizer: got %d, want 503", rec.Code)
	}
}

func TestDHTReadRoutesArePublic(t *testing.T) {
	r := newDHTTestRouter(t, nil)

	// find: no auth required. With no DHT manager the handler answers 503 before
	// its parameter check, so reaching 503 proves the route is public.
	if rec := serveDHT(r, http.MethodGet, "/api/dht/find", "192.0.2.5:1000", nil); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("find anonymous: got %d, want 503 from handler (public route)", rec.Code)
	}
	if rec := serveDHT(r, http.MethodGet, "/api/dht/peers", "192.0.2.5:1000", nil); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("peers anonymous: got %d, want 503 from handler", rec.Code)
	}
}

func TestDHTCacheStatusKeepsGatedCacheHeaders(t *testing.T) {
	r := newDHTTestRouter(t, nil)

	// Anonymous: the handler's privilege check refuses before the DHT lookup.
	anon := serveDHT(r, http.MethodGet, "/api/dht/cache-status", "192.0.2.6:1000", nil)
	if anon.Code != http.StatusUnauthorized {
		t.Errorf("cache-status anonymous: got %d, want 401", anon.Code)
	}
	if got := anon.Header().Get("Cache-Control"); got != gatedCacheControl {
		t.Errorf("cache-status Cache-Control = %q, want %q", got, gatedCacheControl)
	}
	if !strings.Contains(anon.Header().Get("Vary"), "Authorization") {
		t.Errorf("cache-status must vary on Authorization, got %q", anon.Header().Get("Vary"))
	}

	// Privileged: passes the check and reaches the handler (503, no DHT in tests).
	priv := serveDHT(r, http.MethodGet, "/api/dht/cache-status", "192.0.2.6:1000", map[string]string{"X-KNIRV-Internal-Token": dhtTestInternalToken})
	if priv.Code != http.StatusServiceUnavailable {
		t.Errorf("cache-status privileged: got %d, want 503 from handler", priv.Code)
	}
	if got := priv.Header().Get("Cache-Control"); got != gatedCacheControl {
		t.Errorf("privileged cache-status Cache-Control = %q, want %q", got, gatedCacheControl)
	}
}

func TestDHTRoutesRejectWrongMethod(t *testing.T) {
	r := newDHTTestRouter(t, nil)
	if rec := serveDHT(r, http.MethodGet, "/api/dht/announce", "192.0.2.7:1000", map[string]string{"X-KNIRV-Internal-Token": dhtTestInternalToken}); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET announce: got %d, want 405", rec.Code)
	}
	if rec := serveDHT(r, http.MethodPost, "/api/dht/find", "192.0.2.7:1000", nil); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST find: got %d, want 405", rec.Code)
	}
}

func TestDHTWriteRateLimitPerSubjectAndWindowReset(t *testing.T) {
	clock := &fakeClock{t: time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)}
	r := newDHTTestRouter(t, clock)
	internal := map[string]string{"X-KNIRV-Internal-Token": dhtTestInternalToken}

	for i := 0; i < dhtAPIWriteLimitPerMinute; i++ {
		if rec := serveDHT(r, http.MethodPost, "/api/dht/announce", "192.0.2.8:1000", internal); rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("write %d inside limit: got %d", i+1, rec.Code)
		}
	}
	rec := serveDHT(r, http.MethodPost, "/api/dht/announce", "192.0.2.8:1000", internal)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("write over limit: got %d, want 429", rec.Code)
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Error("429 must carry Retry-After")
	}

	// Another subject has its own budget.
	other := map[string]string{"Authorization": dhtTestSession}
	if rec := serveDHT(r, http.MethodPost, "/api/dht/announce", "192.0.2.8:1000", other); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("different subject while first is limited: got %d, want 503", rec.Code)
	}

	// After the window passes the first subject is allowed again.
	clock.t = clock.t.Add(dhtRateWindow)
	if rec := serveDHT(r, http.MethodPost, "/api/dht/announce", "192.0.2.8:1000", internal); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("after window reset: got %d, want 503", rec.Code)
	}
}

func TestDHTReadRateLimitPerClientIP(t *testing.T) {
	clock := &fakeClock{t: time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)}
	r := newDHTTestRouter(t, clock)

	for i := 0; i < dhtAPIReadLimitPerMinute; i++ {
		serveDHT(r, http.MethodGet, "/api/dht/peers", "198.51.100.9:5000", nil)
	}
	if rec := serveDHT(r, http.MethodGet, "/api/dht/peers", "198.51.100.9:6000", nil); rec.Code != http.StatusTooManyRequests {
		t.Errorf("read over limit from same IP: got %d, want 429", rec.Code)
	}
	if rec := serveDHT(r, http.MethodGet, "/api/dht/peers", "198.51.100.10:5000", nil); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("read from other IP: got %d, want 503", rec.Code)
	}
}

func TestDHTReadIgnoresForgedForwardedFor(t *testing.T) {
	clock := &fakeClock{t: time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)}
	r := newDHTTestRouter(t, clock)

	// Every request claims a different forwarded client; the TCP peer is one
	// address, so the forged headers must not buy extra read budget.
	for i := 0; i < dhtAPIReadLimitPerMinute; i++ {
		headers := map[string]string{
			"X-Forwarded-For": "203.0.113." + strconv.Itoa(i%250),
			"X-Real-IP":       "203.0.114." + strconv.Itoa(i%250),
		}
		serveDHT(r, http.MethodGet, "/api/dht/peers", "198.51.100.20:5000", headers)
	}
	forged := map[string]string{"X-Forwarded-For": "203.0.113.251", "X-Real-IP": "203.0.114.251"}
	if rec := serveDHT(r, http.MethodGet, "/api/dht/peers", "198.51.100.20:5000", forged); rec.Code != http.StatusTooManyRequests {
		t.Errorf("forged forwarded headers from limited peer: got %d, want 429", rec.Code)
	}
}

func TestDHTReadTableIsBounded(t *testing.T) {
	clock := &fakeClock{t: time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)}
	l := newDHTRateLimiter(clock.now)
	// Under pressure the table evicts instead of refusing: every first request
	// of a new key is admitted, and the table stays bounded.
	for i := 0; i < 2*dhtRateMaxTrackedKeys; i++ {
		if !l.allow("read|flood-"+strconv.Itoa(i), 2) {
			t.Fatalf("key %d refused on its first request", i)
		}
	}
	if n := l.trackedKeys(); n > dhtRateMaxTrackedKeys {
		t.Errorf("tracked keys = %d, want <= %d (bounded)", n, dhtRateMaxTrackedKeys)
	}
}

func TestDHTReadFloodDoesNotStarveWrites(t *testing.T) {
	clock := &fakeClock{t: time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)}
	r := newDHTTestRouter(t, clock)
	for i := 0; i <= dhtRateMaxTrackedKeys; i++ {
		remote := "10.0." + strconv.Itoa(i/250) + "." + strconv.Itoa(i%250) + ":1000"
		serveDHT(r, http.MethodGet, "/api/dht/find", remote, nil)
	}
	// A new read IP under pressure is still served with its own budget.
	if rec := serveDHT(r, http.MethodGet, "/api/dht/find", "10.9.9.9:1000", nil); rec.Code == http.StatusTooManyRequests {
		t.Fatalf("new read IP while read table under pressure: got 429, want it admitted")
	}
	internal := map[string]string{"X-KNIRV-Internal-Token": dhtTestInternalToken}
	if rec := serveDHT(r, http.MethodPost, "/api/dht/announce", "10.9.9.9:1000", internal); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("authorised write during read flood: got %d, want 503 from handler", rec.Code)
	}
}

func TestDHTWriteUnauthorizedMessageMatchesCredentialClasses(t *testing.T) {
	r := newDHTTestRouter(t, nil)
	rec := serveDHT(r, http.MethodPost, "/api/dht/announce", "192.0.2.9:1000", nil)
	body := rec.Body.String()
	if !strings.Contains(body, "internal token") || !strings.Contains(body, "admin token") || !strings.Contains(body, "valid session") {
		t.Errorf("401 body %q does not name the accepted credential classes", body)
	}
	if strings.Contains(body, "enrolled") {
		t.Errorf("401 body %q still says enrolled session; any valid session is accepted", body)
	}
}

func TestDHTUnmatchedPathsNeverReachCatchAll(t *testing.T) {
	t.Setenv("KNIRV_JWT_SECRET", dhtTestJWTSecret)
	r := mux.NewRouter()
	s := &Server{config: &config.Config{InternalAuthToken: dhtTestInternalToken}}
	s.registerDHTAPIRoutes(r, dhtAPIDeps{
		internalToken: dhtTestInternalToken,
		authorizer:    fakeSessionAuthorizer{accepted: dhtTestSession},
	})
	// Stands in for the backend /api/ catch-all, registered after the DHT group.
	r.PathPrefix("/api/").HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	})

	cases := []struct {
		method, path string
		want         int
	}{
		{http.MethodGet, "/api/dht/nope", http.StatusNotFound},
		{http.MethodGet, "/api/dht/announce/", http.StatusNotFound},
		{http.MethodGet, "/api/dht", http.StatusNotFound},
		{http.MethodPost, "/api/dht/find", http.StatusMethodNotAllowed},
		{http.MethodGet, "/api/dht/announce", http.StatusMethodNotAllowed},
		{http.MethodPost, "/api/dht/peers", http.StatusMethodNotAllowed},
		{http.MethodGet, "/api/dhtx/find", http.StatusNotFound},
	}
	for _, c := range cases {
		rec := serveDHT(r, c.method, c.path, "192.0.2.10:1000", nil)
		if rec.Code != c.want {
			t.Errorf("%s %s: got %d, want %d (catch-all must not see it)", c.method, c.path, rec.Code, c.want)
		}
	}
	// A path outside /api/dht still reaches the catch-all.
	if rec := serveDHT(r, http.MethodGet, "/api/other", "192.0.2.10:1000", nil); rec.Code != http.StatusTeapot {
		t.Errorf("/api/other: got %d, want catch-all 418", rec.Code)
	}
}

func TestDHTPathVariantsNeverReachBackend(t *testing.T) {
	t.Setenv("KNIRV_JWT_SECRET", dhtTestJWTSecret)
	r := mux.NewRouter()
	s := &Server{config: &config.Config{InternalAuthToken: dhtTestInternalToken}}
	s.registerDHTAPIRoutes(r, dhtAPIDeps{
		internalToken: dhtTestInternalToken,
		authorizer:    fakeSessionAuthorizer{accepted: dhtTestSession},
	})
	backendCalls := 0
	r.PathPrefix("/api/").HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		backendCalls++
		w.WriteHeader(http.StatusTeapot)
	})

	variants := []string{
		"/api/DHT/find",
		"/API/dht/find",
		"/Api/dht/announce",
		"/api/Dht/find",
		"/api/dht/FiNd",
		"/api/%64ht/find",
		"/api/dht/%66ind",
		"/api/%64%68t/announce",
		"/api/dht/./find",
		"/api/dht/../find",
		"/api/dht/%2e%2e/find",
		"/api/dht//find",
		"/api//dht/find",
		"/api/dht/find%2Fextra",
	}
	for _, target := range variants {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			before := backendCalls
			rec := serveDHT(r, method, target, "192.0.2.11:1000", nil)
			if rec.Code != http.StatusNotFound {
				t.Errorf("%s %s: got %d, want 404", method, target, rec.Code)
			}
			if backendCalls != before {
				t.Errorf("%s %s reached the synthetic backend", method, target)
			}
		}
	}

	canonical := []struct {
		method, path string
		want         int
	}{
		{http.MethodGet, "/api/dht/find", http.StatusServiceUnavailable},
		{http.MethodGet, "/api/dht/peers", http.StatusServiceUnavailable},
		{http.MethodGet, "/api/dht/cache-status", http.StatusUnauthorized},
		{http.MethodPost, "/api/dht/announce", http.StatusUnauthorized},
		{http.MethodPost, "/api/dht/find", http.StatusMethodNotAllowed},
	}
	for _, c := range canonical {
		before := backendCalls
		rec := serveDHT(r, c.method, c.path, "192.0.2.11:1000", nil)
		if rec.Code != c.want {
			t.Errorf("%s %s: got %d, want %d", c.method, c.path, rec.Code, c.want)
		}
		if backendCalls != before {
			t.Errorf("canonical %s %s reached the synthetic backend", c.method, c.path)
		}
	}

	before := backendCalls
	rec := serveDHT(r, http.MethodGet, "/api/dhtx/../other", "192.0.2.11:1000", nil)
	if rec.Code != http.StatusMovedPermanently || rec.Header().Get("Location") != "/api/other" {
		t.Errorf("non-DHT unclean path: got %d Location %q, want 301 /api/other", rec.Code, rec.Header().Get("Location"))
	}
	if backendCalls != before {
		t.Error("non-DHT unclean path reached the synthetic backend")
	}

	before = backendCalls
	if rec := serveDHT(r, http.MethodGet, "/api/other", "192.0.2.11:1000", nil); rec.Code != http.StatusTeapot {
		t.Errorf("/api/other: got %d, want synthetic backend 418", rec.Code)
	}
	if backendCalls != before+1 {
		t.Errorf("synthetic backend called %d times for /api/other, want %d", backendCalls, before+1)
	}
}

func TestDHTDoubleEncodedVariantsNeverReachBackend(t *testing.T) {
	t.Setenv("KNIRV_JWT_SECRET", dhtTestJWTSecret)
	r := mux.NewRouter()
	s := &Server{config: &config.Config{InternalAuthToken: dhtTestInternalToken}}
	s.registerDHTAPIRoutes(r, dhtAPIDeps{
		internalToken: dhtTestInternalToken,
		authorizer:    fakeSessionAuthorizer{accepted: dhtTestSession},
	})
	backendCalls := 0
	var forwarded []string
	r.PathPrefix("/api/").HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		backendCalls++
		forwarded = append(forwarded, req.RequestURI)
		w.WriteHeader(http.StatusTeapot)
	})

	variants := []string{
		"/api/%2564ht/find",
		"/api/d%2568t/find",
		"/api/%2564%68t/announce",
		"/api/%252564ht/find",
		"/api/%2525252564ht/find",
		"/API/%2564ht/find",
		"/api%252fdht/find",
		"/api/%2564ht%2ffind",
		"/api/%2564ht/./find",
		"/api/%2564ht%2f%252e%252e%2ffind",
		"/api/%2566oo%2f%252e%252e%2fdht%2ffind",
	}
	for _, target := range variants {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			before := backendCalls
			rec := serveDHT(r, method, target, "192.0.2.12:1000", nil)
			if rec.Code != http.StatusNotFound {
				t.Errorf("%s %s: got %d, want 404", method, target, rec.Code)
			}
			if backendCalls != before {
				t.Errorf("%s %s reached the synthetic backend", method, target)
			}
		}
	}

	for _, target := range []string{"/api/other", "/api/other%2564ht/find", "/api/other%2ffind"} {
		before := backendCalls
		rec := serveDHT(r, http.MethodGet, target, "192.0.2.12:1000", nil)
		if rec.Code != http.StatusTeapot {
			t.Errorf("%s: got %d, want synthetic backend 418", target, rec.Code)
		}
		if backendCalls != before+1 {
			t.Fatalf("synthetic backend called %d times for %s, want %d", backendCalls, target, before+1)
		}
		if got := forwarded[len(forwarded)-1]; got != target {
			t.Errorf("synthetic backend saw %q for %s, want unchanged %q", got, target, target)
		}
	}
}

func TestDHTWriteBodyIsCapped(t *testing.T) {
	limiter := newDHTRateLimiter(nil)
	deps := dhtAPIDeps{internalToken: dhtTestInternalToken}
	h := withDHTWrite(deps, limiter, func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.ReadAll(r.Body); err != nil {
			http.Error(w, "too large", http.StatusRequestEntityTooLarge)
			return
		}
		w.WriteHeader(http.StatusOK)
	})

	big := strings.NewReader(strings.Repeat("a", dhtAPIMaxWriteBodyBytes+1))
	req := httptest.NewRequest(http.MethodPost, "/api/dht/announce", big)
	req.Header.Set("X-KNIRV-Internal-Token", dhtTestInternalToken)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized body: got %d, want 413", rec.Code)
	}
}

func TestDHTRateLimiterPrunesExpiredKeys(t *testing.T) {
	clock := &fakeClock{t: time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)}
	l := newDHTRateLimiter(clock.now)
	for i := 0; i <= dhtRateMaxTrackedKeys; i++ {
		l.allow("read|synthetic-"+strconv.Itoa(i), 1)
	}
	// One window later the old generation is still held, but its windows are
	// expired and it is dropped at the next rotation.
	clock.t = clock.t.Add(dhtRateWindow)
	l.allow("read|fresh", 1)
	clock.t = clock.t.Add(dhtRateWindow)
	l.allow("read|fresher", 1)
	if n := l.trackedKeys(); n > 2 {
		t.Errorf("expired windows not pruned: %d tracked keys remain", n)
	}
}

func TestDHTSubjectDigestDoesNotExposeCredential(t *testing.T) {
	cred := "Bearer synthetic-session-token"
	d := dhtSubjectDigest(cred)
	if strings.Contains(d, "synthetic") || strings.Contains(d, "Bearer") || len(d) != 16 {
		t.Errorf("digest %q leaks credential or has unexpected length", d)
	}
}
