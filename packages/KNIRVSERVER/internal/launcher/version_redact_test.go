package launcher

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

// versionRedactGet runs the real handleVersion through a gin router for one request.
func versionRedactGet(t *testing.T, app *ServerApp, target string, headers map[string]string) map[string]any {
	t.Helper()
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.GET("/version", app.handleVersion)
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

func assertVersionRedacted(t *testing.T, body map[string]any, label string) {
	t.Helper()
	if len(body) != 0 {
		t.Fatalf("%s: unauthenticated /version body has keys %v, want none", label, body)
	}
}

func TestVersionUnauthenticatedGetsEmptyBody(t *testing.T) {
	app := healthRedactTestApp(t)
	assertVersionRedacted(t, versionRedactGet(t, app, "/version", nil), "no credentials")
}

func TestVersionRedactsWrongAndEmptyTokens(t *testing.T) {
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
		assertVersionRedacted(t, versionRedactGet(t, app, "/version", headers), label)
	}
}

func TestVersionTokenInQueryStringRedacted(t *testing.T) {
	app := healthRedactTestApp(t)
	for _, target := range []string{
		"/version?X-KNIRV-Internal-Token=" + healthRedactTestToken,
		"/version?token=" + healthRedactTestToken,
	} {
		assertVersionRedacted(t, versionRedactGet(t, app, target, nil), target)
	}
}

func TestVersionEmptyConfiguredTokenNeverMatches(t *testing.T) {
	app := healthRedactTestApp(t)
	app.internalAuthToken = ""
	assertVersionRedacted(t, versionRedactGet(t, app, "/version", map[string]string{"X-KNIRV-Internal-Token": ""}), "empty configured token")
}

func TestVersionPrivilegedCallerGetsBuildIdentifiers(t *testing.T) {
	app := healthRedactTestApp(t)
	body := versionRedactGet(t, app, "/version", map[string]string{"X-KNIRV-Internal-Token": healthRedactTestToken})
	for _, k := range []string{"version", "build_time", "git_commit"} {
		if _, ok := body[k]; !ok {
			t.Fatalf("privileged /version missing %q: %v", k, body)
		}
	}
	if body["version"] != Version || body["build_time"] != BuildTime || body["git_commit"] != GitCommit {
		t.Fatalf("privileged /version values do not match package vars: %v", body)
	}
}

func TestVersionPrivilegedCallerTrimsHeader(t *testing.T) {
	app := healthRedactTestApp(t)
	body := versionRedactGet(t, app, "/version", map[string]string{"X-KNIRV-Internal-Token": "  " + healthRedactTestToken + "  "})
	if _, ok := body["version"]; !ok {
		t.Fatalf("padded correct token should get full /version body: %v", body)
	}
}
