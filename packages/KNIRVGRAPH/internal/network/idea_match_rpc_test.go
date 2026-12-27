package network

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// T-349 I3 HTTP checks: owner-scoped match, header rules, cross-Stem flag, symbol caps.

func createIdeaForTest(t *testing.T, h http.Handler, cortex, stem, repo string) {
	t.Helper()
	body := ideaBody(cortex)
	body["repo_path"] = repo
	body["visibility"] = "private"
	rec := doIdeaCall(t, h, "POST", "/graph/ideas", cortex, stem, body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create idea: %d %s", rec.Code, rec.Body.String())
	}
}

func matchCount(t *testing.T, rec *httptest.ResponseRecorder) int {
	t.Helper()
	var out struct {
		Matches []json.RawMessage `json:"matches"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode match: %v %s", err, rec.Body.String())
	}
	return len(out.Matches)
}

func TestMatchEndpointOwnerScoped(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "secret")
	h := contextIdeaRouter(t, true)
	createIdeaForTest(t, h, "cortex-a", "stem-s1", "/home/dev/app")

	rec := doIdeaCall(t, h, "GET", "/graph/ideas/match?repo=/home/dev/app", "cortex-b", "stem-s1", nil)
	if rec.Code != http.StatusOK || matchCount(t, rec) != 0 {
		t.Fatalf("other owner saw a match: %d %s", rec.Code, rec.Body.String())
	}
	rec = doIdeaCall(t, h, "GET", "/graph/ideas/match?repo=/home/dev/app", "cortex-a", "stem-s1", nil)
	if rec.Code != http.StatusOK || matchCount(t, rec) != 1 {
		t.Fatalf("owner match: %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"needs_owner_confirmation":true`) {
		t.Fatalf("match must need owner confirmation: %s", rec.Body.String())
	}
}

func TestMatchRepoParentRuleAtBoundary(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "secret")
	h := contextIdeaRouter(t, true)
	createIdeaForTest(t, h, "cortex-a", "stem-s1", "/home/dev/app")
	for repo, want := range map[string]int{"/home/dev/app/sub": 1, "/home/dev/apps": 0} {
		rec := doIdeaCall(t, h, "GET", "/graph/ideas/match?repo="+repo, "cortex-a", "stem-s1", nil)
		if rec.Code != http.StatusOK || matchCount(t, rec) != want {
			t.Fatalf("repo %s: want %d, got %d (%s)", repo, want, matchCount(t, rec), rec.Body.String())
		}
	}
}

func TestMatchRequiresCortexHeader(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "secret")
	h := contextIdeaRouter(t, true)
	rec := doIdeaCall(t, h, "GET", "/graph/ideas/match?repo=/home/dev/app", "", "stem-s1", nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("match without Cortex header: %d %s", rec.Code, rec.Body.String())
	}
}

func TestMatchRequiresStemHeader(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "secret")
	h := contextIdeaRouter(t, true)
	rec := doIdeaCall(t, h, "GET", "/graph/ideas/match?repo=/home/dev/app", "cortex-a", "", nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("match without Stem header: %d %s", rec.Code, rec.Body.String())
	}
}

func TestIdeaGetRequiresStemHeader(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "secret")
	h := contextIdeaRouter(t, true)
	rec := doIdeaCall(t, h, "GET", "/graph/ideas/anything", "cortex-a", "", nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("get without Stem header: %d %s", rec.Code, rec.Body.String())
	}
}

func TestMatchMarksSemanticOffWithoutProvider(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "secret")
	h := contextIdeaRouter(t, true)
	rec := doIdeaCall(t, h, "GET", "/graph/ideas/match?repo=/home/dev/app", "cortex-a", "stem-s1", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"semantic":false`) {
		t.Fatalf("semantic must be reported false without a provider: %d %s", rec.Code, rec.Body.String())
	}
}

func TestIdeaCrossStemHeaderExactOne(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "secret")
	h := contextIdeaRouter(t, true)
	createIdeaForTest(t, h, "cortex-a", "stem-s1", "/home/dev/app")

	list := func(flag string) int {
		req := httptest.NewRequest("GET", "/graph/ideas/match?repo=/home/dev/app", nil)
		req.Header.Set("X-KNIRV-Internal-Token", "secret")
		req.Header.Set("X-KNIRV-Cortex-ID", "cortex-a")
		req.Header.Set("X-KNIRV-Stem-ID", "stem-s2")
		if flag != "" {
			req.Header.Set("X-KNIRV-Cross-Stem", flag)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("match with flag %q: %d %s", flag, rec.Code, rec.Body.String())
		}
		return matchCount(t, rec)
	}
	for _, flag := range []string{"", "0", "true", "1 ", " 1", "yes"} {
		if n := list(flag); n != 0 {
			t.Fatalf("flag %q widened the read (%d matches)", flag, n)
		}
	}
	if n := list("1"); n != 1 {
		t.Fatalf("flag 1 must widen to the owner's other Stem, got %d", n)
	}
}

func TestMatchSymbolCaps(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "secret")
	h := contextIdeaRouter(t, true)
	many := make([]string, 65)
	for i := range many {
		many[i] = fmt.Sprintf("sym%d", i)
	}
	rec := doIdeaCall(t, h, "GET", "/graph/ideas/match?repo=/home/dev/app&symbols="+strings.Join(many, ","), "cortex-a", "stem-s1", nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("65 symbols accepted: %d", rec.Code)
	}
	long := strings.Repeat("x", 257)
	rec = doIdeaCall(t, h, "GET", "/graph/ideas/match?repo=/home/dev/app&symbols="+long, "cortex-a", "stem-s1", nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("257-byte symbol accepted: %d", rec.Code)
	}
}
