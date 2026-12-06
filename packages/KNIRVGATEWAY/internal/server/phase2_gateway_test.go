package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/mux"
)

// Phase 2 regression tests for tla/FINDINGS.md H4, M5, L1 and L3.

// H4: encoding/json matches "Method" case-insensitively, so a read-looking
// "method" followed by "Method":"broadcast_tx_sync" must be gated.
func TestPhase2H4CaseVariantMethodIsGated(t *testing.T) {
	router, hits := newXionTestRouter(t, xionFakeAuthorizer{token: xionTestSession})
	for _, body := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"status","Method":"broadcast_tx_sync","params":{"tx":"AA=="}}`,
		`{"jsonrpc":"2.0","id":1,"METHOD":"broadcast_tx_commit","params":{"tx":"AA=="}}`,
		`[{"method":"status"},{"mEtHoD":"broadcast_tx_async"}]`,
	} {
		before := atomic.LoadInt32(hits)
		rec := doXion(t, router, http.MethodPost, "/api/xion/rpc/", body, "")
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("body %s: status = %d, want 401", body, rec.Code)
		}
		if atomic.LoadInt32(hits) != before {
			t.Errorf("body %s: forwarded upstream without login", body)
		}
	}
}

// H4: the legacy /xion/rpc and /xion/rest prefixes go through the same gate.
func TestPhase2H4LegacyPrefixesAreGated(t *testing.T) {
	router, hits := newXionTestRouter(t, xionFakeAuthorizer{token: xionTestSession})
	const broadcast = `{"jsonrpc":"2.0","id":1,"method":"broadcast_tx_sync","params":{"tx":"AA=="}}`
	cases := []struct {
		name, method, target, body, auth string
		want                             int
		hit                              bool
	}{
		{"legacy rpc broadcast without login", http.MethodPost, "/xion/rpc/", broadcast, "", http.StatusUnauthorized, false},
		{"legacy rpc GET broadcast without login", http.MethodGet, "/xion/rpc/broadcast_tx_sync?tx=0x00", "", "", http.StatusUnauthorized, false},
		{"legacy rest broadcast without login", http.MethodPost, "/xion/rest/cosmos/tx/v1beta1/txs", `{"tx_bytes":"AA=="}`, "", http.StatusUnauthorized, false},
		{"legacy rpc read still open", http.MethodGet, "/xion/rpc/status", "", "", http.StatusOK, true},
		{"legacy rest read still open", http.MethodGet, "/xion/rest/cosmos/bank/v1beta1/balances/x", "", "", http.StatusOK, true},
		{"legacy rpc broadcast with login", http.MethodPost, "/xion/rpc/", broadcast, xionTestSession, http.StatusOK, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := atomic.LoadInt32(hits)
			rec := doXion(t, router, tc.method, tc.target, tc.body, tc.auth)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d (body %q)", rec.Code, tc.want, rec.Body.String())
			}
			if got := atomic.LoadInt32(hits) > before; got != tc.hit {
				t.Fatalf("forwarded = %v, want %v", got, tc.hit)
			}
		})
	}
}

func phase2ShardIndex(l *dhtRateLimiter, key string) int {
	s := l.shard(key)
	for i := range l.shards {
		if &l.shards[i] == s {
			return i
		}
	}
	return -1
}

// M5: evicting a key that has used part of its budget must not reset it.
func TestPhase2M5EvictionDoesNotResetBudget(t *testing.T) {
	_, l := newRateTestLimiter()
	const limit = 3
	victim := "read|victim"
	for i := 0; i < limit-1; i++ {
		if !l.allow(victim, limit) {
			t.Fatalf("victim request %d refused", i+1)
		}
	}
	idx := phase2ShardIndex(l, victim)
	for _, k := range shardKeys(l, idx, "read|churn-", 2*dhtRateShardCap) {
		l.allow(k, limit)
	}
	if l.isTracked(victim) {
		t.Fatal("victim still tracked; the test did not exercise eviction")
	}
	if !l.allow(victim, limit) {
		t.Fatal("victim refused its last in-budget request")
	}
	if l.allow(victim, limit) {
		t.Fatal("victim regained budget after being evicted (M5)")
	}
}

// M5: a shard full of saturated keys must not refuse an unrelated key's
// first request; the key is counted in the overflow sketch instead.
func TestPhase2M5SaturatedShardServesNewKeyWithinBudget(t *testing.T) {
	_, l := newRateTestLimiter()
	const limit = 2
	for _, k := range shardKeys(l, 0, "read|sat-", dhtRateShardCap) {
		for i := 0; i < limit; i++ {
			l.allow(k, limit)
		}
	}
	fresh := shardKeys(l, 0, "read|fresh-", 1)[0]
	for i := 0; i < limit; i++ {
		if !l.allow(fresh, limit) {
			t.Fatalf("fresh key request %d refused while the shard was saturated", i+1)
		}
	}
	if l.allow(fresh, limit) {
		t.Fatal("fresh key admitted past its budget via the overflow path")
	}
	if !l.blocked(fresh, limit) {
		t.Fatal("blocked() does not see the overflow count")
	}
}

// H4 with the production router setting: registerDHTAPIRoutes calls
// SkipClean(true) on the shared router, so dot segments reach the Xion gate
// unclean. The gate must classify them as sends (fail closed).
func TestPhase2H4DotSegmentsFailClosedWithSkipClean(t *testing.T) {
	router, hits := newXionTestRouter(t, xionFakeAuthorizer{token: xionTestSession})
	router.SkipClean(true)
	for _, target := range []string{
		"/xion/rpc/status/../broadcast_tx_sync?tx=0x00",
		"/api/xion/rpc/status/../broadcast_tx_sync?tx=0x00",
		"/xion/rpc//broadcast_tx_sync?tx=0x00",
	} {
		before := atomic.LoadInt32(hits)
		rec := doXion(t, router, http.MethodGet, target, "", "")
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: status = %d, want 401", target, rec.Code)
		}
		if atomic.LoadInt32(hits) != before {
			t.Errorf("%s: forwarded upstream without login", target)
		}
	}
}

// L3: two addresses in the same IPv6 /64 share one read budget.
func TestPhase2L3IPv6ReadKeyIsSlash64(t *testing.T) {
	a := httptest.NewRequest(http.MethodGet, "/api/dht/peers", nil)
	a.RemoteAddr = "[2001:db8:1:2::1]:4000"
	b := httptest.NewRequest(http.MethodGet, "/api/dht/peers", nil)
	b.RemoteAddr = "[2001:db8:1:2:ffff::9]:4001"
	c := httptest.NewRequest(http.MethodGet, "/api/dht/peers", nil)
	c.RemoteAddr = "[2001:db8:1:3::1]:4000"
	if dhtClientKey(a) != dhtClientKey(b) {
		t.Errorf("same /64 gave different keys: %q vs %q", dhtClientKey(a), dhtClientKey(b))
	}
	if dhtClientKey(a) == dhtClientKey(c) {
		t.Errorf("different /64s share a key: %q", dhtClientKey(a))
	}
	v4 := httptest.NewRequest(http.MethodGet, "/api/dht/peers", nil)
	v4.RemoteAddr = "192.0.2.10:5555"
	if got := dhtClientKey(v4); got != "192.0.2.10" {
		t.Errorf("IPv4 key = %q", got)
	}
}

// L1: concurrent bad guesses from one peer cannot exceed the failure budget,
// because each request reserves its slot before the credential is checked.
func TestPhase2L1ConcurrentGuessesBoundedByBudget(t *testing.T) {
	var entered int32
	gate := make(chan struct{})
	identify := func(ctx context.Context, _ string) (string, error) {
		atomic.AddInt32(&entered, 1)
		<-gate
		return "", errInvalidSession
	}
	deps := turnCredentialDeps{secret: turnTestSecret, udpPort: 3478, tcpPort: 3479, identify: identify}
	r := mux.NewRouter()
	r.HandleFunc("/api/turn/credentials", withTurnCredentials(deps, newTurnLimiters(nil), deps.handler())).Methods("POST")

	const n = turnCredentialsFailureLimitPerMinute + 15
	var done int32
	var wg sync.WaitGroup
	codes := make([]int, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			defer atomic.AddInt32(&done, 1)
			codes[i] = turnPostFrom(t, r, "192.0.2.77:6000", "Bearer guess", "").Code
		}(i)
	}
	deadline := time.Now().Add(10 * time.Second)
	for atomic.LoadInt32(&entered)+atomic.LoadInt32(&done) < n && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	got := atomic.LoadInt32(&entered)
	close(gate)
	wg.Wait()
	if got > turnCredentialsFailureLimitPerMinute {
		t.Fatalf("%d concurrent guesses reached the session check, budget is %d", got, turnCredentialsFailureLimitPerMinute)
	}
	limited := 0
	for _, c := range codes {
		if c == http.StatusTooManyRequests {
			limited++
		}
	}
	if limited != n-turnCredentialsFailureLimitPerMinute {
		t.Fatalf("429 responses = %d, want %d", limited, n-turnCredentialsFailureLimitPerMinute)
	}
}

// L1: valid credentials and an unavailable identity service refund the
// reserved slot, so they never use up the failure budget.
func TestPhase2L1SuccessAndOutageRefundReservation(t *testing.T) {
	fake := newFakeTurnIdentifier()
	rig := newTurnCredentialTestRouter(turnTestSecret, "turn.example.test", nil, fake)
	const peer = "192.0.2.88:7000"
	for i := 0; i < turnCredentialsFailureLimitPerMinute-1; i++ {
		if rec := turnPostFrom(t, rig.router, peer, "Bearer bad", ""); rec.Code != http.StatusUnauthorized {
			t.Fatalf("guess %d: status %d", i+1, rec.Code)
		}
	}
	for i := 0; i < 5; i++ {
		if rec := turnPostFrom(t, rig.router, peer, "Bearer device-ok", ""); rec.Code != http.StatusOK {
			t.Fatalf("valid request %d: status %d", i+1, rec.Code)
		}
	}
	fake.mu.Lock()
	fake.err = errors.New("backend down")
	fake.mu.Unlock()
	for i := 0; i < 3; i++ {
		if rec := turnPostFrom(t, rig.router, peer, "Bearer device-ok", ""); rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("outage request %d: status %d", i+1, rec.Code)
		}
	}
	fake.mu.Lock()
	fake.err = nil
	fake.mu.Unlock()
	if rec := turnPostFrom(t, rig.router, peer, "Bearer bad", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("last in-budget guess: status %d (successes or outages consumed the budget)", rec.Code)
	}
	if rec := turnPostFrom(t, rig.router, peer, "Bearer bad", ""); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("guess past budget: status %d, want 429", rec.Code)
	}
}
