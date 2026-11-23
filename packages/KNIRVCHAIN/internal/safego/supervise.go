package safego

import (
	"context"
	"fmt"
	"runtime/debug"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	agentlog "KNIRVCHAIN/internal/log"
)

// Supervision defaults: restart after 1s, 2s, 4s ... capped at 60s, and give up
// after 5 restarts inside a 10 minute window.
const (
	defaultMinBackoff    = time.Second
	defaultMaxBackoff    = time.Minute
	defaultMaxRestarts   = 5
	defaultRestartWindow = 10 * time.Minute
)

// SuperviseOpts configures Supervise. Zero fields take the defaults above.
// Now and After are the clock; tests inject fakes to check the backoff schedule.
type SuperviseOpts struct {
	// Ctx stops supervision: no restart starts after it is cancelled, and a
	// cancel during a backoff wait returns at once.
	Ctx         context.Context
	MinBackoff  time.Duration
	MaxBackoff  time.Duration
	MaxRestarts int
	Window      time.Duration
	Now         func() time.Time
	After       func(time.Duration) <-chan time.Time
}

func (o SuperviseOpts) withDefaults() SuperviseOpts {
	if o.Ctx == nil {
		o.Ctx = context.Background()
	}
	if o.MinBackoff <= 0 {
		o.MinBackoff = defaultMinBackoff
	}
	if o.MaxBackoff <= 0 {
		o.MaxBackoff = defaultMaxBackoff
	}
	if o.MaxRestarts <= 0 {
		o.MaxRestarts = defaultMaxRestarts
	}
	if o.Window <= 0 {
		o.Window = defaultRestartWindow
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.After == nil {
		o.After = time.After
	}
	return o
}

// Process-wide degraded state. Set once a supervised loop uses up its restart
// budget; the node keeps serving, but the health endpoint reports it.
var (
	degraded  atomic.Bool
	deadMu    sync.Mutex
	deadLoops = map[string]struct{}{}
)

// Degraded reports whether any supervised loop has given up.
func Degraded() bool {
	return degraded.Load()
}

// DeadLoops returns the sorted names of loops that gave up after exhausting
// their restart budget. It is empty when nothing is degraded.
func DeadLoops() []string {
	deadMu.Lock()
	defer deadMu.Unlock()
	out := make([]string, 0, len(deadLoops))
	for name := range deadLoops {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func markDead(name string) {
	deadMu.Lock()
	deadLoops[name] = struct{}{}
	deadMu.Unlock()
	degraded.Store(true)
}

// SuperviseGo runs Supervise in a new goroutine.
func SuperviseGo(name string, fn func(), opts SuperviseOpts) {
	go Supervise(name, fn, opts)
}

// Supervise runs fn and keeps a long-lived loop alive across panics.
//
// If fn returns normally, Supervise returns: the loop is done and is not
// restarted. If fn panics, the panic is logged and fn runs again after a
// backoff that doubles from MinBackoff up to MaxBackoff. Once MaxRestarts
// restarts have happened inside Window, the next panic marks the loop dead and
// sets the process-wide degraded flag, and Supervise returns. Cancelling Ctx
// stops supervision at once, even during a backoff wait.
//
// fn must be safe to call again after a panic: it must not depend on state
// that the panic left half-written.
//
// Supervise blocks. Use SuperviseGo to run it in the background.
func Supervise(name string, fn func(), opts SuperviseOpts) {
	o := opts.withDefaults()
	backoff := o.MinBackoff
	var restarts []time.Time
	for {
		if o.Ctx.Err() != nil {
			return
		}
		if !runOnce(name, fn) {
			return // normal return: the loop finished on its own
		}
		now := o.Now()
		kept := restarts[:0]
		for _, t := range restarts {
			if now.Sub(t) < o.Window {
				kept = append(kept, t)
			}
		}
		restarts = kept
		if len(restarts) >= o.MaxRestarts {
			markDead(name)
			agentlog.LogError(fmt.Sprintf(
				"Loop %q gave up after %d restarts in %s; node marked degraded",
				name, len(restarts), o.Window), nil)
			return
		}
		restarts = append(restarts, now)
		agentlog.LogError(fmt.Sprintf(
			"Loop %q restarting in %s (restart %d of %d per %s)",
			name, backoff, len(restarts), o.MaxRestarts, o.Window), nil)
		select {
		case <-o.Ctx.Done():
			return
		case <-o.After(backoff):
		}
		backoff *= 2
		if backoff > o.MaxBackoff {
			backoff = o.MaxBackoff
		}
	}
}

// runOnce calls fn and reports whether it panicked. The panic is logged and not
// re-raised.
func runOnce(name string, fn func()) (panicked bool) {
	defer func() {
		r := recover()
		if r == nil {
			return
		}
		panicked = true
		logPanic(name, r, debug.Stack())
	}()
	fn()
	return false
}
