package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeAuditClock is an injectable clock for the denied_blocked rate limit. It never
// reads the wall clock, so the tests are deterministic.
type fakeAuditClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeAuditClock() *fakeAuditClock {
	return &fakeAuditClock{t: time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)}
}

func (c *fakeAuditClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeAuditClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

const limitTestRemote = "203.0.113.9:5555"

// serveBlockedLimited sends one anonymous blocked attempt through the limited handler.
func serveBlockedLimited(h http.HandlerFunc, method, path string) {
	req := httptest.NewRequest(method, path, strings.NewReader("body-canary"))
	req.RemoteAddr = limitTestRemote
	h(httptest.NewRecorder(), req)
}

// blockedLineCounts parses the audit lines in buf. It returns the single denied_blocked
// lines, the summary lines, and the sum of the suppressed_count values on the summaries.
func blockedLineCounts(t *testing.T, buf string) (singles, summaries int, suppressed uint64) {
	t.Helper()
	for _, l := range auditLines(t, buf) {
		switch l["outcome"] {
		case adminAuditOutcomeDeniedBlocked:
			singles++
		case adminAuditOutcomeDeniedBlockedSuppressed:
			summaries++
			n, ok := l["suppressed_count"].(float64)
			if !ok {
				t.Fatalf("summary line without suppressed_count: %v", l)
			}
			suppressed += uint64(n)
		}
	}
	return singles, summaries, suppressed
}

// pendingSuppressed is the count of attempts suppressed and not yet written as a summary.
func pendingSuppressed(lim *blockedAuditLimiter) uint64 {
	lim.mu.Lock()
	defer lim.mu.Unlock()
	var n uint64
	for _, b := range lim.buckets {
		n += b.suppressed
	}
	return n
}

// A flood at one instant: the first burst lines are logged, the rest are counted, and the
// summary count matches the suppressed requests exactly once the window has passed.
func TestBlockedAuditLimit_FloodCountExact(t *testing.T) {
	clk := newFakeAuditClock()
	logger, buf := newAuditLogger()
	lim := newBlockedAuditLimiter(clk.now)
	h := auditChainBlockedLimited(logger, lim)
	const path = "/api/chain/add_reflection"
	const flood = 5000

	for i := 0; i < flood; i++ {
		serveBlockedLimited(h, http.MethodPost, path)
	}
	singles, summaries, _ := blockedLineCounts(t, buf.String())
	if singles != blockedAuditBurst || summaries != 0 {
		t.Fatalf("during flood: singles=%d summaries=%d, want %d and 0", singles, summaries, blockedAuditBurst)
	}
	if got := pendingSuppressed(lim); got != flood-blockedAuditBurst {
		t.Fatalf("pending suppressed=%d, want %d", got, flood-blockedAuditBurst)
	}

	// One second later the next attempt writes the summary and its own line.
	clk.advance(time.Second)
	serveBlockedLimited(h, http.MethodPost, path)
	singles, summaries, suppressed := blockedLineCounts(t, buf.String())
	if summaries != 1 {
		t.Fatalf("summaries=%d, want 1", summaries)
	}
	if suppressed != flood-blockedAuditBurst {
		t.Fatalf("summary suppressed_count=%d, want %d", suppressed, flood-blockedAuditBurst)
	}
	if pendingSuppressed(lim) != 0 {
		t.Fatalf("pending suppressed=%d after summary, want 0", pendingSuppressed(lim))
	}
	// Every attempt is accounted for: single lines + counted in summaries + pending.
	total := uint64(singles) + suppressed + pendingSuppressed(lim)
	if total != flood+1 {
		t.Fatalf("accounting: singles(%d)+suppressed(%d)+pending = %d, want %d requests", singles, suppressed, total, flood+1)
	}
}

// Over a sustained flood the line count stays within burst + rate * elapsed seconds,
// and the accounting still balances.
func TestBlockedAuditLimit_SustainedRateBounded(t *testing.T) {
	clk := newFakeAuditClock()
	logger, buf := newAuditLogger()
	lim := newBlockedAuditLimiter(clk.now)
	h := auditChainBlockedLimited(logger, lim)
	const path = "/test/faucet"
	const perSecond = 1000
	const seconds = 10

	for s := 0; s < seconds; s++ {
		for i := 0; i < perSecond; i++ {
			serveBlockedLimited(h, http.MethodPost, path)
		}
		if s < seconds-1 {
			clk.advance(time.Second)
		}
	}
	singles, summaries, suppressed := blockedLineCounts(t, buf.String())
	lines := singles + summaries
	// Elapsed time from the first request to the last is seconds-1 seconds.
	// Literal contract (burst 20, 5 lines/s): a changed constant must fail this test.
	// Upper: burst 20 + 5 * 9 refilled seconds = 65 tokens, one per line (derived).
	// Lower: the upper bound minus one token, a one-token slack, since the arithmetic gives
	// no other derivation.
	// The live run writes 65. A rate of 3/s writes 47 and fails.
	const upper, lower = 65, 64
	if lines > upper || lines < lower {
		t.Fatalf("lines=%d over %d requests in %d s, want %d..%d", lines, perSecond*seconds, seconds-1, lower, upper)
	}
	if summaries == 0 {
		t.Fatalf("no summary line in a sustained flood")
	}
	total := uint64(singles) + suppressed + pendingSuppressed(lim)
	if total != perSecond*seconds {
		t.Fatalf("accounting: %d != %d requests", total, perSecond*seconds)
	}
}

// The burst from one instant is exactly 20 lines, with literal bounds: a burst of 10
// (fewer) or 40 (more) fails here as well as in the flood test.
func TestBlockedAuditLimit_BurstLowerBound(t *testing.T) {
	clk := newFakeAuditClock()
	logger, buf := newAuditLogger()
	h := auditChainBlockedLimited(logger, newBlockedAuditLimiter(clk.now))
	for i := 0; i < 1000; i++ {
		serveBlockedLimited(h, http.MethodPost, "/api/chain/add_reflection")
	}
	singles, summaries, _ := blockedLineCounts(t, buf.String())
	if singles != 20 || summaries != 0 {
		t.Fatalf("burst from one instant: singles=%d summaries=%d, want 20 and 0", singles, summaries)
	}
}

// A normal single attempt is logged, and so is each one spaced out in time.
func TestBlockedAuditLimit_SingleAttemptsLogged(t *testing.T) {
	clk := newFakeAuditClock()
	logger, buf := newAuditLogger()
	h := auditChainBlockedLimited(logger, newBlockedAuditLimiter(clk.now))
	for i := 0; i < 3; i++ {
		serveBlockedLimited(h, http.MethodPost, "/api/chain/add_reflection")
		clk.advance(2 * time.Second)
	}
	lines := auditLines(t, buf.String())
	if len(lines) != 3 {
		t.Fatalf("lines=%d, want 3; log=%s", len(lines), buf.String())
	}
	for _, l := range lines {
		if l["outcome"] != adminAuditOutcomeDeniedBlocked || l["route"] != "/add_reflection" ||
			l["method"] != http.MethodPost || l["remote_addr"] != "203.0.113.9" {
			t.Fatalf("unexpected single line: %v", l)
		}
	}
}

// Each route has its own bucket: exhausting one does not silence another.
func TestBlockedAuditLimit_PerRouteBuckets(t *testing.T) {
	clk := newFakeAuditClock()
	logger, buf := newAuditLogger()
	lim := newBlockedAuditLimiter(clk.now)
	h := auditChainBlockedLimited(logger, lim)
	for i := 0; i < 100; i++ {
		serveBlockedLimited(h, http.MethodPost, "/api/chain/add_reflection")
	}
	serveBlockedLimited(h, http.MethodPost, "/api/chain/test/faucet")

	var faucet int
	for _, l := range auditLines(t, buf.String()) {
		if l["route"] == "/test/faucet" && l["outcome"] == adminAuditOutcomeDeniedBlocked {
			faucet++
		}
	}
	if faucet != 1 {
		t.Fatalf("faucet lines=%d, want 1 (its own bucket); log=%s", faucet, buf.String())
	}
	if len(lim.buckets) != 2 {
		t.Fatalf("buckets=%d, want 2 (one per route)", len(lim.buckets))
	}
}

// The summary carries the route and the interval start, and no remote address or subject.
func TestBlockedAuditLimit_SummaryFields(t *testing.T) {
	clk := newFakeAuditClock()
	logger, buf := newAuditLogger()
	h := auditChainBlockedLimited(logger, newBlockedAuditLimiter(clk.now))
	for i := 0; i < 30; i++ {
		serveBlockedLimited(h, http.MethodPost, "/api/chain/add_reflection")
	}
	clk.advance(time.Second)
	serveBlockedLimited(h, http.MethodPost, "/api/chain/add_reflection")

	var summary map[string]any
	for _, l := range auditLines(t, buf.String()) {
		if l["outcome"] == adminAuditOutcomeDeniedBlockedSuppressed {
			summary = l
		}
	}
	if summary == nil {
		t.Fatalf("no summary line; log=%s", buf.String())
	}
	if summary["route"] != "/add_reflection" || summary["remote_addr"] != "-" ||
		summary["subject"] != "-" || summary["method"] != "-" || summary["status"] != float64(404) {
		t.Fatalf("summary fields: %v", summary)
	}
	if summary["suppressed_count"] != float64(10) {
		t.Fatalf("suppressed_count=%v, want 10", summary["suppressed_count"])
	}
	start, _ := summary["interval_start"].(string)
	want := clk.now().Add(-time.Second).Format(time.RFC3339Nano)
	if start != want {
		t.Fatalf("interval_start=%q, want %q", start, want)
	}
}

// Hostile and unmatched paths never add a bucket: the keys stay within the route table,
// the fixed /internal/* name and the empty marker.
func TestBlockedAuditLimit_HostilePathsNoExtraBuckets(t *testing.T) {
	clk := newFakeAuditClock()
	logger, _ := newAuditLogger()
	lim := newBlockedAuditLimiter(clk.now)
	h := auditChainBlockedLimited(logger, lim)

	paths := []string{
		"/api/chain/%0d%0aFAKE",
		"/api/chain/%c0%af",
		"/api/chain/%00",
		"/api/chain/" + strings.Repeat("a", 9000),
		"/api/chain/;x/chain",
		"/api/chain/internal/db",
	}
	for i := 0; i < 500; i++ {
		paths = append(paths,
			fmt.Sprintf("/api/chain/nope%d", i),
			fmt.Sprintf("/api/chain/internal/x%d", i),
			fmt.Sprintf("/api/chain/add_reflection;%d", i),
		)
	}
	for _, p := range paths {
		serveBlockedLimited(h, http.MethodPost, p)
	}

	allowed := map[string]bool{adminAuditInternalRoute: true, adminAuditEmptyMarker: true}
	for k := range chainBlockedPaths {
		allowed[k] = true
	}
	for k := range lim.buckets {
		if !allowed[k] {
			t.Fatalf("bucket key %q is not a route-table name", k)
		}
	}
	if len(lim.buckets) > len(allowed) {
		t.Fatalf("buckets=%d, want at most %d", len(lim.buckets), len(allowed))
	}
}

// Gated admin writes are audited one line per attempt, allowed or denied, never limited.
func TestChainAdminAudit_GatedWritesNeverSuppressed(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	logger, buf := newAuditLogger()
	s, hits := newAdminAuditServer(t, logger, http.StatusOK)

	const n = 100
	admin := auditToken(t, secret, "admin", "admin-sub-1")
	for i := 0; i < n; i++ {
		auditServe(s, http.MethodPost, auditPath, admin, limitTestRemote)
	}
	for i := 0; i < n; i++ {
		auditServe(s, http.MethodPost, auditPath, "", limitTestRemote)
	}
	if *hits != n {
		t.Fatalf("chain hits=%d, want %d", *hits, n)
	}
	var allowed, denied, other int
	for _, l := range auditLines(t, buf.String()) {
		switch l["outcome"] {
		case adminAuditOutcomeAllowed:
			allowed++
		case adminAuditOutcomeDeniedUnauthenticated:
			denied++
		default:
			other++
		}
	}
	if allowed != n || denied != n || other != 0 {
		t.Fatalf("gated lines: allowed=%d denied=%d other=%d, want %d %d 0", allowed, denied, other, n, n)
	}
}

// An idle route does not bank more than the burst: after a long quiet period a flood
// still gets at most blockedAuditBurst lines at once.
func TestBlockedAuditLimit_IdleDoesNotBankBurst(t *testing.T) {
	clk := newFakeAuditClock()
	logger, buf := newAuditLogger()
	h := auditChainBlockedLimited(logger, newBlockedAuditLimiter(clk.now))
	// The first attempt creates the bucket; then the route goes quiet for an hour.
	serveBlockedLimited(h, http.MethodPost, "/api/chain/add_reflection")
	clk.advance(time.Hour)
	for i := 0; i < 100; i++ {
		serveBlockedLimited(h, http.MethodPost, "/api/chain/add_reflection")
	}
	// The first attempt plus one burst; the idle hour does not bank more than the burst.
	if singles, _, _ := blockedLineCounts(t, buf.String()); singles != blockedAuditBurst+1 {
		t.Fatalf("lines after idle hour=%d, want %d", singles, blockedAuditBurst+1)
	}
}
