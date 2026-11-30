package launcher

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const backendHealthTestToken = "launcher-health-test-token-0123456789"

// backendHealthTestBody is a privileged /health body with a components list.
const backendHealthTestBody = `{"status":"starting","components":[` +
	`{"component":"knirvchain","required":false,"state":"ready","since":"2026-11-28T10:00:00Z","reason":"started"},` +
	`{"component":"knirvgateway","required":false,"state":"degraded","since":"2026-11-28T10:00:01Z","reason":"start_failed"},` +
	`{"component":"knirvgraph","required":false,"state":"starting","since":"2026-11-28T10:00:02Z","reason":"starting"},` +
	`{"component":"knirvarena","required":false,"state":"disabled","since":"2026-11-28T10:00:03Z","reason":"not_enabled"}` +
	`]}`

// fakeBackendHealth serves /health the way the backend does: a privileged caller
// with the right token gets components; anyone else gets status only.
func fakeBackendHealth(t *testing.T, status int, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/health" {
			http.NotFound(w, r)
			return
		}
		if status == http.StatusServiceUnavailable {
			w.Header().Set("Retry-After", "2")
		}
		if r.Header.Get(backendHealthTokenHeader) == backendHealthTestToken {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
			return
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"status":"` + backendHealthStatusWord(status) + `"}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func backendHealthStatusWord(status int) string {
	if status == http.StatusServiceUnavailable {
		return backendHealthStartingStatus
	}
	return "ok"
}

func backendHealthTestClient() *http.Client {
	return &http.Client{Timeout: 2 * time.Second}
}

func fixedBackendHealthClock() func() time.Time {
	ts := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	return func() time.Time { return ts }
}

func TestProbeBackendHealthPrivilegedReadsComponents(t *testing.T) {
	srv := fakeBackendHealth(t, http.StatusOK, backendHealthTestBody)
	probe := probeBackendHealth(backendHealthTestClient(), srv.URL+"/health", backendHealthTestToken)
	if probe.Err != nil {
		t.Fatalf("probe error: %v", probe.Err)
	}
	if probe.StatusCode != http.StatusOK || !probe.HasComponents {
		t.Fatalf("want 200 with components, got status=%d has=%t", probe.StatusCode, probe.HasComponents)
	}
	if len(probe.Components) != 4 {
		t.Fatalf("want 4 rows, got %d", len(probe.Components))
	}
	if probe.Components[0].Component != "knirvchain" || probe.Components[0].State != "ready" {
		t.Fatalf("unexpected first row: %+v", probe.Components[0])
	}
}

func TestProbeBackendHealthUnprivilegedHasNoComponents(t *testing.T) {
	srv := fakeBackendHealth(t, http.StatusOK, backendHealthTestBody)
	probe := probeBackendHealth(backendHealthTestClient(), srv.URL+"/health", "")
	if probe.HasComponents {
		t.Fatalf("unprivileged read must not carry components")
	}
	if probe.Status != "ok" || probe.StatusCode != http.StatusOK {
		t.Fatalf("want ok/200, got %q/%d", probe.Status, probe.StatusCode)
	}
}

func TestProbeBackendHealthWrongTokenHasNoComponents(t *testing.T) {
	srv := fakeBackendHealth(t, http.StatusOK, backendHealthTestBody)
	probe := probeBackendHealth(backendHealthTestClient(), srv.URL+"/health", "not-the-token")
	if probe.HasComponents {
		t.Fatalf("wrong token must not receive components")
	}
}

func TestProbeBackendHealthStartingIs503NotFailed(t *testing.T) {
	srv := fakeBackendHealth(t, http.StatusServiceUnavailable, backendHealthTestBody)
	probe := probeBackendHealth(backendHealthTestClient(), srv.URL+"/health", backendHealthTestToken)
	if probe.StatusCode != http.StatusServiceUnavailable || probe.Status != backendHealthStartingStatus {
		t.Fatalf("want 503/starting, got %d/%q", probe.StatusCode, probe.Status)
	}
	if !probe.HasComponents {
		t.Fatalf("503 starting with the token must still carry components")
	}
	healthy, reason := backendHealthReadiness(probe)
	if healthy {
		t.Fatalf("503 starting must not be healthy")
	}
	if !strings.Contains(reason, "starting") || strings.Contains(strings.ToLower(reason), "failed") {
		t.Fatalf("503 starting must read as starting, got %q", reason)
	}
}

func TestBackendHealthReadinessStatusMapping(t *testing.T) {
	cases := []struct {
		name    string
		probe   backendHealthProbe
		healthy bool
	}{
		{"200 ok", backendHealthProbe{StatusCode: 200, Status: "ok"}, true},
		{"503 other body", backendHealthProbe{StatusCode: 503, Status: "down"}, false},
		{"500", backendHealthProbe{StatusCode: 500}, false},
		{"unreachable", backendHealthProbe{Err: errors.New("connection refused")}, false},
	}
	for _, c := range cases {
		healthy, _ := backendHealthReadiness(c.probe)
		if healthy != c.healthy {
			t.Errorf("%s: healthy=%t want %t", c.name, healthy, c.healthy)
		}
	}
}

func TestProbeBackendHealthMalformedBodyKeepsStatus(t *testing.T) {
	srv := fakeBackendHealth(t, http.StatusOK, "not json at all")
	probe := probeBackendHealth(backendHealthTestClient(), srv.URL+"/health", backendHealthTestToken)
	if probe.Err != nil || probe.HasComponents || probe.StatusCode != http.StatusOK {
		t.Fatalf("malformed body must keep status and drop components: %+v", probe)
	}
}

func TestProbeBackendHealthNullComponentsIsAbsent(t *testing.T) {
	srv := fakeBackendHealth(t, http.StatusOK, `{"status":"ok","components":null}`)
	probe := probeBackendHealth(backendHealthTestClient(), srv.URL+"/health", backendHealthTestToken)
	if probe.HasComponents {
		t.Fatalf("null components must read as absent")
	}
}

func TestProbeBackendHealthConnectionErrorIsReported(t *testing.T) {
	srv := fakeBackendHealth(t, http.StatusOK, backendHealthTestBody)
	url := srv.URL + "/health"
	srv.Close()
	probe := probeBackendHealth(backendHealthTestClient(), url, backendHealthTestToken)
	if probe.Err == nil {
		t.Fatalf("closed server must report an error")
	}
	healthy, reason := backendHealthReadiness(probe)
	if healthy || !strings.Contains(reason, "unreachable") {
		t.Fatalf("unreachable must be not healthy with unreachable reason, got %v %q", healthy, reason)
	}
}

func TestObserveBackendComponentsMapsNamesAndStates(t *testing.T) {
	var logs []string
	tr := newReadinessTracker(fixedBackendHealthClock(), func(f string, a ...any) {
		logs = append(logs, f)
	})
	rows := []backendHealthComponent{
		{Component: "knirvchain", State: "ready", Reason: "started"},
		{Component: "knirvgateway", State: "degraded", Reason: "start_failed"},
		{Component: "knirvgraph", State: "starting", Reason: "starting"},
		{Component: "knirvarena", State: "disabled", Reason: "not_enabled"},
		{Component: "Bad Name", State: "ready"},
		{Component: "knirvbogus", State: "exploded"},
	}
	if n := observeBackendComponents(tr, rows); n != 4 {
		t.Fatalf("want 4 observed rows, got %d", n)
	}
	snap := tr.Snapshot()
	byName := map[string]ReadinessRow{}
	for _, r := range snap.Components {
		byName[r.Component] = r
	}
	if _, ok := byName["Bad Name"]; ok {
		t.Fatalf("malformed name must not become a row")
	}
	if _, ok := byName["knirvbogus"]; ok {
		t.Fatalf("unknown state must not become a row")
	}
	if _, ok := byName["knirvgateway"]; ok {
		t.Fatalf("knirvgateway must map to the gateway row, not keep its own name")
	}
	if !byName["gateway"].Required || byName["gateway"].State != ReadinessDegraded {
		t.Fatalf("gateway row must be required degraded, got %+v", byName["gateway"])
	}
	if byName["knirvarena"].Required {
		t.Fatalf("knirvarena is not in the declared list and must stay optional")
	}
	if byName["knirvgraph"].State != ReadinessStarting || !byName["knirvgraph"].Required {
		t.Fatalf("knirvgraph must be required starting, got %+v", byName["knirvgraph"])
	}
}

func TestObservedRequiredDegradedRowBlocksReadiness(t *testing.T) {
	tr := newReadinessTracker(fixedBackendHealthClock(), func(string, ...any) {})
	observeBackendComponents(tr, []backendHealthComponent{{Component: "knirvgateway", State: "degraded", Reason: "start_failed"}})
	if tr.Ready() {
		t.Fatalf("a required observed degraded row (gateway) must block readiness")
	}
}

func TestObserveBackendComponentsLogsOnlyTransitions(t *testing.T) {
	var lines []string
	tr := newReadinessTracker(fixedBackendHealthClock(), func(f string, a ...any) {
		lines = append(lines, f)
	})
	starting := []backendHealthComponent{{Component: "knirvgraph", State: "starting", Reason: "starting"}}
	ready := []backendHealthComponent{{Component: "knirvgraph", State: "ready", Reason: "started"}}
	for i := 0; i < 3; i++ {
		observeBackendComponents(tr, starting)
	}
	afterStarting := len(lines)
	for i := 0; i < 3; i++ {
		observeBackendComponents(tr, ready)
	}
	if afterStarting != 1 {
		t.Fatalf("repeated identical rows must log once, got %d lines", afterStarting)
	}
	// starting -> ready logs the row transition and the aggregate flip to ready
	// (no other required row blocks), and nothing more.
	if len(lines)-afterStarting != 2 {
		t.Fatalf("one row change must log the row and the aggregate flip, got %d lines", len(lines)-afterStarting)
	}
}

func TestObserveBackendComponentsGoldenSnapshot(t *testing.T) {
	tr := newReadinessTracker(fixedBackendHealthClock(), func(string, ...any) {})
	observeBackendComponents(tr, []backendHealthComponent{
		{Component: "knirvgateway", State: "starting", Reason: "starting"},
		{Component: "knirvgraph", State: "ready", Reason: "started"},
	})
	got, err := tr.Snapshot().JSON()
	if err != nil {
		t.Fatalf("snapshot json: %v", err)
	}
	var doc struct {
		Components []ReadinessRow `json:"components"`
	}
	if err := json.Unmarshal(got, &doc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	// Rows are in canonical name order: gateway sorts before knirvgraph.
	golden := []ReadinessRow{
		{Component: "gateway", Required: true, State: ReadinessStarting, Since: "2026-11-28T10:00:00Z", Reason: "backend state starting: starting"},
		{Component: "knirvgraph", Required: true, State: ReadinessReady, Since: "2026-11-28T10:00:00Z", Reason: "backend state ready: started"},
	}
	var rows []ReadinessRow
	for _, r := range doc.Components {
		if r.Component == "gateway" || r.Component == "knirvgraph" {
			rows = append(rows, r)
		}
	}
	if len(rows) != len(golden) {
		t.Fatalf("golden rows: got %d want %d (%+v)", len(rows), len(golden), rows)
	}
	for i := range golden {
		if rows[i] != golden[i] {
			t.Fatalf("golden row %d: got %+v want %+v", i, rows[i], golden[i])
		}
	}
}

func TestBackendHealthTokenNeverReachesSnapshotOrLogs(t *testing.T) {
	var logs []string
	tr := newReadinessTracker(fixedBackendHealthClock(), func(f string, a ...any) {
		logs = append(logs, f)
	})
	srv := fakeBackendHealth(t, http.StatusServiceUnavailable, backendHealthTestBody)
	probe := probeBackendHealth(backendHealthTestClient(), srv.URL+"/health", backendHealthTestToken)
	_, reason := backendHealthReadiness(probe)
	_ = tr.Observe(readinessBackendComponent, true, ReadinessStarting, reason)
	observeBackendComponents(tr, probe.Components)
	js, err := tr.Snapshot().JSON()
	if err != nil {
		t.Fatalf("json: %v", err)
	}
	if strings.Contains(string(js), backendHealthTestToken) {
		t.Fatalf("token leaked into snapshot")
	}
	for _, l := range logs {
		if strings.Contains(l, backendHealthTestToken) {
			t.Fatalf("token leaked into log")
		}
	}
}

func TestUnprivilegedBodyLeavesDeclaredRowsUnobserved(t *testing.T) {
	tr := newReadinessTracker(fixedBackendHealthClock(), func(string, ...any) {})
	for _, exp := range readinessExpectedComponents {
		tr.declareUnobserved(exp.Name, exp.Required)
	}
	srv := fakeBackendHealth(t, http.StatusOK, backendHealthTestBody)
	probe := probeBackendHealth(backendHealthTestClient(), srv.URL+"/health", "")
	if probe.HasComponents {
		observeBackendComponents(tr, probe.Components)
	}
	for _, r := range tr.Snapshot().Components {
		if r.State != ReadinessUnobserved {
			t.Fatalf("row %s changed without components: %s", r.Component, r.State)
		}
	}
}

func TestProbeBackendHealthUnprivilegedSendsNoTokenHeader(t *testing.T) {
	var sawHeader bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Header keys are stored canonicalized, so look up the canonical form.
		if _, ok := r.Header[http.CanonicalHeaderKey(backendHealthTokenHeader)]; ok {
			sawHeader = true
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	t.Cleanup(srv.Close)
	probe := probeBackendHealth(backendHealthTestClient(), srv.URL+"/health", "")
	if probe.Err != nil || probe.StatusCode != http.StatusOK {
		t.Fatalf("unprivileged probe failed: %+v", probe)
	}
	if sawHeader {
		t.Fatalf("unprivileged probe must not send the internal token header")
	}
}

func TestBackendHealthReadinessNon503ReasonDoesNotSayStarting(t *testing.T) {
	healthy, reason := backendHealthReadiness(backendHealthProbe{StatusCode: http.StatusServiceUnavailable, Status: "down"})
	if healthy {
		t.Fatalf("503 down must not be healthy")
	}
	if strings.Contains(reason, "starting") {
		t.Fatalf("503 with non-starting status must not read as starting, got %q", reason)
	}
	if !strings.Contains(reason, "HTTP 503") {
		t.Fatalf("reason must name the HTTP status, got %q", reason)
	}
}

func TestProbeBackendHealthBodyIsCappedAt64KiB(t *testing.T) {
	// The components list sits after a padding string larger than the cap. A full
	// read would parse; the capped read cuts the JSON and must drop components.
	pad := strings.Repeat("a", backendHealthMaxBytes+1024)
	body := `{"status":"ok","pad":"` + pad + `","components":` + backendHealthTestRows() + `}`
	srv := fakeBackendHealth(t, http.StatusOK, body)
	probe := probeBackendHealth(backendHealthTestClient(), srv.URL+"/health", backendHealthTestToken)
	if probe.Err != nil || probe.StatusCode != http.StatusOK {
		t.Fatalf("oversized probe failed: %+v", probe)
	}
	if probe.HasComponents {
		t.Fatalf("a body past the 64 KiB cap must not yield components")
	}
}

func backendHealthTestRows() string {
	return `[{"component":"knirvchain","required":false,"state":"ready","since":"2026-11-28T10:00:00Z","reason":"started"}]`
}

func TestProbeBackendHealthDoesNotFollowRedirectWithToken(t *testing.T) {
	var targetHits int
	var targetSawToken bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits++
		if r.Header.Get(backendHealthTokenHeader) != "" {
			targetSawToken = true
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	t.Cleanup(target.Close)
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/health", http.StatusFound)
	}))
	t.Cleanup(redirector.Close)

	// Control: a default client follows the redirect and forwards the token, so
	// the redirect target would see it without the fix.
	ctrl := &http.Client{Timeout: 2 * time.Second}
	_ = probeBackendHealth(ctrl, redirector.URL+"/health", backendHealthTestToken)
	if !targetSawToken {
		t.Fatalf("control: default client should forward the token to the redirect target")
	}
	targetHits, targetSawToken = 0, false

	probe := probeBackendHealth(newBackendHealthClient(nil), redirector.URL+"/health", backendHealthTestToken)
	if targetHits != 0 || targetSawToken {
		t.Fatalf("probe followed redirect: hits=%d tokenSeen=%t", targetHits, targetSawToken)
	}
	if probe.StatusCode != http.StatusFound || probe.HasComponents {
		t.Fatalf("want the 302 returned as-is without components, got %+v", probe)
	}
}

// TestBackendHealthRedirectStatusIsNotHealthy: any 3xx from /health is unhealthy,
// because the redirect is not followed and the response is not the health body.
func TestBackendHealthRedirectStatusIsNotHealthy(t *testing.T) {
	for _, code := range []int{301, 302, 303, 307, 308} {
		healthy, reason := backendHealthReadiness(backendHealthProbe{StatusCode: code})
		if healthy {
			t.Errorf("HTTP %d must not be healthy", code)
		}
		if !strings.Contains(reason, "redirect not followed") || !strings.Contains(reason, fmt.Sprint(code)) {
			t.Errorf("HTTP %d reason = %q, want it to name the code and the unfollowed redirect", code, reason)
		}
	}
}

// TestBackendHealthRedirectFromLiveProbeIsNotHealthy runs the real client against a
// server that answers 301 and checks the readiness result end to end.
func TestBackendHealthRedirectFromLiveProbeIsNotHealthy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/elsewhere", http.StatusMovedPermanently)
	}))
	t.Cleanup(srv.Close)
	probe := probeBackendHealth(newBackendHealthClient(nil), srv.URL+"/health", backendHealthTestToken)
	if healthy, _ := backendHealthReadiness(probe); healthy {
		t.Fatalf("live 301 from /health was reported healthy: %+v", probe)
	}
}

// TestBackendHealthSingleRedirectToOKIsNotHealthy: one redirect from /health to a
// path that answers 200 must still be unhealthy. If redirects were followed, the
// probe would reach the 200 and report healthy, so this test catches that mutant.
func TestBackendHealthSingleRedirectToOKIsNotHealthy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			http.Redirect(w, r, "/ok", http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	probe := probeBackendHealth(newBackendHealthClient(nil), srv.URL+"/health", backendHealthTestToken)
	if healthy, _ := backendHealthReadiness(probe); healthy {
		t.Fatalf("single 302 from /health to a 200 path was reported healthy: %+v", probe)
	}
}

// TestBackendHealthProbeTimeoutIsTwoSeconds pins the /health probe timeout.
func TestBackendHealthProbeTimeoutIsTwoSeconds(t *testing.T) {
	if got := newBackendHealthClient(nil).Timeout; got != 2*time.Second {
		t.Fatalf("health probe timeout = %s, want 2s", got)
	}
}

// TestBackendHealthProbeStalledEndpointFailsWithinTimeout: a /health that never
// answers is reported as an error, and the probe returns near the 2 s timeout.
func TestBackendHealthProbeStalledEndpointFailsWithinTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	start := time.Now()
	probe := probeBackendHealth(newBackendHealthClient(nil), srv.URL+"/health", backendHealthTestToken)
	elapsed := time.Since(start)
	if probe.Err == nil {
		t.Fatalf("stalled /health returned no error: %+v", probe)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("stalled /health took %s, want about the 2s timeout", elapsed)
	}
}
