package server

import (
	"sync"
	"time"
)

// Rate limit for the denied_blocked audit lines (auditChainBlocked). Blocked and
// /internal/* attempts are unauthenticated and cheap to send, so without a limit one
// client can write audit lines at the rate it can send requests. The limit applies only
// to these lines. Gated admin writes (auditChainAdminWrite) are never limited.
//
// Each route has its own token bucket. Every line written for the route, including a
// summary line, takes one token. A request that finds no token is counted, not logged.
// When the suppressed run is at least blockedAuditSummaryAfter old, the next request that
// finds the tokens for it writes one summary line with the count. There is no goroutine.
// A summary of a run that nothing follows is written by the next blocked request to that
// route, not on a timer.
const (
	// blockedAuditRatePerSecond is the sustained number of lines per route per second.
	blockedAuditRatePerSecond = 5
	// blockedAuditBurst is the most lines a route can write at once.
	blockedAuditBurst = 20
	// blockedAuditSummaryAfter is how long a suppressed run lasts before it is summarised.
	blockedAuditSummaryAfter = time.Second
)

type blockedAuditBucket struct {
	tokens          float64
	last            time.Time
	suppressed      uint64
	suppressedSince time.Time
}

// blockedAuditSummary is the count of attempts suppressed on one route since since, to be
// written at now.
type blockedAuditSummary struct {
	count uint64
	since time.Time
	now   time.Time
}

// blockedAuditLimiter holds one bucket per audited route name. The keys are the names
// chainBlockedRouteName returns: the chainBlockedPaths entries, the fixed /internal/*
// name and the empty marker. The raw request path and the client address are never keys,
// so the map is bounded by the route table however many requests arrive.
type blockedAuditLimiter struct {
	mu      sync.Mutex
	now     func() time.Time
	buckets map[string]*blockedAuditBucket
}

func newBlockedAuditLimiter(now func() time.Time) *blockedAuditLimiter {
	return &blockedAuditLimiter{now: now, buckets: make(map[string]*blockedAuditBucket)}
}

// admit decides one denied_blocked attempt on route. It reports whether the attempt's own
// line is written. It also returns a summary to write first when a suppressed run is due
// and the tokens for it are available. Summary and line together take two tokens.
func (l *blockedAuditLimiter) admit(route string) (bool, *blockedAuditSummary) {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now()
	b, ok := l.buckets[route]
	if !ok {
		b = &blockedAuditBucket{tokens: blockedAuditBurst, last: now}
		l.buckets[route] = b
	}
	if elapsed := now.Sub(b.last); elapsed > 0 {
		b.tokens += elapsed.Seconds() * blockedAuditRatePerSecond
		if b.tokens > blockedAuditBurst {
			b.tokens = blockedAuditBurst
		}
		b.last = now
	}

	due := b.suppressed > 0 && now.Sub(b.suppressedSince) >= blockedAuditSummaryAfter
	need := 1.0
	if due {
		need = 2
	}
	if b.tokens < need {
		if b.suppressed == 0 {
			b.suppressedSince = now
		}
		b.suppressed++
		return false, nil
	}

	b.tokens -= need
	var sum *blockedAuditSummary
	if due {
		sum = &blockedAuditSummary{count: b.suppressed, since: b.suppressedSince, now: now}
		b.suppressed = 0
	}
	return true, sum
}
