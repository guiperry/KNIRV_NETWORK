package models

import (
	"errors"
	"time"
)

// retryGate spaces out retries of a failed attempt. The first retry waits base, each
// further consecutive failure doubles the wait, and the wait never exceeds max. A
// success resets it. It is not safe for concurrent use: the caller holds its own lock.
type retryGate struct {
	base, max time.Duration
	fails     int
	next      time.Time
}

func newRetryGate(base, max time.Duration) retryGate {
	return retryGate{base: base, max: max}
}

// allow reports whether an attempt may start at now. Before any failure, it always may.
func (g *retryGate) allow(now time.Time) bool {
	return g.fails == 0 || !now.Before(g.next)
}

// failed records a failed attempt made at now and schedules the next one.
func (g *retryGate) failed(now time.Time) {
	g.fails++
	d := g.base
	for i := 1; i < g.fails && d < g.max; i++ {
		d *= 2
	}
	if d > g.max {
		d = g.max
	}
	g.next = now.Add(d)
}

// reset records a success: the next attempt may start at once.
func (g *retryGate) reset() {
	g.fails = 0
	g.next = time.Time{}
}

// Backoff bounds for the evidence index and the live retriever. A failure is retried after a
// short wait and the wait stops growing at the cap, so a repaired directory or a recovered
// network is picked up without a restart and without a retry on every request.
const (
	openRetryBase = 2 * time.Second
	openRetryMax  = time.Minute
	liveRetryBase = 5 * time.Second
	liveRetryMax  = 5 * time.Minute
)

// errBuildNoResult is a live build that returned neither a retriever nor an error.
var errBuildNoResult = errors.New("live build returned no retriever")

// buildResult treats a build that returns no value and no error as a failure. Without
// this the nil would be cached as success, and every request would rebuild.
func buildResult[T any](v *T, err error) (*T, error) {
	if err == nil && v == nil {
		return nil, errBuildNoResult
	}
	return v, err
}
