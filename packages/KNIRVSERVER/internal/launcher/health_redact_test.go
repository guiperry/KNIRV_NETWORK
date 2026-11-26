package launcher

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

// healthRedactTestToken stands in for the launcher's internal auth token in the
// /health tests. The privileged caller presents it in X-KNIRV-Internal-Token.
const healthRedactTestToken = "health-redact-internal-token-0001"

// healthRedactFullKeys are the keys only a privileged /health caller may see.
var healthRedactFullKeys = []string{"version", "build_time", "git_commit", "deep_checks", "roles", "replication", "timestamp"}

// healthRedactGet runs the real handleHealth through a gin router for one request.
func healthRedactGet(t *testing.T, app *ServerApp, target string, headers map[string]string) map[string]any {
	t.Helper()
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.GET("/health", app.handleHealth)
	req := httptest.NewRequest(http.MethodGet, target, nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return body
}

func healthRedactTestApp(t *testing.T) *ServerApp {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("KNIRV_APP_DATA_DIR", dir)
	return &ServerApp{
		config:            &Config{BackendSocket: dir + "/backend.sock", GatewaySocket: dir + "/gateway.sock"},
		internalAuthToken: healthRedactTestToken,
	}
}

func assertRedacted(t *testing.T, body map[string]any, label string) {
	t.Helper()
	if len(body) != 1 {
		t.Fatalf("%s: body has %d keys, want only status: %v", label, len(body), body)
	}
	if s, ok := body["status"].(string); !ok || (s != "healthy" && s != "degraded") {
		t.Fatalf("%s: status = %v, want healthy or degraded", label, body["status"])
	}
	for _, k := range healthRedactFullKeys {
		if _, present := body[k]; present {
			t.Fatalf("%s: unauthenticated body leaks %q: %v", label, k, body)
		}
	}
}

func TestHealthUnauthenticatedGetsStatusOnly(t *testing.T) {
	app := healthRedactTestApp(t)
	assertRedacted(t, healthRedactGet(t, app, "/health", nil), "no credentials")
}

func TestHealthRedactsWrongAndEmptyTokens(t *testing.T) {
	app := healthRedactTestApp(t)
	cases := map[string]map[string]string{
		"wrong token":         {"X-KNIRV-Internal-Token": "not-the-token"},
		"empty header":        {"X-KNIRV-Internal-Token": ""},
		"whitespace header":   {"X-KNIRV-Internal-Token": "   "},
		"token prefix":        {"X-KNIRV-Internal-Token": healthRedactTestToken[:10]},
		"token with suffix":   {"X-KNIRV-Internal-Token": healthRedactTestToken + "x"},
		"bearer not accepted": {"Authorization": "Bearer " + healthRedactTestToken},
	}
	for label, headers := range cases {
		assertRedacted(t, healthRedactGet(t, app, "/health", headers), label)
	}
}

func TestHealthTokenInQueryStringRedacted(t *testing.T) {
	app := healthRedactTestApp(t)
	for _, target := range []string{
		"/health?X-KNIRV-Internal-Token=" + healthRedactTestToken,
		"/health?token=" + healthRedactTestToken,
	} {
		assertRedacted(t, healthRedactGet(t, app, target, nil), target)
	}
}

func TestHealthEmptyConfiguredTokenNeverMatches(t *testing.T) {
	app := healthRedactTestApp(t)
	app.internalAuthToken = ""
	// An empty configured token must not be matched by an empty header.
	assertRedacted(t, healthRedactGet(t, app, "/health", map[string]string{"X-KNIRV-Internal-Token": ""}), "empty config, empty header")
}

func TestHealthPrivilegedCallerGetsFullBody(t *testing.T) {
	app := healthRedactTestApp(t)
	body := healthRedactGet(t, app, "/health", map[string]string{"X-KNIRV-Internal-Token": healthRedactTestToken})
	for _, k := range append([]string{"status"}, healthRedactFullKeys...) {
		if _, present := body[k]; !present {
			t.Fatalf("privileged body missing %q: %v", k, body)
		}
	}
	if body["version"] != Version || body["git_commit"] != GitCommit || body["build_time"] != BuildTime {
		t.Fatalf("privileged body has wrong build identifiers: %v", body)
	}
}

func TestHealthPrivilegedCallerTrimsHeader(t *testing.T) {
	app := healthRedactTestApp(t)
	body := healthRedactGet(t, app, "/health", map[string]string{"X-KNIRV-Internal-Token": "  " + healthRedactTestToken + "  "})
	if _, present := body["git_commit"]; !present {
		t.Fatalf("padded internal token did not get the full body: %v", body)
	}
}
