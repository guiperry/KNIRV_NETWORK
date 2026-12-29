package inferencer

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"sync"
	"time"

	models "github.com/guiperry/knirv-sdk-go/models"
)

// The hierarchical reasoning harness: one entry point (Harness.Do) over every model
// KNIRV runs. A deterministic routing table is the authority; the chooser may only
// choose among the models the table already allows. Every call returns a Trace saying
// what was considered, what ran, what failed and why, so nothing is silently substituted.

// Kind is what a task needs done, not which model does it.
type Kind string

const (
	KindDecide         Kind = "decide"          // closed-set supervision advice          -> HEART
	KindAnalyze        Kind = "analyze"         // read and reason over text               -> HEART, llama, external
	KindGenerate       Kind = "generate"        // produce text                            -> HEART, llama, external
	KindValidate       Kind = "validate"        // check a prediction against domain rules -> HASHER
	KindServerTask     Kind = "server_task"     // operational prompts, dream passes       -> hands, then llama (base)
	KindExecuteSkill   Kind = "execute_skill"   // run a skill's ULoRA on llama            -> llama + adapter
	KindPlan           Kind = "plan"            // multi-step planning                     -> external orchestrator
	KindVerify         Kind = "verify"          // check claims against evidence           -> HASHER
	KindVision         Kind = "vision"          // vision / multimodal (VLM)               -> HEAD
	KindMirrorGenerate Kind = "mirror_generate" // HEAD + HEART candidates, arbitrated   -> HEAD (coordinates)
	// KindResource is a Broker call to a network resource (§6.1). It is not a model: the
	// table entry is "broker", which is never registered as a HarnessModel, so a resource
	// task fails closed with ErrNoRoute until a Broker is wired in by a later card. The
	// grant, Proctor and ticket steps are not part of this table.
	KindResource Kind = "resource" // resolve knirv:// pointer, grant, ticket call -> broker (not a model)
)

// SkillRef names the compiled bundle an ExecuteSkill task runs.
type SkillRef struct {
	BundleID    string
	ContentHash string // optional; ULoRA refuses a bundle whose hash differs
}

// Constraints are checked BEFORE routing: a model that violates them is never a
// candidate, so a request that must stay on the box cannot reach an external provider.
type Constraints struct {
	Budget    time.Duration // latency budget for the whole call (0 = caller's context only)
	LocalOnly bool          // must not leave this machine
	// NoFlash keeps a Verify task off live web lookup (privacy): its mode is forced to
	// the index, and an answer that says live lookup ran is refused. LocalOnly implies it.
	NoFlash bool
	NoSpend bool // must not use a paid model
	// Pin restricts the task to one named model: an operator override ("force internal").
	// It narrows the routing table's chain; it cannot add a model the table does not list.
	Pin string
}

// Task is one unit of work. Input is typed per kind (see each model's Do).
type Task struct {
	Kind        Kind
	Input       any
	Skill       *SkillRef
	Constraints Constraints
}

// Readiness is a model's answer to "can you take work now?".
type Readiness struct {
	Ready   bool
	Version string
	Detail  string
}

// ModelInfo is what routing constraints need to know about a model.
type ModelInfo struct {
	External bool // data leaves this machine
	Paid     bool // each call costs money
}

// Result is a model's answer. Text is set for text-producing kinds, Value carries the
// typed payload for the others (e.g. models.SupervisorAdvice for Decide).
type Result struct {
	Text    string
	Value   any
	Model   string
	Version string
	// Adapter is the ULoRA adapter that actually ran ("" when none did).
	Adapter string
	// Notes are facts the caller must not lose, e.g. that a skill did not run.
	Notes []string
	// Degraded is true when the result is NOT what was asked for (a skill task answered
	// by the base model). The caller decides whether that is acceptable.
	Degraded bool
	// Verify, for a Verify task, is what the Trace records about the verification.
	Verify *VerifyTrace
}

// HarnessModel is one thing the harness can route to.
type HarnessModel interface {
	Name() string
	Info() ModelInfo
	Ready(ctx context.Context) Readiness
	Do(ctx context.Context, t Task) (Result, error)
}

// Chooser is an advisory selector (the decision core). It must answer from the
// eligible set it is given; the harness re-checks that and ignores anything else.
type Chooser interface {
	Choose(ctx context.Context, t Task, eligible []string) (Choice, error)
}

// Choice is a Chooser's recommendation.
type Choice struct {
	Model      string
	Confidence float32
	Abstain    bool
	Reason     string
	Version    string
}

// ErrNoRoute means no model could take the task: every candidate was excluded by a
// constraint, not ready, or failed. The Trace says which.
var ErrNoRoute = errors.New("no model available for task")

// ErrHeartDown means HEART could not take the task: it is not ready, its circuit is
// open, or the request never reached it (a transport error). The whole chain stops
// there. The harness does not fall back to llama or an external model, and the Trace
// records the reason. ErrHeartDown also wraps ErrNoRoute, so errors.Is(err, ErrNoRoute)
// still holds for existing callers.
var ErrHeartDown = errors.New("HEART is down")

// heartName is HEART's routing name.
const heartName = "heart"

// heartDown reports whether a failed HEART hop means HEART is down: the request never
// reached it (a transport error) or HEART is not ready. Other HEART failures (an HTTP
// error, a malformed response, HEART's own error text) keep the chain's normal fallthrough.
// If the caller's context is done, the failure is the caller's, not HEART's.
func heartDown(ctx context.Context, err error) bool {
	if err == nil || ctx.Err() != nil {
		return false
	}
	if errors.Is(err, models.ErrNotReady) {
		return true
	}
	var ue *url.Error
	return errors.As(err, &ue)
}

// Harness routes tasks over registered models.
type Harness struct {
	mu       sync.RWMutex
	models   map[string]HarnessModel
	routes   map[Kind][]string
	chooser  Chooser
	minConf  float32
	breakers map[string]*Breaker
	traces   *TraceLog
	store    *TraceStore
	stats    map[string]*modelStats
	newBreak func() *Breaker
	// mirrorMu guards mirrorCounts, the mirrored-generation arbitration counters.
	mirrorMu     sync.Mutex
	mirrorCounts MirrorCounters
}

// DefaultRoutes is the authoritative routing table: for each kind, the models in the
// order they are tried. Changing it is a code change on purpose.
func DefaultRoutes() map[Kind][]string {
	return map[Kind][]string{
		KindDecide:         {"heart"},
		KindAnalyze:        {"heart", "llama", "external"},
		KindGenerate:       {"heart", "llama", "external"},
		KindValidate:       {"hasher"},
		KindVerify:         {"hasher"},
		KindServerTask:     {"hands", "llama"},
		KindExecuteSkill:   {"llama"},
		KindPlan:           {"external"},
		KindVision:         {"head"},
		KindMirrorGenerate: {"head"},
		KindResource:       {"broker"},
	}
}

// UserFacingRoutes is DefaultRoutes for a deployment where Generate/Analyze answer a
// person (the backend's chat): llama is the small embedded "server tasks" model and is
// not a substitute for the provider chain there, so it is left out of those chains. It
// still serves ServerTask and ExecuteSkill.
func UserFacingRoutes() map[Kind][]string {
	r := DefaultRoutes()
	r[KindAnalyze] = []string{"heart", "external"}
	r[KindGenerate] = []string{"heart", "external"}
	return r
}

// ambiguousKinds are the kinds with more than one sensible eligible model, where
// the chooser is consulted. The rest have a single answer and need no recommendation.
var ambiguousKinds = map[Kind]bool{KindAnalyze: true, KindGenerate: true}

// HarnessOption configures NewHarness.
type HarnessOption func(*Harness)

// WithRoutes replaces the routing table (tests, or a deployment without llama).
func WithRoutes(r map[Kind][]string) HarnessOption { return func(h *Harness) { h.routes = r } }

// WithChooser sets the advisory selector; minConfidence is the floor below which its
// recommendation is ignored.
func WithChooser(c Chooser, minConfidence float32) HarnessOption {
	return func(h *Harness) { h.chooser, h.minConf = c, minConfidence }
}

// WithBreaker sets how breakers are made (tests inject a fast clock).
func WithBreaker(f func() *Breaker) HarnessOption { return func(h *Harness) { h.newBreak = f } }

// WithTraceStore persists every trace to s (append-only JSONL, rotated) and refills the
// in-memory ring from it at start, so routing history survives a restart. Persistence is
// best effort: a failed write is counted and never fails a call.
func WithTraceStore(s *TraceStore) HarnessOption { return func(h *Harness) { h.store = s } }

// WithTraceCapacity sets how many traces the ring buffer keeps.
func WithTraceCapacity(n int) HarnessOption { return func(h *Harness) { h.traces = NewTraceLog(n) } }

// NewHarness builds a harness over the given models.
func NewHarness(models []HarnessModel, opts ...HarnessOption) *Harness {
	h := &Harness{
		models:   map[string]HarnessModel{},
		routes:   DefaultRoutes(),
		minConf:  0.6,
		breakers: map[string]*Breaker{},
		traces:   NewTraceLog(256),
		stats:    map[string]*modelStats{},
		newBreak: func() *Breaker { return NewBreaker(3, 30*time.Second) },
	}
	for _, o := range opts {
		o(h)
	}
	if h.store != nil {
		recent, _ := h.store.Read(h.traces.Cap())
		for i := len(recent) - 1; i >= 0; i-- { // oldest first, so the ring ends newest
			h.traces.Add(recent[i])
		}
	}
	for _, m := range models {
		h.models[m.Name()] = m
		h.breakers[m.Name()] = h.newBreak()
		h.stats[m.Name()] = &modelStats{}
	}
	// Warm the SDK Rust-core WASM once at startup (outside any per-request latency budget).
	// The first SDK core call loads the digest-pinned module (~6s cold); Verify runs that
	// contract check unbounded before the daemon POST, so deferring it to the first Verify
	// would blow a caller's budget (pi_3_5_budget). EnsureVerifyCoreWarmed is a no-op after
	// the first call.
	EnsureVerifyCoreWarmed()
	return h
}

// Model returns a registered model by name.
func (h *Harness) Model(name string) (HarnessModel, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	m, ok := h.models[name]
	return m, ok
}

// Do routes and runs one task. The Trace is returned even on error.
func (h *Harness) Do(ctx context.Context, t Task) (Result, Trace, error) {
	start := time.Now()
	if t.Constraints.Budget > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, t.Constraints.Budget)
		defer cancel()
	}
	tr := Trace{ID: newTraceID(), Time: start.UTC(), Kind: t.Kind, LocalOnly: t.Constraints.LocalOnly, NoSpend: t.Constraints.NoSpend, NoFlash: t.Constraints.NoFlash}
	if t.Skill != nil {
		tr.Skill = t.Skill.BundleID
	}

	chain, ok := h.routes[t.Kind]
	if !ok {
		tr.Error = fmt.Sprintf("no route for kind %q", t.Kind)
		return h.finish(Result{}, tr, start, fmt.Errorf("%w: %s", ErrNoRoute, tr.Error))
	}

	// 1. Constraints, then readiness and breaker state, in the table's order.
	var eligible []string
	for _, name := range chain {
		c := Candidate{Model: name}
		m, registered := h.Model(name)
		switch {
		case !registered:
			c.Excluded = "not registered"
		case t.Constraints.Pin != "" && name != t.Constraints.Pin:
			c.Excluded = "constraint: pinned to " + t.Constraints.Pin
		case t.Constraints.LocalOnly && m.Info().External:
			c.Excluded = "constraint: must stay local"
		case t.Constraints.NoSpend && m.Info().Paid:
			c.Excluded = "constraint: no spend"
		case !h.breakers[name].Allow():
			c.Excluded = "circuit open"
			// An open HEART circuit is HEART down, unless the caller gave up.
			if name == heartName && ctx.Err() == nil {
				tr.Candidates = append(tr.Candidates, c)
				return h.heartDownFail(tr, start, "heart circuit open")
			}
		default:
			rd := m.Ready(ctx)
			c.Version = rd.Version
			if !rd.Ready {
				c.Excluded = "not ready"
				if rd.Detail != "" {
					c.Excluded += ": " + rd.Detail
				}
				// A HEART that is not ready is HEART down, unless the caller gave up.
				if name == heartName && ctx.Err() == nil {
					tr.Candidates = append(tr.Candidates, c)
					return h.heartDownFail(tr, start, c.Excluded)
				}
			} else {
				eligible = append(eligible, name)
			}
		}
		tr.Candidates = append(tr.Candidates, c)
	}
	// The caller gave up: no model is called for it. The error carries the caller's
	// context error (Canceled or DeadlineExceeded) and ErrNoRoute; it is never ErrHeartDown.
	if err := ctx.Err(); err != nil {
		tr.Error = "caller cancelled: " + err.Error()
		return h.finish(Result{}, tr, start, fmt.Errorf("%w: %w", ErrNoRoute, err))
	}
	if len(eligible) == 0 {
		tr.Error = "no eligible model"
		return h.finish(Result{}, tr, start, fmt.Errorf("%w: %s", ErrNoRoute, summarise(tr.Candidates)))
	}

	// 2. The decision core (HEART) recommends among the eligible; the rules
	// decide whether to listen.
	order := eligible
	tr.Reason = "rule default: " + eligible[0]
	if ambiguousKinds[t.Kind] && len(eligible) > 1 && h.chooser != nil {
		order, tr.Advice = h.consult(ctx, t, eligible)
		if tr.Advice != nil && tr.Advice.Applied {
			tr.Reason = "decision core recommended " + order[0] + " (rules allowed it)"
		} else if tr.Advice != nil {
			tr.Reason = "rule default: " + eligible[0] + " (" + tr.Advice.Note + ")"
		}
	}

	// 3. Run down the chain; every hop is recorded.
	var lastErr error
	for _, name := range order {
		m, _ := h.Model(name)
		if !h.breakers[name].Acquire() {
			tr.Fallbacks = append(tr.Fallbacks, Fallback{From: name, Error: "circuit open"})
			if name == heartName {
				if ctx.Err() != nil {
					// The caller gave up while HEART's circuit refused: stop, no later hop.
					lastErr = ctx.Err()
					break
				}
				return h.heartDownFail(tr, start, "heart circuit open")
			}
			lastErr = fmt.Errorf("%s: circuit open", name)
			continue
		}
		hopStart := time.Now()
		res, err := m.Do(ctx, t)
		lat := time.Since(hopStart)
		h.record(name, lat, err)
		if err == nil {
			tr.Chosen, tr.Version, tr.Adapter = name, res.Version, res.Adapter
			tr.Degraded, tr.Notes = res.Degraded, res.Notes
			tr.Verify = res.Verify
			if res.Model == "" {
				res.Model = name
			}
			return h.finish(res, tr, start, nil)
		}
		tr.Fallbacks = append(tr.Fallbacks, Fallback{From: name, Error: err.Error(), LatencyMs: float64(lat.Microseconds()) / 1000})
		if name == heartName && heartDown(ctx, err) {
			return h.heartDownFail(tr, start, err.Error())
		}
		lastErr = err
		if ctx.Err() != nil {
			break
		}
	}
	// The caller gave up mid-chain: the trace records the cancellation (with the last
	// hop's error), and the error wraps the caller's context error and ErrNoRoute.
	if cerr := ctx.Err(); cerr != nil {
		tr.Error = "caller cancelled: " + cerr.Error()
		if lastErr != nil {
			tr.Error += " (last hop: " + lastErr.Error() + ")"
		}
		return h.finish(Result{}, tr, start, fmt.Errorf("%w: %w", ErrNoRoute, cerr))
	}
	tr.Error = lastErr.Error()
	return h.finish(Result{}, tr, start, fmt.Errorf("%w: %v", ErrNoRoute, lastErr))
}

// heartDownFail ends the call because HEART is down. No other model in the chain is
// tried: the reason goes into the Trace and the error wraps ErrHeartDown and ErrNoRoute.
func (h *Harness) heartDownFail(tr Trace, start time.Time, reason string) (Result, Trace, error) {
	tr.Error = "heart down: " + reason
	return h.finish(Result{}, tr, start, fmt.Errorf("%w: %w: %s", ErrHeartDown, ErrNoRoute, tr.Error))
}

// consult asks the chooser, validates the answer against the eligible set, and
// returns the order to try plus what happened.
func (h *Harness) consult(ctx context.Context, t Task, eligible []string) ([]string, *Advice) {
	adv := &Advice{Asked: true}
	c, err := h.chooser.Choose(ctx, t, eligible)
	adv.Version = c.Version
	switch {
	case err != nil:
		adv.Note = "chooser could not answer: " + err.Error()
	case c.Abstain || c.Model == "":
		adv.Note = "chooser abstained"
		if c.Reason != "" {
			adv.Note += ": " + c.Reason
		}
	case !contains(eligible, c.Model):
		adv.Note = fmt.Sprintf("chooser named %q, which the rules do not allow", c.Model)
		adv.Model = c.Model
	case c.Confidence < h.minConf:
		adv.Note = fmt.Sprintf("chooser confidence %.2f below %.2f", c.Confidence, h.minConf)
		adv.Model, adv.Confidence = c.Model, c.Confidence
	default:
		adv.Applied, adv.Model, adv.Confidence = true, c.Model, c.Confidence
		order := []string{c.Model}
		for _, n := range eligible {
			if n != c.Model {
				order = append(order, n)
			}
		}
		return order, adv
	}
	return eligible, adv
}

func (h *Harness) record(name string, lat time.Duration, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	st := h.stats[name]
	st.record(lat, err)
	if err != nil {
		h.breakers[name].Failure()
	} else {
		h.breakers[name].Success()
	}
}

func (h *Harness) finish(res Result, tr Trace, start time.Time, err error) (Result, Trace, error) {
	tr.LatencyMs = float64(time.Since(start).Microseconds()) / 1000
	h.traces.Add(tr)
	if h.store != nil {
		h.store.Append(tr)
	}
	return res, tr, err
}

// Traces returns the most recent traces, newest first.
func (h *Harness) Traces(limit int) []Trace { return h.traces.Recent(limit) }

// Stats returns per-model counters.
func (h *Harness) Stats() map[string]ModelStats {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make(map[string]ModelStats, len(h.stats))
	for name, st := range h.stats {
		s := st.snapshot()
		s.Circuit = h.breakers[name].State()
		out[name] = s
	}
	return out
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

func summarise(cs []Candidate) string {
	s := ""
	for i, c := range cs {
		if i > 0 {
			s += "; "
		}
		s += c.Model + ": " + c.Excluded
	}
	return s
}

// ExecuteSkill runs prompt under the skill's ULoRA adapter. The returned Result and
// Trace say whether the skill actually ran: Result.Adapter is non-empty only if it did,
// and Degraded is true when the base model answered instead.
func (h *Harness) ExecuteSkill(ctx context.Context, skill SkillRef, prompt string, c Constraints) (Result, Trace, error) {
	return h.Do(ctx, Task{Kind: KindExecuteSkill, Input: prompt, Skill: &skill, Constraints: c})
}

// Verify routes a verification to HASHER and returns its typed answer. The answer is a
// normal result when HASHER is degraded (gate uncommitted, no verdict); an error means
// no model could take the task, and the Trace says why.
func (h *Harness) Verify(ctx context.Context, req models.VerifyRequest, c Constraints) (*models.VerifyResponse, Trace, error) {
	res, tr, err := h.Do(ctx, Task{Kind: KindVerify, Input: req, Constraints: c})
	if err != nil {
		return nil, tr, err
	}
	resp, _ := res.Value.(*models.VerifyResponse)
	return resp, tr, nil
}
