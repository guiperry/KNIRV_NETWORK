package server

import (
	"net/http"
	"testing"
	"time"
)

// Sub-second refill for the denied_blocked limit. The clock is the injected fake clock
// (newFakeAuditClock), so there is no wall-clock or time.Sleep dependency.
//
// The steps are 100 ms, not whole seconds. A refill that floors the elapsed time to whole
// seconds (for example float64(int(elapsed.Seconds())) * rate) under-refills here: it
// grants no tokens for any 100 ms step, so the route stays at the burst. Whole-second
// clock steps in the other tests cannot tell the two apart.
//
// Bound by arithmetic: 100 steps of 100 ms with 100 attempts each. The first step starts with
// the burst (20). Advances total 99 * 100 ms = 9.9 s before the last request, so the refill is
// 5 * 9.9 = 49.5 tokens. The total is 20 + 49.5 = 69.5 tokens. Every written line, a summary
// included, costs one token, so at most 69 lines. The 69 pinned below is the simulated value,
// not a value the arithmetic alone gives: the fake-clock run writes exactly 69 because 0.5
// token is still unspent at the end. A burst of 19 writes 68.
//
// Second route: 100 more attempts on the first route at the same instant drain its bucket.
// A different route must still get its own bucket, so its first attempt is logged. If all
// routes shared one bucket, that attempt would be suppressed. This kills a route-key collapse.
func TestBlockedAuditLimit_SubSecondRefill(t *testing.T) {
	clk := newFakeAuditClock()
	logger, buf := newAuditLogger()
	h := auditChainBlockedLimited(logger, newBlockedAuditLimiter(clk.now))
	const path = "/test/faucet"
	for s := 0; s < 100; s++ {
		for i := 0; i < 100; i++ {
			serveBlockedLimited(h, http.MethodPost, path)
		}
		clk.advance(100 * time.Millisecond)
	}
	singles, summaries, _ := blockedLineCounts(t, buf.String())
	lines := singles + summaries
	if lines != 69 {
		t.Fatalf("sub-second refill: lines=%d over 9.9 s of 100 ms steps, want exactly 69", lines)
	}
	for i := 0; i < 100; i++ {
		serveBlockedLimited(h, http.MethodPost, path)
	}
	serveBlockedLimited(h, http.MethodPost, "/api/chain/add_reflection")
	var second int
	for _, l := range auditLines(t, buf.String()) {
		if l["route"] == "/add_reflection" && l["outcome"] == adminAuditOutcomeDeniedBlocked {
			second++
		}
	}
	if second != 1 {
		t.Fatalf("second route lines=%d, want 1 (its own bucket, not the drained one)", second)
	}
}
