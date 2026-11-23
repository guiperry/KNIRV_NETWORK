package inferencer

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	models "github.com/guiperry/knirv-sdk-go/models"
)

// transportDown is what the SDK returns when HEART cannot be reached: a *url.Error
// from the HTTP client, wrapped by postJSON.
func transportDown() error {
	return &url.Error{Op: "Post", URL: "http://heart.invalid/models/heart/generate", Err: errors.New("connection refused")}
}

// assertHeartDown checks the chain stopped at HEART: ErrHeartDown (and ErrNoRoute for
// existing callers), no llama or external call, and the Trace says why.
func assertHeartDown(t *testing.T, err error, reason string, tr Trace, llama, ext *fakeModel) {
	t.Helper()
	if !errors.Is(err, ErrHeartDown) {
		t.Fatalf("want ErrHeartDown, got %v", err)
	}
	if !errors.Is(err, ErrNoRoute) {
		t.Fatalf("ErrHeartDown must also wrap ErrNoRoute, got %v", err)
	}
	if llama != nil && llama.Calls() != 0 {
		t.Fatal("no llama call may be made when HEART is down")
	}
	if ext != nil && ext.Calls() != 0 {
		t.Fatal("no external call may be made when HEART is down")
	}
	if tr.Chosen != "" {
		t.Fatalf("nothing may be chosen, got %q", tr.Chosen)
	}
	if !strings.HasPrefix(tr.Error, "heart down:") || !strings.Contains(tr.Error, reason) {
		t.Fatalf("trace reason: want %q in %q", reason, tr.Error)
	}
}

// assertCallerGone checks a caller that gave up (cancelled, or its budget ran out): the
// error wraps the caller's context error (want) and ErrNoRoute, it is never ErrHeartDown,
// and the trace records the caller leaving rather than HEART being down.
func assertCallerGone(t *testing.T, err, want error, tr Trace) {
	t.Helper()
	if errors.Is(err, ErrHeartDown) {
		t.Fatalf("a caller that gave up must not be ErrHeartDown: %v", err)
	}
	if !errors.Is(err, want) {
		t.Fatalf("want %v in the error chain, got %v", want, err)
	}
	if !errors.Is(err, ErrNoRoute) {
		t.Fatalf("a caller that gave up must also wrap ErrNoRoute, got %v", err)
	}
	if strings.HasPrefix(tr.Error, "heart down:") || !strings.Contains(tr.Error, "caller cancelled") {
		t.Fatalf("trace must record the caller leaving, not HEART down: %q", tr.Error)
	}
}

func TestHeartNotReadyErrorFromDoIsHeartDown(t *testing.T) {
	heart := up("heart")
	heart.do = func(Task) (Result, error) { return Result{}, models.ErrNotReady }
	llama, e := up("llama"), ext()
	h := NewHarness([]HarnessModel{heart, llama, e})
	_, tr, err := h.Do(context.Background(), Task{Kind: KindGenerate, Input: "p"})
	assertHeartDown(t, err, "model not ready", tr, llama, e)
	if len(tr.Fallbacks) != 1 || tr.Fallbacks[0].From != "heart" {
		t.Fatalf("the HEART hop must be recorded: %+v", tr.Fallbacks)
	}
}

func TestHeartTransportErrorIsHeartDown(t *testing.T) {
	heart := up("heart")
	heart.do = func(Task) (Result, error) { return Result{}, transportDown() }
	llama, e := up("llama"), ext()
	h := NewHarness([]HarnessModel{heart, llama, e})
	_, tr, err := h.Do(context.Background(), Task{Kind: KindAnalyze, Input: "p"})
	assertHeartDown(t, err, "connection refused", tr, llama, e)
	if len(tr.Fallbacks) != 1 || !strings.Contains(tr.Fallbacks[0].Error, "connection refused") {
		t.Fatalf("the transport failure must be recorded on the HEART hop: %+v", tr.Fallbacks)
	}
}

// A HEART failure that is not "down" (its own error text, an HTTP error) keeps the
// normal fallthrough to llama; only transport and not-ready errors stop the chain.
func TestHeartOtherErrorsStillFallThrough(t *testing.T) {
	for _, bad := range []error{errors.New("heart: decision core failed"), errors.New("models: HTTP 500: boom")} {
		heart := up("heart")
		heart.do = func(Task) (Result, error) { return Result{}, bad }
		llama := up("llama")
		h := NewHarness([]HarnessModel{heart, llama})
		res, tr, err := h.Do(context.Background(), Task{Kind: KindGenerate, Input: "p"})
		if err != nil || res.Text != "llama answer" || tr.Chosen != "llama" {
			t.Fatalf("%v: want llama answer, got res %+v tr %+v err %v", bad, res, tr, err)
		}
		if errors.Is(err, ErrHeartDown) {
			t.Fatal("must not be ErrHeartDown")
		}
	}
}

// A caller whose own context is done is not a HEART fault: the transport error from
// HEART is the caller's cancellation, so the error wraps context.Canceled.
func TestHeartDownNeedsLiveCallerContext(t *testing.T) {
	heart := up("heart")
	heart.do = func(Task) (Result, error) { return Result{}, transportDown() }
	h := NewHarness([]HarnessModel{heart, up("llama")})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, tr, err := h.Do(ctx, Task{Kind: KindGenerate, Input: "p"})
	assertCallerGone(t, err, context.Canceled, tr)
}

// N1 (Q170): a readiness probe that says not ready in step 1 is HEART down, for analyze
// and generate, with the probe reason in the trace and no llama or external call.
func TestHeartReadinessProbeNotReadyIsHeartDown(t *testing.T) {
	for _, k := range []Kind{KindAnalyze, KindGenerate} {
		heart := up("heart")
		heart.ready = Readiness{Detail: "idle (0% trained)"}
		llama, e := up("llama"), ext()
		h := NewHarness([]HarnessModel{heart, llama, e})
		_, tr, err := h.Do(context.Background(), Task{Kind: k, Input: "p"})
		assertHeartDown(t, err, "not ready: idle (0% trained)", tr, llama, e)
		if heart.Calls() != 0 || len(tr.Fallbacks) != 0 {
			t.Fatalf("%s: a probe failure is not a hop: heart calls %d fallbacks %+v", k, heart.Calls(), tr.Fallbacks)
		}
	}
}

// N2 (Q170): an open HEART circuit is HEART down with the reason "heart circuit open",
// not a silent skip. llama, which answered before the circuit opened, is not called again.
func TestHeartOpenCircuitIsHeartDown(t *testing.T) {
	heart := up("heart")
	heart.do = func(Task) (Result, error) { return Result{}, errors.New("heart: boom") }
	llama, e := up("llama"), ext()
	h := NewHarness([]HarnessModel{heart, llama, e}, WithBreaker(func() *Breaker { return NewBreaker(1, time.Minute) }))
	ctx := context.Background()
	// First call: HEART fails (not down), so llama answers and the breaker opens.
	if res, tr, err := h.Do(ctx, Task{Kind: KindGenerate, Input: "p"}); err != nil || res.Text != "llama answer" || tr.Chosen != "llama" {
		t.Fatalf("first call: res %+v tr %+v err %v", res, tr, err)
	}
	llamaCalls := llama.Calls()
	_, tr, err := h.Do(ctx, Task{Kind: KindGenerate, Input: "p"})
	assertHeartDown(t, err, "heart circuit open", tr, nil, e)
	if llama.Calls() != llamaCalls || heart.Calls() != 1 {
		t.Fatalf("open circuit: llama calls %d->%d, heart calls %d (want 1)", llamaCalls, llama.Calls(), heart.Calls())
	}
}

// Step 3 (the breaker opens between the check and the hop): same outcome, no later hop.
func TestHeartCircuitOpensMidChainIsHeartDown(t *testing.T) {
	heart := up("heart")
	llama, e := up("llama"), ext()
	var h *Harness
	llama.do = func(Task) (Result, error) {
		h.breakers["heart"].Failure() // threshold 1: HEART's circuit opens while llama runs
		return Result{}, errors.New("llama: boom")
	}
	h = NewHarness([]HarnessModel{llama, heart, e}, WithBreaker(func() *Breaker { return NewBreaker(1, time.Minute) }),
		WithRoutes(map[Kind][]string{KindGenerate: {"llama", "heart", "external"}}))
	_, tr, err := h.Do(context.Background(), Task{Kind: KindGenerate, Input: "p"})
	assertHeartDown(t, err, "heart circuit open", tr, nil, e)
	if heart.Calls() != 0 || llama.Calls() != 1 {
		t.Fatalf("heart calls %d (want 0), llama calls %d (want 1)", heart.Calls(), llama.Calls())
	}
}

// Routes without heart are unchanged: a not-ready HEART that is not in the route is
// never probed and the chain answers as before.
func TestRoutesWithoutHeartAreUnchanged(t *testing.T) {
	heart := up("heart")
	heart.ready = Readiness{Detail: "idle (0% trained)"}
	llama := up("llama")
	h := NewHarness([]HarnessModel{heart, llama}, WithRoutes(map[Kind][]string{KindGenerate: {"llama"}}))
	res, tr, err := h.Do(context.Background(), Task{Kind: KindGenerate, Input: "p"})
	if err != nil || res.Text != "llama answer" || tr.Chosen != "llama" || heart.Calls() != 0 {
		t.Fatalf("route without heart: res %+v tr %+v err %v", res, tr, err)
	}
}

// A cancelled caller is never reported as HEART down. With HEART's circuit open, the
// step-1 check ends the call with the caller's context error and no model runs.
func TestHeartOpenCircuitCancelledCallerIsNotHeartDown(t *testing.T) {
	heart := up("heart")
	llama, e := up("llama"), ext()
	h := NewHarness([]HarnessModel{heart, llama, e}, WithBreaker(func() *Breaker { return NewBreaker(1, time.Minute) }))
	h.breakers["heart"].Failure() // threshold 1: HEART's circuit is open
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, tr, err := h.Do(ctx, Task{Kind: KindGenerate, Input: "p"})
	assertCallerGone(t, err, context.Canceled, tr)
	if heart.Calls() != 0 || llama.Calls() != 0 || e.Calls() != 0 {
		t.Fatalf("no model may run for a cancelled caller: heart %d llama %d external %d", heart.Calls(), llama.Calls(), e.Calls())
	}
}

// A cancelled caller with HEART not ready: not HEART down, no HEART hop, no model call,
// and the caller's context error comes back.
func TestHeartNotReadyCancelledCallerIsNotHeartDown(t *testing.T) {
	heart := up("heart")
	heart.ready = Readiness{Detail: "idle (0% trained)"}
	llama, e := up("llama"), ext()
	h := NewHarness([]HarnessModel{heart, llama, e})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, tr, err := h.Do(ctx, Task{Kind: KindAnalyze, Input: "p"})
	assertCallerGone(t, err, context.Canceled, tr)
	if heart.Calls() != 0 || llama.Calls() != 0 || e.Calls() != 0 {
		t.Fatalf("no model may run for a cancelled caller: heart %d llama %d external %d", heart.Calls(), llama.Calls(), e.Calls())
	}
}

// cancelAfterProbe is the decision core: while the chain is between the readiness probe
// and the hops, it takes HEART's half-open probe (so HEART's Acquire is refused at hop
// time) and cancels the caller's context. It recommends HEART.
type cancelAfterProbe struct {
	h      *Harness
	cancel context.CancelFunc
}

func (c *cancelAfterProbe) Choose(context.Context, Task, []string) (Choice, error) {
	c.h.breakers["heart"].Acquire()
	c.cancel()
	return Choice{Model: "heart", Confidence: 1}, nil
}

// Step 3: HEART's Acquire is refused and the caller is gone. The refusal is not HEART
// down, the error wraps context.Canceled, and no later hop runs.
func TestHeartAcquireRefusedCancelledCallerIsNotHeartDown(t *testing.T) {
	heart := up("heart")
	llama := up("llama")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := &cancelAfterProbe{cancel: cancel}
	h := NewHarness([]HarnessModel{heart, llama},
		WithBreaker(func() *Breaker { return NewBreaker(1, 0) }),
		WithChooser(ch, 0))
	ch.h = h
	h.breakers["heart"].Failure() // open; cooldown 0 so Allow() is true at step 1
	_, tr, err := h.Do(ctx, Task{Kind: KindGenerate, Input: "p"})
	assertCallerGone(t, err, context.Canceled, tr)
	if heart.Calls() != 0 || llama.Calls() != 0 {
		t.Fatalf("no hop may run after the caller is gone: heart %d llama %d", heart.Calls(), llama.Calls())
	}
}

// The caller gives up while the HEART request is in flight: the transport error that
// comes back is the caller's cancellation, not HEART down. The chain stops there (no
// llama call after the caller is gone), and the trace keeps the last hop's error.
func TestHeartDownCancelledMidHopIsNotHeartDown(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	heart := up("heart")
	heart.do = func(Task) (Result, error) { cancel(); return Result{}, transportDown() }
	llama := up("llama")
	h := NewHarness([]HarnessModel{heart, llama})
	_, tr, err := h.Do(ctx, Task{Kind: KindGenerate, Input: "p"})
	assertCallerGone(t, err, context.Canceled, tr)
	if !strings.Contains(tr.Error, "connection refused") {
		t.Fatalf("trace must keep the last hop's error next to the cancellation: %q", tr.Error)
	}
	if llama.Calls() != 0 {
		t.Fatalf("llama must not run once the caller is gone: calls %d", llama.Calls())
	}
}

// The caller's budget runs out while the HEART request is in flight: the error wraps
// context.DeadlineExceeded (not Canceled), is not ErrHeartDown, and llama does not run.
func TestHeartDownBudgetTimeoutMidHopIsNotHeartDown(t *testing.T) {
	heart := up("heart")
	heart.do = func(Task) (Result, error) {
		time.Sleep(60 * time.Millisecond) // well past the 10ms budget below
		return Result{}, transportDown()
	}
	llama := up("llama")
	h := NewHarness([]HarnessModel{heart, llama})
	_, tr, err := h.Do(context.Background(), Task{Kind: KindGenerate, Input: "p", Constraints: Constraints{Budget: 10 * time.Millisecond}})
	assertCallerGone(t, err, context.DeadlineExceeded, tr)
	if errors.Is(err, context.Canceled) {
		t.Fatalf("a budget timeout is DeadlineExceeded, not Canceled: %v", err)
	}
	if llama.Calls() != 0 {
		t.Fatalf("llama must not run once the budget is spent: calls %d", llama.Calls())
	}
}
