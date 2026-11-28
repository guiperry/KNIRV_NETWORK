package launcher

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"time"
)

// The launcher reads the backend's privileged /health "components" field while it
// waits for the backend. The rows feed the readiness snapshot. Nothing here logs,
// stores or returns the internal token.

// backendHealthTokenHeader carries the internal token on a privileged /health read.
const backendHealthTokenHeader = "X-KNIRV-Internal-Token"

// backendHealthMaxBytes bounds how much of a /health body the launcher reads.
const backendHealthMaxBytes = 64 << 10

// backendHealthStartingStatus is the body status the backend sends while its
// startup runs. It arrives with HTTP 503 and Retry-After: the backend is still
// starting, not failed.
const backendHealthStartingStatus = "starting"

// backendComponentNamePattern mirrors the backend health registry's name rule. A
// name that does not match is skipped, so a malformed name never reaches a log line.
var backendComponentNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)

// backendComponentReadinessNames maps a backend row name to the launcher's readiness
// row name when the two differ. Other names are used as they are.
var backendComponentReadinessNames = map[string]string{
	"knirvgateway": "gateway",
}

// backendHealthComponent is one row of the privileged /health "components" list.
type backendHealthComponent struct {
	Component string `json:"component"`
	Required  bool   `json:"required"`
	State     string `json:"state"`
	Since     string `json:"since"`
	Reason    string `json:"reason"`
}

// backendHealthProbe is the result of one GET of the backend /health endpoint.
// HasComponents is false when the body carries no components list, for example an
// unprivileged caller's body or a body that does not parse.
type backendHealthProbe struct {
	StatusCode    int
	Status        string
	Components    []backendHealthComponent
	HasComponents bool
	Err           error
}

// newBackendHealthClient returns the client for /health probes. Redirects are not
// followed: Go copies custom request headers onto every redirect target, so a
// followed redirect would hand the internal token to whatever URL it names. The
// last 3xx response is returned instead and is not treated as a healthy body.
func newBackendHealthClient(transport http.RoundTripper) *http.Client {
	return &http.Client{
		Timeout:   2 * time.Second,
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// probeBackendHealth GETs the backend health endpoint. A non-empty token is sent in
// the internal token header, which makes the backend include the components list.
// An empty token gives an unprivileged read. The token is never logged or returned.
func probeBackendHealth(client *http.Client, url string, token string) backendHealthProbe {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return backendHealthProbe{Err: err}
	}
	if token != "" {
		req.Header.Set(backendHealthTokenHeader, token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return backendHealthProbe{Err: err}
	}
	defer resp.Body.Close()

	probe := backendHealthProbe{StatusCode: resp.StatusCode}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, backendHealthMaxBytes))
	if err != nil {
		return probe
	}
	var body struct {
		Status     string          `json:"status"`
		Components json.RawMessage `json:"components"`
	}
	if json.Unmarshal(raw, &body) != nil {
		return probe
	}
	probe.Status = body.Status
	if len(body.Components) == 0 || string(body.Components) == "null" {
		return probe
	}
	var rows []backendHealthComponent
	if json.Unmarshal(body.Components, &rows) != nil {
		return probe
	}
	probe.Components = rows
	probe.HasComponents = true
	return probe
}

// backendHealthReadiness turns one probe into the healthy flag and the reason for the
// backend row. A 503 whose body says starting is still starting. A 3xx is never
// healthy: redirects are not followed, so that response is not the health body.
// Any other status below 500 counts as healthy, as before.
func backendHealthReadiness(probe backendHealthProbe) (bool, string) {
	switch {
	case probe.Err != nil:
		return false, fmt.Sprintf("health endpoint unreachable: %v", probe.Err)
	case probe.StatusCode == http.StatusServiceUnavailable && probe.Status == backendHealthStartingStatus:
		return false, "backend starting (health endpoint HTTP 503)"
	case probe.StatusCode >= 300 && probe.StatusCode < 400:
		return false, fmt.Sprintf("health endpoint returned HTTP %d, redirect not followed", probe.StatusCode)
	default:
		return probe.StatusCode < 500, fmt.Sprintf("health endpoint returned HTTP %d", probe.StatusCode)
	}
}

// backendRowReadinessState maps a backend row state to a readiness state. An unknown
// state is not an observation, so it reports false and the row is skipped.
func backendRowReadinessState(state string) (ReadinessState, bool) {
	switch state {
	case "pending":
		return ReadinessPending, true
	case "starting":
		return ReadinessStarting, true
	case "ready":
		return ReadinessReady, true
	case "degraded":
		return ReadinessDegraded, true
	case "disabled":
		return ReadinessDisabled, true
	}
	return "", false
}

// readinessRequiredFor returns the launcher's required policy for a row name. A name
// outside the declared dependency list is optional. The backend's own required flag
// is not used, because the backend always sends false.
func readinessRequiredFor(name string) bool {
	for _, exp := range readinessExpectedComponents {
		if exp.Name == name {
			return exp.Required
		}
	}
	return false
}

// observeBackendComponents feeds the backend's privileged rows into the readiness
// tracker. A row with a malformed name or an unknown state is skipped. The tracker
// logs only real transitions, so a repeated identical row is silent. It returns the
// number of rows observed.
func observeBackendComponents(t *readinessTracker, rows []backendHealthComponent) int {
	observed := 0
	for _, row := range rows {
		if !backendComponentNamePattern.MatchString(row.Component) {
			continue
		}
		state, ok := backendRowReadinessState(row.State)
		if !ok {
			continue
		}
		name := row.Component
		if mapped, ok := backendComponentReadinessNames[name]; ok {
			name = mapped
		}
		reason := "backend state " + row.State
		if row.Reason != "" {
			reason += ": " + row.Reason
		}
		if err := t.Observe(name, readinessRequiredFor(name), state, reason); err == nil {
			observed++
		}
	}
	return observed
}
