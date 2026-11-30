package launcher

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"knirv-server/internal/vlmserver"
)

// Readiness snapshot: a structured dependency view computed from the states
// the launcher actually observes. It replaces the elapsed-time stage labels
// that used to be printed while the backend booted. Rows change only on a real
// observation, and a log line is written only when a row or the aggregate
// changes (never on a timer).

// ReadinessState is the explicit state of one readiness dependency.
type ReadinessState string

const (
	ReadinessPending  ReadinessState = "pending"
	ReadinessStarting ReadinessState = "starting"
	ReadinessReady    ReadinessState = "ready"
	ReadinessDegraded ReadinessState = "degraded"
	ReadinessDisabled ReadinessState = "disabled"
	// ReadinessUnobserved marks a declared component that no source has
	// reported on yet. It is visible in the snapshot, but it blocks readiness
	// only when readinessBlockOnUnobserved is true.
	ReadinessUnobserved ReadinessState = "unobserved"
)

// readinessBlockOnUnobserved decides whether a required row in the unobserved
// state keeps readiness false. It stays false: nothing publishes transitions
// for graph, chain, gateway, tunnel, or the other declared components until the
// backend transitions unit lands (owner question Q333). Blocking now would hang
// every boot on a row nobody can update.
const readinessBlockOnUnobserved = false

// readinessExpectation is a component the launcher expects to report on.
type readinessExpectation struct {
	Name     string
	Required bool
}

// readinessExpectedComponents is the declared dependency list. Required means
// the component is required in testnet. graph, chain, gateway, and tunnel are
// required by the owner's readiness directive. IPFS and Xion are optional.
// text-embedder is not launched by KNIRVSERVER (embeddings are in-process), so
// it is not declared and cannot block readiness.
var readinessExpectedComponents = []readinessExpectation{
	{Name: "knirvgraph", Required: true},
	{Name: "knirvchain", Required: true},
	{Name: "gateway", Required: true},
	{Name: "tunnel", Required: true},
	{Name: "ipfs", Required: false},
	{Name: "xion", Required: false},
}

// readinessUnobservedReason is the reason on a row no source has reported on.
const readinessUnobservedReason = "no observation source yet; not published by the backend"

// readinessSnapshotVersion is the public JSON contract version.
const readinessSnapshotVersion = 1

// Canonical component names used by the launcher's own observations.
const (
	readinessBackendComponent      = "backend"
	readinessVLMComponent          = "vlm"
	readinessRootRegistryComponent = "root-registry"
)

// readinessRootRegistryRequired is the policy for root registry registration.
// It is optional until the owner defines which roles require it (open question
// in DIRECT_InitOps6). While optional it can never block readiness.
const readinessRootRegistryRequired = false

// readinessReasonMaxRunes bounds the reason text so a long error cannot flood
// the snapshot or the log.
const readinessReasonMaxRunes = 160

// ReadinessRow is one dependency row in the snapshot.
type ReadinessRow struct {
	Component string         `json:"component"`
	Required  bool           `json:"required"`
	State     ReadinessState `json:"state"`
	Since     string         `json:"since"`
	Reason    string         `json:"reason,omitempty"`
}

// ReadinessSnapshot is the public, stable readiness view.
type ReadinessSnapshot struct {
	Version    int            `json:"version"`
	Ready      bool           `json:"ready"`
	UpdatedAt  string         `json:"updated_at"`
	Components []ReadinessRow `json:"components"`
}

// JSON returns the snapshot as indented JSON.
func (s ReadinessSnapshot) JSON() ([]byte, error) {
	return json.MarshalIndent(s, "", "  ")
}

func validReadinessState(state ReadinessState) bool {
	switch state {
	case ReadinessPending, ReadinessStarting, ReadinessReady, ReadinessDegraded, ReadinessDisabled, ReadinessUnobserved:
		return true
	}
	return false
}

// readinessRowBlocks reports whether one row keeps readiness false. Optional
// rows never block. A required row blocks unless it is ready or disabled. A
// required unobserved row blocks only when blockUnobserved is true.
func readinessRowBlocks(row ReadinessRow, blockUnobserved bool) bool {
	if !row.Required {
		return false
	}
	switch row.State {
	case ReadinessReady, ReadinessDisabled:
		return false
	case ReadinessUnobserved:
		return blockUnobserved
	}
	return true
}

// readinessAggregate is the readiness predicate. Nothing observed means not
// ready. Required rows must be ready or disabled (unobserved follows
// readinessBlockOnUnobserved). Optional rows never decide the result.
func readinessAggregate(rows []ReadinessRow) bool {
	return readinessAggregateWith(rows, readinessBlockOnUnobserved)
}

func readinessAggregateWith(rows []ReadinessRow, blockUnobserved bool) bool {
	if len(rows) == 0 {
		return false
	}
	for _, row := range rows {
		if readinessRowBlocks(row, blockUnobserved) {
			return false
		}
	}
	return true
}

// readinessSecretPatterns redact credential-shaped text before the reason is
// bounded or logged. Each pattern names the secret kind it removes. Benign
// status text is left alone.
var readinessSecretPatterns = []struct {
	re   *regexp.Regexp
	repl string
}{
	{regexp.MustCompile(`(?i)\b(authorization|proxy-authorization)(["']?\s*[=:]\s*)(?:(?:bearer|basic|token|digest)\s+)?[^\s,;&"']+`), "${1}${2}[REDACTED]"},
	{regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/=-]+`), "Bearer [REDACTED]"},
	{regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{4,}\.[A-Za-z0-9_-]{4,}(?:\.[A-Za-z0-9_-]*)?`), "[REDACTED_JWT]"},
	{regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)[^\s/@:]+:[^\s/@]*@`), "${1}[REDACTED]@"},
	{regexp.MustCompile(`(?i)\b(token|secret|password|passwd|api[_-]?key|apikey|access[_-]?key|private[_-]?key|client[_-]?secret|credentials?|jwt)(["']?\s*[=:]\s*)("[^"]*"|'[^']*'|[^\s,;&]+)`), "${1}${2}[REDACTED]"},
	{regexp.MustCompile(`\b(?:sk|pk|rk)-[A-Za-z0-9_-]{16,}`), "[REDACTED]"},
	{regexp.MustCompile(`\b[0-9a-fA-F]{40,}\b`), "[REDACTED_HEX]"},
}

// readinessRedact replaces credential-shaped substrings with markers.
func readinessRedact(s string) string {
	for _, p := range readinessSecretPatterns {
		s = p.re.ReplaceAllString(s, p.repl)
	}
	return s
}

// readinessReason collapses whitespace, redacts credential-shaped text, drops
// non-printable runes, and bounds the length. Redaction runs before bounding so
// a truncation cannot leave a partial secret behind.
func readinessReason(raw string) string {
	cleaned := readinessRedact(strings.Join(strings.FieldsFunc(raw, unicode.IsSpace), " "))
	var b strings.Builder
	for _, r := range cleaned {
		if unicode.IsPrint(r) {
			b.WriteRune(r)
		}
	}
	runes := []rune(b.String())
	if len(runes) > readinessReasonMaxRunes {
		return string(runes[:readinessReasonMaxRunes-3]) + "..."
	}
	return string(runes)
}

// readinessTracker holds the current rows. It is safe for concurrent use.
type readinessTracker struct {
	mu        sync.Mutex
	now       func() time.Time
	logf      func(format string, args ...any)
	rows      map[string]ReadinessRow
	updatedAt time.Time
	ready     bool
}

func newReadinessTracker(now func() time.Time, logf func(format string, args ...any)) *readinessTracker {
	return &readinessTracker{
		now:       now,
		logf:      logf,
		rows:      make(map[string]ReadinessRow),
		updatedAt: now().UTC(),
	}
}

// Observe records the state of one component. An unchanged row (same required
// flag, state, and reason) is a no-op with no log. A changed row logs exactly
// one transition line. The aggregate logs one line when it flips. Since is kept
// when only the reason changes.
func (t *readinessTracker) Observe(component string, required bool, state ReadinessState, reason string) error {
	if component == "" {
		return errors.New("readiness: empty component name")
	}
	if !validReadinessState(state) {
		return fmt.Errorf("readiness: invalid state %q for %s", state, component)
	}
	reason = readinessReason(reason)

	t.mu.Lock()
	defer t.mu.Unlock()

	now := t.now().UTC()
	prev, had := t.rows[component]
	if had && prev.Required == required && prev.State == state && prev.Reason == reason {
		return nil
	}
	next := ReadinessRow{Component: component, Required: required, State: state, Reason: reason, Since: now.Format(time.RFC3339)}
	from := "-"
	if had {
		from = string(prev.State)
		if prev.State == state {
			next.Since = prev.Since
		}
	}
	t.rows[component] = next
	t.updatedAt = now
	t.logf("readiness: %s %s -> %s required=%t reason=%q", component, from, state, required, reason)
	t.recomputeLocked()
	return nil
}

// recomputeLocked updates the aggregate and logs one line when it flips.
func (t *readinessTracker) recomputeLocked() {
	ready := readinessAggregate(t.sortedRowsLocked())
	if ready != t.ready {
		t.ready = ready
		t.logf("readiness: aggregate ready=%t", ready)
	}
}

// Clear removes an optional row the launcher no longer observes, such as a VLM
// that has left the degraded state. The removal is logged once. A missing row
// is a no-op. Only optional rows are cleared here. A required row must be
// re-observed, so it cannot disappear silently.
func (t *readinessTracker) Clear(component string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	prev, had := t.rows[component]
	if !had || prev.Required {
		return
	}
	delete(t.rows, component)
	t.updatedAt = t.now().UTC()
	t.logf("readiness: %s %s -> cleared", component, prev.State)
	t.recomputeLocked()
}

// declareUnobserved makes a declared component visible as unobserved. An
// existing row is left alone, so a real observation is never overwritten.
func (t *readinessTracker) declareUnobserved(component string, required bool) {
	t.mu.Lock()
	_, had := t.rows[component]
	t.mu.Unlock()
	if had {
		return
	}
	_ = t.Observe(component, required, ReadinessUnobserved, readinessUnobservedReason)
}

// Ready reports the current aggregate readiness.
func (t *readinessTracker) Ready() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.ready
}

// Snapshot returns a copy of the current view with rows in canonical order.
func (t *readinessTracker) Snapshot() ReadinessSnapshot {
	t.mu.Lock()
	defer t.mu.Unlock()
	rows := t.sortedRowsLocked()
	return ReadinessSnapshot{
		Version:    readinessSnapshotVersion,
		Ready:      readinessAggregate(rows),
		UpdatedAt:  t.updatedAt.UTC().Format(time.RFC3339),
		Components: rows,
	}
}

// BlockingSummary lists the required rows that are not ready or disabled, for
// error messages. It returns "none" when nothing blocks.
func (t *readinessTracker) BlockingSummary() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	var parts []string
	for _, row := range t.sortedRowsLocked() {
		if readinessRowBlocks(row, readinessBlockOnUnobserved) {
			part := fmt.Sprintf("%s=%s", row.Component, row.State)
			if row.Reason != "" {
				part += " (" + row.Reason + ")"
			}
			parts = append(parts, part)
		}
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, ", ")
}

func (t *readinessTracker) sortedRowsLocked() []ReadinessRow {
	rows := make([]ReadinessRow, 0, len(t.rows))
	for _, row := range t.rows {
		rows = append(rows, row)
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Component < rows[j].Component })
	return rows
}

// readinessObservation is what an adapter reports for one component. Adapters
// return ok=false when they have no real observation, so no row is invented.
type readinessObservation struct {
	State  ReadinessState
	Reason string
}

// vlmReadinessObservation maps a persisted VLM terminal state to an optional
// degraded row. A non-terminal status is not an observation.
func vlmReadinessObservation(st vlmserver.StartupStatus) (readinessObservation, bool) {
	if st.State != vlmserver.StateDegraded {
		return readinessObservation{}, false
	}
	return readinessObservation{
		State:  ReadinessDegraded,
		Reason: fmt.Sprintf("vlm degraded after %d attempts: %s", st.Attempts, st.Reason),
	}, true
}

// registryReadinessObservation maps the root registry registration state.
// Absence of a terminal failure is not success, so nil is pending. Only a
// persisted degraded state or an unreadable state file is an observation of
// trouble.
func registryReadinessObservation(st *rootRegistryRegistrationState, statePath string, err error) readinessObservation {
	switch {
	case err != nil:
		return readinessObservation{State: ReadinessDegraded, Reason: fmt.Sprintf("root registry state unreadable (%s): %v", statePath, err)}
	case st != nil && st.State == rootRegistryStateDegraded:
		return readinessObservation{State: ReadinessDegraded, Reason: fmt.Sprintf("registration degraded after %d attempts (%s): %s", st.Attempts, statePath, st.Reason)}
	default:
		return readinessObservation{State: ReadinessPending, Reason: "no terminal failure recorded; no durable success signal yet"}
	}
}

// observeReadinessSources feeds the launcher's real observations of optional
// components into the tracker. It reads only existing state and writes nothing.
func (app *ServerApp) observeReadinessSources(t *readinessTracker) {
	// Declared components with no source yet stay visible as unobserved. The
	// backend does not publish their transitions yet, so they do not block.
	for _, exp := range readinessExpectedComponents {
		t.declareUnobserved(exp.Name, exp.Required)
	}
	var vlmStatus vlmserver.StartupStatus
	if app.vlm != nil {
		vlmStatus = app.vlm.StartupStatus()
	}
	if obs, ok := vlmReadinessObservation(vlmStatus); ok {
		_ = t.Observe(readinessVLMComponent, false, obs.State, obs.Reason)
	} else {
		// The VLM left degraded (or never was): drop the stale row.
		t.Clear(readinessVLMComponent)
	}
	st, err := rootRegistryRegistrationStatus()
	obs := registryReadinessObservation(st, rootRegistryStatePathF(), err)
	_ = t.Observe(readinessRootRegistryComponent, readinessRootRegistryRequired, obs.State, obs.Reason)
}
