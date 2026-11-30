package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"knirv-server/internal/vlmserver"
)

// fakeReadinessClock drives the tracker with a fixed, controllable time.
type fakeReadinessClock struct{ now time.Time }

func (c *fakeReadinessClock) Now() time.Time { return c.now }

type readinessLog struct{ lines []string }

func (l *readinessLog) logf(format string, args ...any) {
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func newTestReadiness(start time.Time) (*readinessTracker, *fakeReadinessClock, *readinessLog) {
	clock := &fakeReadinessClock{now: start}
	logs := &readinessLog{}
	return newReadinessTracker(clock.Now, logs.logf), clock, logs
}

var readinessT0 = time.Date(2026, 11, 27, 20, 11, 53, 0, time.UTC)

func mustObserve(t *testing.T, r *readinessTracker, component string, required bool, state ReadinessState, reason string) {
	t.Helper()
	if err := r.Observe(component, required, state, reason); err != nil {
		t.Fatalf("Observe(%s,%s): %v", component, state, err)
	}
}

func TestReadinessOptionalPendingDoesNotBlock(t *testing.T) {
	r, _, _ := newTestReadiness(readinessT0)
	mustObserve(t, r, "backend", true, ReadinessReady, "health endpoint ok")
	mustObserve(t, r, "vlm", false, ReadinessPending, "optional and not started")
	mustObserve(t, r, "root-registry", false, ReadinessDegraded, "registration degraded")
	if !r.Ready() {
		t.Fatalf("optional pending/degraded rows must not block readiness")
	}
}

func TestReadinessRequiredPendingBlocks(t *testing.T) {
	r, _, _ := newTestReadiness(readinessT0)
	mustObserve(t, r, "backend", true, ReadinessReady, "health endpoint ok")
	mustObserve(t, r, "knirvchain", true, ReadinessPending, "waiting for start")
	if r.Ready() {
		t.Fatalf("a required pending row must keep readiness false")
	}
	if got := r.BlockingSummary(); !strings.Contains(got, "knirvchain=pending") {
		t.Fatalf("BlockingSummary = %q, want it to name knirvchain=pending", got)
	}
}

func TestReadinessRequiredDegradedBlocks(t *testing.T) {
	r, _, _ := newTestReadiness(readinessT0)
	mustObserve(t, r, "backend", true, ReadinessReady, "ok")
	mustObserve(t, r, "knirvchain", true, ReadinessDegraded, "required-but-unavailable")
	if r.Ready() {
		t.Fatalf("a required degraded row must keep readiness false")
	}
}

// text-embedder is not launched by KNIRVSERVER, so it is not a declared row and a
// missing or degraded text-embedder observation must never keep readiness false.
func TestReadinessMissingTextEmbedderDoesNotBlock(t *testing.T) {
	if _, declared := readinessExpectedComponentByName("text-embedder"); declared {
		t.Fatal("text-embedder must not be a declared readiness component")
	}
	if readinessRequiredFor("text-embedder") {
		t.Fatal("readinessRequiredFor(text-embedder) = true, want false")
	}
	r, _, _ := newTestReadiness(readinessT0)
	mustObserve(t, r, "backend", true, ReadinessReady, "ok")
	mustObserve(t, r, "text-embedder", false, ReadinessDegraded, "not configured")
	if !r.Ready() {
		t.Fatalf("a missing text-embedder row must not block readiness")
	}
}

func readinessExpectedComponentByName(name string) (readinessExpectation, bool) {
	for _, exp := range readinessExpectedComponents {
		if exp.Name == name {
			return exp, true
		}
	}
	return readinessExpectation{}, false
}

func TestReadinessRequiredDisabledDoesNotBlock(t *testing.T) {
	r, _, _ := newTestReadiness(readinessT0)
	mustObserve(t, r, "backend", true, ReadinessReady, "ok")
	mustObserve(t, r, "gateway", true, ReadinessDisabled, "disabled by role")
	if !r.Ready() {
		t.Fatalf("a required row explicitly disabled by configuration must not block")
	}
}

func TestReadinessNothingObservedIsNotReady(t *testing.T) {
	r, _, _ := newTestReadiness(readinessT0)
	if r.Ready() {
		t.Fatalf("no observations must not be ready")
	}
	if readinessAggregate(nil) {
		t.Fatalf("readinessAggregate(nil) must be false")
	}
}

func TestReadinessLabelsFollowRealState(t *testing.T) {
	r, clock, logs := newTestReadiness(readinessT0)
	mustObserve(t, r, "knirvchain", true, ReadinessStarting, "waiting for health")
	clock.now = clock.now.Add(23 * time.Second)
	mustObserve(t, r, "knirvchain", true, ReadinessReady, "health endpoint ok")
	snap := r.Snapshot()
	for _, row := range snap.Components {
		if row.Component == "knirvchain" && row.State != ReadinessReady {
			t.Fatalf("knirvchain state = %s, want ready", row.State)
		}
	}
	for _, line := range logs.lines {
		if strings.Contains(line, "still starting") {
			t.Fatalf("legacy stale label leaked into log: %q", line)
		}
	}
}

func TestReadinessTransitionLogging(t *testing.T) {
	r, clock, logs := newTestReadiness(readinessT0)

	mustObserve(t, r, "backend", true, ReadinessStarting, "waiting")
	if len(logs.lines) != 1 || !strings.Contains(logs.lines[0], "backend - -> starting") {
		t.Fatalf("first observation: want exactly one row line and no aggregate flip, got %q", logs.lines)
	}
	base := len(logs.lines)

	// Identical observation: no line at all.
	mustObserve(t, r, "backend", true, ReadinessStarting, "waiting")
	if len(logs.lines) != base {
		t.Fatalf("identical snapshot logged %d extra line(s)", len(logs.lines)-base)
	}

	// starting -> ready: one row line plus one aggregate flip.
	clock.now = clock.now.Add(time.Second)
	mustObserve(t, r, "backend", true, ReadinessReady, "ok")
	added := logs.lines[base:]
	if len(added) != 2 {
		t.Fatalf("starting->ready: want 2 lines, got %q", added)
	}
	if !strings.Contains(added[0], "backend starting -> ready") || added[1] != "readiness: aggregate ready=true" {
		t.Fatalf("starting->ready lines = %q", added)
	}

	// ready -> degraded (required): one row line plus aggregate flip to false.
	base = len(logs.lines)
	mustObserve(t, r, "backend", true, ReadinessDegraded, "broken")
	added = logs.lines[base:]
	if len(added) != 2 || added[1] != "readiness: aggregate ready=false" {
		t.Fatalf("ready->degraded lines = %q", added)
	}
}

func TestReadinessSinceKeptOnReasonChange(t *testing.T) {
	r, clock, _ := newTestReadiness(readinessT0)
	mustObserve(t, r, "backend", true, ReadinessStarting, "connection refused")
	clock.now = clock.now.Add(10 * time.Second)
	mustObserve(t, r, "backend", true, ReadinessStarting, "HTTP 503")
	snap := r.Snapshot()
	if got := snap.Components[0].Since; got != "2026-11-27T20:11:53Z" {
		t.Fatalf("since changed on a reason-only update: %s", got)
	}
	if got := snap.Components[0].Reason; got != "HTTP 503" {
		t.Fatalf("reason = %q, want updated reason", got)
	}
}

func TestReadinessRejectsInvalidState(t *testing.T) {
	r, _, _ := newTestReadiness(readinessT0)
	if err := r.Observe("backend", true, ReadinessState("still starting"), ""); err == nil {
		t.Fatalf("invalid state must be rejected")
	}
	if err := r.Observe("", true, ReadinessReady, ""); err == nil {
		t.Fatalf("empty component must be rejected")
	}
}

func TestReadinessReasonIsBounded(t *testing.T) {
	long := strings.Repeat("x", 400) + "\n\tsecond line"
	got := readinessReason(long)
	if n := len([]rune(got)); n > readinessReasonMaxRunes {
		t.Fatalf("reason length %d exceeds %d", n, readinessReasonMaxRunes)
	}
	if strings.ContainsAny(got, "\n\t") {
		t.Fatalf("reason kept control whitespace: %q", got)
	}
	if !strings.HasSuffix(got, "...") {
		t.Fatalf("truncated reason should end with ...: %q", got)
	}
}

func TestReadinessSnapshotGolden(t *testing.T) {
	r, clock, _ := newTestReadiness(readinessT0)
	mustObserve(t, r, "backend", true, ReadinessReady, "health endpoint ok")
	clock.now = readinessT0.Add(7 * time.Second)
	mustObserve(t, r, "vlm", false, ReadinessDegraded, "vlm degraded after 3 attempts: no backend fits")
	clock.now = readinessT0.Add(8 * time.Second)
	mustObserve(t, r, "root-registry", false, ReadinessPending, "no terminal failure recorded; no durable success signal yet")

	got, err := r.Snapshot().JSON()
	if err != nil {
		t.Fatalf("JSON: %v", err)
	}
	want := `{
  "version": 1,
  "ready": true,
  "updated_at": "2026-11-27T20:12:01Z",
  "components": [
    {
      "component": "backend",
      "required": true,
      "state": "ready",
      "since": "2026-11-27T20:11:53Z",
      "reason": "health endpoint ok"
    },
    {
      "component": "root-registry",
      "required": false,
      "state": "pending",
      "since": "2026-11-27T20:12:01Z",
      "reason": "no terminal failure recorded; no durable success signal yet"
    },
    {
      "component": "vlm",
      "required": false,
      "state": "degraded",
      "since": "2026-11-27T20:12:00Z",
      "reason": "vlm degraded after 3 attempts: no backend fits"
    }
  ]
}`
	if string(got) != want {
		t.Fatalf("golden mismatch\n got:\n%s\nwant:\n%s", got, want)
	}
}

func TestReadinessCanonicalOrderIsStable(t *testing.T) {
	r, _, _ := newTestReadiness(readinessT0)
	for _, name := range []string{"vlm", "gateway", "backend", "arena", "root-registry"} {
		mustObserve(t, r, name, false, ReadinessPending, "x")
	}
	for i := 0; i < 50; i++ {
		snap := r.Snapshot()
		for j := 1; j < len(snap.Components); j++ {
			if snap.Components[j-1].Component >= snap.Components[j].Component {
				t.Fatalf("rows not in canonical order on iteration %d: %v", i, snap.Components)
			}
		}
	}
}

func TestVLMReadinessObservation(t *testing.T) {
	if _, ok := vlmReadinessObservation(vlmserver.StartupStatus{}); ok {
		t.Fatalf("no terminal state must not be an observation")
	}
	if _, ok := vlmReadinessObservation(vlmserver.StartupStatus{State: "serving"}); ok {
		t.Fatalf("a non-degraded state must not be reported as degraded")
	}
	obs, ok := vlmReadinessObservation(vlmserver.StartupStatus{
		State: vlmserver.StateDegraded, Reason: "no backend fits", Attempts: 3, Persistent: true,
	})
	if !ok || obs.State != ReadinessDegraded {
		t.Fatalf("persisted degraded must map to degraded, got %+v ok=%v", obs, ok)
	}
	if !strings.Contains(obs.Reason, "3 attempts") || !strings.Contains(obs.Reason, "no backend fits") {
		t.Fatalf("degraded reason lost attempts or safe reason: %q", obs.Reason)
	}
}

func TestVLMDegradedIsOptionalInSnapshot(t *testing.T) {
	r, _, _ := newTestReadiness(readinessT0)
	mustObserve(t, r, "backend", true, ReadinessReady, "ok")
	obs, ok := vlmReadinessObservation(vlmserver.StartupStatus{State: vlmserver.StateDegraded, Reason: "r", Attempts: 13, Persistent: true})
	if !ok {
		t.Fatalf("expected observation")
	}
	mustObserve(t, r, "vlm", false, obs.State, obs.Reason)
	if !r.Ready() {
		t.Fatalf("a degraded optional VLM must not block base readiness")
	}
}

func TestRegistryNilIsNotSuccess(t *testing.T) {
	obs := registryReadinessObservation(nil, "/state/root_registry_registration.json", nil)
	if obs.State != ReadinessPending {
		t.Fatalf("nil state (no terminal file) must be pending, not %s", obs.State)
	}
	if !strings.Contains(obs.Reason, "no durable success signal") {
		t.Fatalf("pending reason must say success is not recorded: %q", obs.Reason)
	}
}

func TestRegistryDegradedCarriesPathAndAttempts(t *testing.T) {
	st := &rootRegistryRegistrationState{State: rootRegistryStateDegraded, Reason: "registration failed: invalid signer", Attempts: 3}
	obs := registryReadinessObservation(st, "/state/root_registry_registration.json", nil)
	if obs.State != ReadinessDegraded {
		t.Fatalf("persisted degraded must map to degraded, got %s", obs.State)
	}
	if !strings.Contains(obs.Reason, "/state/root_registry_registration.json") || !strings.Contains(obs.Reason, "3 attempts") {
		t.Fatalf("degraded reason must carry state path and attempts: %q", obs.Reason)
	}
}

func TestRegistryUnreadableIsDegraded(t *testing.T) {
	obs := registryReadinessObservation(nil, "/state/x.json", errors.New("corrupt root registry state"))
	if obs.State != ReadinessDegraded {
		t.Fatalf("unreadable state must be degraded, got %s", obs.State)
	}
}

func TestRegistryRequiredPolicyBlocksOnlyWhenRequired(t *testing.T) {
	r, _, _ := newTestReadiness(readinessT0)
	mustObserve(t, r, "backend", true, ReadinessReady, "ok")
	obs := registryReadinessObservation(nil, "/state/x.json", nil)

	mustObserve(t, r, "root-registry", false, obs.State, obs.Reason)
	if !r.Ready() {
		t.Fatalf("pending registry must not block when the role does not require it")
	}
	mustObserve(t, r, "root-registry", true, obs.State, obs.Reason)
	if r.Ready() {
		t.Fatalf("pending registry must block when the role requires it")
	}
}

func TestBlockingSummaryNoneWhenReady(t *testing.T) {
	r, _, _ := newTestReadiness(readinessT0)
	mustObserve(t, r, "backend", true, ReadinessReady, "ok")
	if got := r.BlockingSummary(); got != "none" {
		t.Fatalf("BlockingSummary = %q, want none", got)
	}
}

// readinessPinRegistryStatePath pins the registry state path so the real
// state file is never read.
func readinessPinRegistryStatePath(t *testing.T, p string) {
	t.Helper()
	old := rootRegistryStatePathF
	rootRegistryStatePathF = func() string { return p }
	t.Cleanup(func() { rootRegistryStatePathF = old })
}

func readinessRowFor(t *testing.T, snap ReadinessSnapshot, component string) ReadinessRow {
	t.Helper()
	for _, row := range snap.Components {
		if row.Component == component {
			return row
		}
	}
	t.Fatalf("no %s row in snapshot: %+v", component, snap.Components)
	return ReadinessRow{}
}

// F1: a declared required component that nothing observes is visible as
// unobserved, logs once, and does not block readiness.
func TestReadinessUnobservedRequiredIsVisibleAndNonBlocking(t *testing.T) {
	readinessPinRegistryStatePath(t, filepath.Join(t.TempDir(), "absent.json"))
	r, _, logs := newTestReadiness(readinessT0)
	mustObserve(t, r, "backend", true, ReadinessReady, "health endpoint ok")

	(&ServerApp{}).observeReadinessSources(r)
	row := readinessRowFor(t, r.Snapshot(), "knirvchain")
	if row.State != ReadinessUnobserved || !row.Required {
		t.Fatalf("knirvchain row = %+v, want required unobserved", row)
	}
	if !r.Ready() {
		t.Fatalf("a required unobserved row blocked readiness (%s); it must not block until the backend publishes", r.BlockingSummary())
	}

	count := func() int {
		n := 0
		for _, line := range logs.lines {
			if strings.Contains(line, "knirvchain") {
				n++
			}
		}
		return n
	}
	first := count()
	if first != 1 {
		t.Fatalf("knirvchain logged %d lines on first declaration, want exactly 1", first)
	}
	(&ServerApp{}).observeReadinessSources(r)
	(&ServerApp{}).observeReadinessSources(r)
	if got := count(); got != first {
		t.Fatalf("unobserved row re-logged on later polls: %d -> %d", first, got)
	}
}

// F1: a real observation is never overwritten by the unobserved declaration.
func TestReadinessDeclarationKeepsRealObservation(t *testing.T) {
	readinessPinRegistryStatePath(t, filepath.Join(t.TempDir(), "absent.json"))
	r, _, _ := newTestReadiness(readinessT0)
	mustObserve(t, r, "knirvchain", true, ReadinessReady, "health endpoint ok")
	(&ServerApp{}).observeReadinessSources(r)
	if row := readinessRowFor(t, r.Snapshot(), "knirvchain"); row.State != ReadinessReady {
		t.Fatalf("declaration overwrote a real observation: state=%s", row.State)
	}
}

// F1: the blocking rule for unobserved rows is switchable; the default is
// non-blocking, and the switched-on rule blocks.
func TestReadinessUnobservedBlockingFlag(t *testing.T) {
	rows := []ReadinessRow{
		{Component: "backend", Required: true, State: ReadinessReady},
		{Component: "knirvchain", Required: true, State: ReadinessUnobserved},
	}
	if !readinessAggregateWith(rows, false) {
		t.Fatalf("required unobserved must not block when the flag is off")
	}
	if readinessAggregateWith(rows, true) {
		t.Fatalf("required unobserved must block when the flag is on")
	}
	optional := []ReadinessRow{{Component: "ipfs", Required: false, State: ReadinessUnobserved}}
	if !readinessAggregateWith(optional, true) {
		t.Fatalf("an optional unobserved row must never block")
	}
}

// F4: when the VLM leaves degraded, its stale row is removed and the removal
// is logged once.
func TestVLMRowClearedWhenNoLongerDegraded(t *testing.T) {
	readinessPinRegistryStatePath(t, filepath.Join(t.TempDir(), "absent.json"))
	r, _, logs := newTestReadiness(readinessT0)
	mustObserve(t, r, "backend", true, ReadinessReady, "ok")
	mustObserve(t, r, readinessVLMComponent, false, ReadinessDegraded, "vlm degraded after 3 attempts: x")

	(&ServerApp{}).observeReadinessSources(r)
	for _, row := range r.Snapshot().Components {
		if row.Component == readinessVLMComponent {
			t.Fatalf("stale vlm row kept after VLM left degraded: %+v", row)
		}
	}
	cleared := 0
	for _, line := range logs.lines {
		if strings.Contains(line, "vlm degraded -> cleared") {
			cleared++
		}
	}
	if cleared != 1 {
		t.Fatalf("vlm clear logged %d times, want 1", cleared)
	}
	(&ServerApp{}).observeReadinessSources(r)
	if !r.Ready() {
		t.Fatalf("cleared optional row changed readiness")
	}
}

// F4: Clear never removes a required row.
func TestClearKeepsRequiredRows(t *testing.T) {
	r, _, _ := newTestReadiness(readinessT0)
	mustObserve(t, r, "backend", true, ReadinessStarting, "waiting")
	r.Clear("backend")
	if row := readinessRowFor(t, r.Snapshot(), "backend"); row.State != ReadinessStarting {
		t.Fatalf("Clear removed a required row: %+v", row)
	}
}

// F6: credential-shaped text never reaches the reason. Benign status text is
// kept as is.
func TestReadinessReasonRedactsSecrets(t *testing.T) {
	cases := []struct {
		name   string
		in     string
		secret string
	}{
		{"authorization header", "request failed Authorization: Bearer abc123def456ghi", "abc123def456ghi"},
		{"proxy authorization", "Proxy-Authorization=Basic dXNlcjpwYXNz", "dXNlcjpwYXNz"},
		{"bearer token", "upstream rejected Bearer s3cr3tTOKEN987", "s3cr3tTOKEN987"},
		{"jwt", "token eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0In0.c2lnbmF0dXJlZGF0YQ", "c2lnbmF0dXJlZGF0YQ"},
		{"url credentials", "dial https://svcuser:pa55w0rdXYZ@registry.example.net/v1 failed", "pa55w0rdXYZ"},
		{"key value token", "config token=abcd1234efgh5678 rejected", "abcd1234efgh5678"},
		{"json password", `body {"password": "hunter2hunter2"}`, "hunter2hunter2"},
		{"api key quoted", `api_key="AKIAFAKEKEYVALUE99"`, "AKIAFAKEKEYVALUE99"},
		{"sk style key", "provider key sk-abcdefghijklmnop1234 invalid", "abcdefghijklmnop1234"},
		{"long hex key", "signer 0123456789abcdef0123456789abcdef0123456789abcdef01234567 invalid", "0123456789abcdef0123456789abcdef0123456789abcdef01234567"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := readinessReason(tc.in)
			if strings.Contains(got, tc.secret) {
				t.Fatalf("secret %q leaked: %q", tc.secret, got)
			}
			if !strings.Contains(got, "[REDACTED") {
				t.Fatalf("no redaction marker in %q", got)
			}
		})
	}
	benign := "health endpoint returned HTTP 503"
	if got := readinessReason(benign); got != benign {
		t.Fatalf("benign reason altered: %q", got)
	}
	// The host of a URL with credentials is kept, so the operator can still
	// tell which endpoint failed.
	if got := readinessReason("dial https://svcuser:pa55w0rd@registry.example.net/v1"); !strings.Contains(got, "registry.example.net") {
		t.Fatalf("URL host lost in redaction: %q", got)
	}
}

// V1 (validator survivor): control runes that are not whitespace must not reach
// the log.
func TestReadinessReasonStripsControlRunes(t *testing.T) {
	got := readinessReason("ok\x1b[31mred\x1b[0m\x07 bell\x00nul")
	if strings.ContainsAny(got, "\x1b\x07\x00") {
		t.Fatalf("control rune kept in reason: %q", got)
	}
}

// V2 (validator survivor): observeReadinessSources must feed a persisted
// degraded registry state into the tracker as an optional row with the path.
func TestSourcesObserveRegistryRow(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "root_registry_registration.json")
	readinessPinRegistryStatePath(t, statePath)
	if err := recordRootRegistryDegraded("registration failed: invalid signer", 2); err != nil {
		t.Fatalf("recordRootRegistryDegraded: %v", err)
	}
	r, _, _ := newTestReadiness(readinessT0)
	mustObserve(t, r, "backend", true, ReadinessReady, "health endpoint ok")
	(&ServerApp{}).observeReadinessSources(r)
	row := readinessRowFor(t, r.Snapshot(), "root-registry")
	if row.State != ReadinessDegraded || row.Required {
		t.Fatalf("root-registry row = %+v, want optional degraded", row)
	}
	if !strings.Contains(row.Reason, statePath) || !strings.Contains(row.Reason, "2 attempts") {
		t.Fatalf("registry reason lacks state path or attempts: %q", row.Reason)
	}
	if !r.Ready() {
		t.Fatalf("a degraded optional registry must not block readiness")
	}
}

// V6 (validator survivor): a persisted VLM degraded state must reach the
// tracker as an optional degraded row through the real supervisor.
func TestVLMSourceObservedAsOptionalDegraded(t *testing.T) {
	dataDir := t.TempDir()
	binDir := filepath.Join(dataDir, "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	doc := map[string]any{"version": 1, "state": "degraded", "reason": "vlm: artifact missing for cpu; run vlm-provision", "attempts": 3}
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "vlm-degraded-state.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	readinessPinRegistryStatePath(t, filepath.Join(t.TempDir(), "absent.json"))
	sup := vlmserver.New(vlmserver.Config{DataDir: dataDir, Logf: func(string, ...any) {}})
	// New() starts in state "idle", which shadows the persisted file. Run()
	// loads the degraded state first and returns at once, as in production.
	if err := sup.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	r, _, _ := newTestReadiness(readinessT0)
	mustObserve(t, r, "backend", true, ReadinessReady, "health endpoint ok")
	(&ServerApp{vlm: sup}).observeReadinessSources(r)
	row := readinessRowFor(t, r.Snapshot(), "vlm")
	if row.State != ReadinessDegraded || row.Required || !strings.Contains(row.Reason, "3 attempts") {
		t.Fatalf("vlm row = %+v, want optional degraded with attempts", row)
	}
	if !r.Ready() {
		t.Fatalf("degraded optional VLM blocked readiness")
	}
}

// Unobserved rows and the registry FIFO/symlink guards are covered by the
// observation path. A FIFO at the state path must not block the boot loop.
func TestFifoStatePathDoesNotBlock(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "state.fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("mkfifo unavailable: %v", err)
	}
	readinessPinRegistryStatePath(t, fifo)
	done := make(chan struct{})
	go func() {
		defer close(done)
		r, _, _ := newTestReadiness(readinessT0)
		(&ServerApp{}).observeReadinessSources(r)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("observeReadinessSources blocked on a FIFO state path")
	}
}
