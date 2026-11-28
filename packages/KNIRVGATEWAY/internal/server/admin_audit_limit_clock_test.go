package server

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// Clock-edge and identity contract for the denied_blocked line limit (admin_audit_limit.go).
// These tests pin behaviour that the flood tests do not reach: a backward clock step, a
// zero step, a very large forward jump, and an authenticated admin on a blocked route.

// blockedLineTotal is the number of lines written so far: single lines plus summaries.
func blockedLineTotal(t *testing.T, buf string) int {
	t.Helper()
	singles, summaries, _ := blockedLineCounts(t, buf)
	return singles + summaries
}

// Backward clock: a step back in time grants no tokens and removes none. Fail-closed
// means that after the clock returns to the bucket's last refill point, the bucket
// gives only the tokens for the forward time since that point, and no more.
//
// Pinned contract, deliberately narrow:
//   - a backward step refills nothing (no tokens granted);
//   - a backward step removes nothing (tokens are not reduced, and never go negative);
//   - the bucket's refill point stays at the last forward refill, so forward time after
//     the step counts from that point, not from the step.
//
// A different correct implementation that rebases the refill point on a backward step
// would let a clock step back refill the bucket. That is exactly the change mutant M3
// (rebase on backward step) makes, and this test would fail it. Such a change must be
// deliberate: update this test together with the production contract.
func TestBlockedAuditLimit_BackwardClockNoTokens(t *testing.T) {
	clk := newFakeAuditClock()
	logger, buf := newAuditLogger()
	lim := newBlockedAuditLimiter(clk.now)
	h := auditChainBlockedLimited(logger, lim)
	const path = "/api/chain/add_reflection"

	// Drain the burst at T0: 20 lines, tokens now 0, bucket last refilled at T0.
	for i := 0; i < blockedAuditBurst; i++ {
		serveBlockedLimited(h, http.MethodPost, path)
	}
	if got := blockedLineTotal(t, buf.String()); got != blockedAuditBurst {
		t.Fatalf("after drain lines=%d, want %d", got, blockedAuditBurst)
	}

	// Step back one hour. 100 attempts must write nothing: no token is granted for a
	// backward step, and none is taken away either.
	clk.advance(-time.Hour)
	for i := 0; i < 100; i++ {
		serveBlockedLimited(h, http.MethodPost, path)
	}
	if got := blockedLineTotal(t, buf.String()); got != blockedAuditBurst {
		t.Fatalf("after backward step lines=%d, want %d (no tokens for a backward step)", got, blockedAuditBurst)
	}
	if tok := lim.buckets["/add_reflection"].tokens; tok < 0 {
		t.Fatalf("tokens=%v after backward step, must not go negative", tok)
	}

	// Return to T0+2s, i.e. move forward 1h2s from the backward point. Time since the last
	// refill (T0) is 2 s, so at most 10 tokens are granted. Each line costs one token, and a
	// due summary costs two, so 100 attempts write at most 10 lines in this window.
	before := blockedLineTotal(t, buf.String())
	clk.advance(time.Hour + 2*time.Second)
	for i := 0; i < 100; i++ {
		serveBlockedLimited(h, http.MethodPost, path)
	}
	if got := blockedLineTotal(t, buf.String()) - before; got > 10 {
		t.Fatalf("lines after returning to T0+2s=%d, want at most 10 (2 s of refill from T0)", got)
	}
}

// The removal side of the backward-clock contract: a backward step takes no tokens away.
// One line spends one token at T0, leaving 19. After a step back of an hour, the 19 tokens
// that remain must still be available, so 100 attempts write 19 more lines (20 in total).
func TestBlockedAuditLimit_BackwardStepRemovesNoTokens(t *testing.T) {
	clk := newFakeAuditClock()
	logger, buf := newAuditLogger()
	h := auditChainBlockedLimited(logger, newBlockedAuditLimiter(clk.now))
	const path = "/api/chain/add_reflection"

	serveBlockedLimited(h, http.MethodPost, path)
	clk.advance(-time.Hour)
	for i := 0; i < 100; i++ {
		serveBlockedLimited(h, http.MethodPost, path)
	}
	if got := blockedLineTotal(t, buf.String()); got != blockedAuditBurst {
		t.Fatalf("lines after backward step=%d, want %d (the 19 remaining tokens must survive the step)", got, blockedAuditBurst)
	}
}

// A zero step grants nothing: repeated attempts at the same instant after the burst is
// spent write no lines.
func TestBlockedAuditLimit_ZeroStepGrantsNothing(t *testing.T) {
	clk := newFakeAuditClock()
	logger, buf := newAuditLogger()
	h := auditChainBlockedLimited(logger, newBlockedAuditLimiter(clk.now))
	const path = "/api/chain/add_reflection"

	for i := 0; i < blockedAuditBurst; i++ {
		serveBlockedLimited(h, http.MethodPost, path)
	}
	for i := 0; i < 100; i++ {
		serveBlockedLimited(h, http.MethodPost, path) // clock not advanced
	}
	if got := blockedLineTotal(t, buf.String()); got != blockedAuditBurst {
		t.Fatalf("zero-step lines=%d, want %d", got, blockedAuditBurst)
	}
}

// A huge forward jump refills only up to the burst, not in proportion to the idle time.
func TestBlockedAuditLimit_HugeForwardJumpCappedAtBurst(t *testing.T) {
	clk := newFakeAuditClock()
	logger, buf := newAuditLogger()
	lim := newBlockedAuditLimiter(clk.now)
	h := auditChainBlockedLimited(logger, lim)
	const path = "/api/chain/add_reflection"

	for i := 0; i < blockedAuditBurst; i++ {
		serveBlockedLimited(h, http.MethodPost, path)
	}
	clk.advance(1000 * time.Hour)
	for i := 0; i < 100; i++ {
		serveBlockedLimited(h, http.MethodPost, path)
	}
	if got := blockedLineTotal(t, buf.String()); got != 2*blockedAuditBurst {
		t.Fatalf("lines after 1000 h idle=%d, want %d (burst refilled once, then capped)", got, 2*blockedAuditBurst)
	}
	if tok := lim.buckets["/add_reflection"].tokens; tok > blockedAuditBurst {
		t.Fatalf("tokens=%v, capped at burst %d", tok, blockedAuditBurst)
	}
}

// Contract, deliberate: an authenticated admin on a BLOCKED route is limited like an
// anonymous caller. The route is 404 for everyone, so admin identity grants no extra
// lines. A change to this must be deliberate and must update this test.
//
// The exact-20 property (a burst from one instant writes exactly the burst) is not
// asserted here. It is covered clock-injected by TestBlockedAuditLimit_BurstLowerBound,
// which has no wall-clock dependency. This test uses a range because it goes through the
// real router (auditServe -> s.router), so the admin JWT is actually sent and handled. The
// router's limiter reads the wall clock (it is not injectable from here), so the bound is
// derived from the elapsed wall time: every line spends one token, the bucket starts with
// the burst and refills at the rate, so lines <= burst + rate * elapsed. Lines are counted
// from the log, not from the limiter.
func TestBlockedAuditLimit_AdminOnBlockedRouteLimited(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	logger, buf := newAuditLogger()
	s, hits := newAdminAuditServer(t, logger, http.StatusOK)
	const path = "/api/chain/add_reflection"
	admin := auditToken(t, secret, "admin", "admin-sub-1")

	start := time.Now()
	for i := 0; i < 200; i++ {
		rec := auditServe(s, http.MethodPost, path, admin, limitTestRemote)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("admin on blocked route: status=%d, want 404", rec.Code)
		}
	}
	if *hits != 0 {
		t.Fatalf("admin on blocked route reached the chain socket %d times, want 0", *hits)
	}
	singles, summaries, _ := blockedLineCounts(t, buf.String())
	lines := singles + summaries
	if lines < blockedAuditBurst {
		t.Fatalf("admin on blocked route: lines=%d for 200 attempts, want at least the burst %d", lines, blockedAuditBurst)
	}
	if max := float64(blockedAuditBurst) + float64(blockedAuditRatePerSecond)*time.Since(start).Seconds(); float64(lines) > max {
		t.Fatalf("admin on blocked route: lines=%d exceeds burst+rate*elapsed=%.1f", lines, max)
	}
	for _, leak := range []string{secret, admin, "Bearer ", "body-canary", "upstream-body"} {
		if strings.Contains(buf.String(), leak) {
			t.Fatalf("audit log contains %q", leak)
		}
	}
}

// Contract, deliberate: an authenticated admin on a GATED route is never rate limited;
// every attempt is written as one line. Contrast with the blocked-route test above.
func TestBlockedAuditLimit_AdminOnGatedRouteNeverLimited(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	logger, buf := newAuditLogger()
	s, hits := newAdminAuditServer(t, logger, http.StatusOK)

	const n = 200
	admin := auditToken(t, secret, "admin", "admin-sub-1")
	for i := 0; i < n; i++ {
		auditServe(s, http.MethodPost, auditPath, admin, limitTestRemote)
	}
	if *hits != n {
		t.Fatalf("chain hits=%d, want %d", *hits, n)
	}
	singles, summaries, _ := blockedLineCounts(t, buf.String())
	if summaries != 0 {
		t.Fatalf("gated route wrote %d summary lines, want 0", summaries)
	}
	var allowed int
	for _, l := range auditLines(t, buf.String()) {
		if l["outcome"] == adminAuditOutcomeAllowed {
			allowed++
		}
	}
	if allowed != n || singles != 0 {
		t.Fatalf("gated lines: allowed=%d denied_blocked=%d, want %d and 0", allowed, singles, n)
	}
}
