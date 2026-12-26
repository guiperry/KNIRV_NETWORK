package network

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/locator"
)

// doJSONAs is doJSON plus the caller's Cortex header used by owner-scoped idea reads.
func doJSONAs(t *testing.T, h http.Handler, method, path, token, cortex string, body interface{}) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("X-KNIRV-Internal-Token", token)
	}
	if cortex != "" {
		req.Header.Set("X-KNIRV-Cortex-ID", cortex)
		// T-348: every idea call carries a Stem. Tests use one Stem per Cortex unless they
		// set their own via doJSONAsStem.
		req.Header.Set("X-KNIRV-Stem-ID", "stem-"+cortex)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// TestPersonalStemNeverSeesWorkIdea is the Story 4 acceptance check: a work
// idea captured for the work Cortex is invisible to the personal Cortex's Stem,
// both in the list and by ID.
func TestPersonalStemNeverSeesWorkIdea(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "secret")
	h := contextIdeaRouter(t, true)
	rec := doJSONAs(t, h, "POST", "/graph/ideas", "secret", "cortex-work", map[string]interface{}{
		"idea_type": "feature", "description": "Work-only retry queue", "submitted_by": "cortex-work",
		"repo_path": "/home/dev/work/app", "visibility": "private",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create work idea: %d %s", rec.Code, rec.Body.String())
	}
	var work locator.IdeaWire
	_ = json.Unmarshal(rec.Body.Bytes(), &work)

	var list []locator.IdeaWire
	lr := doJSONAs(t, h, "GET", "/graph/ideas", "secret", "cortex-personal", nil)
	if lr.Code != http.StatusOK {
		t.Fatalf("personal list: %d", lr.Code)
	}
	_ = json.Unmarshal(lr.Body.Bytes(), &list)
	if len(list) != 0 {
		t.Fatalf("personal Stem saw %d ideas, want 0", len(list))
	}
	if rec := doJSONAs(t, h, "GET", "/graph/ideas/"+work.ID, "secret", "cortex-personal", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("personal Stem read work idea by id: %d", rec.Code)
	}
	var mine []locator.IdeaWire
	_ = json.Unmarshal(doJSONAs(t, h, "GET", "/graph/ideas", "secret", "cortex-work", nil).Body.Bytes(), &mine)
	if len(mine) != 1 || mine[0].ID != work.ID || mine[0].OwnerCortexID != "cortex-work" || mine[0].RepoPath != "/home/dev/work/app" || mine[0].Visibility != "private" {
		t.Fatalf("owner list wrong: %+v", mine)
	}
}

func TestIdeaReadsRefuseAnonymousAndUnnamedCallers(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "secret")
	h := contextIdeaRouter(t, true)
	if rec := doJSON(t, h, "GET", "/graph/ideas", "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous list must be refused, got %d", rec.Code)
	}
	if rec := doJSON(t, h, "GET", "/graph/ideas", "secret", nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("list without cortex must be refused, got %d", rec.Code)
	}
}

func TestIdeaCreateRequiresOwnerAndValidVisibility(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "secret")
	h := contextIdeaRouter(t, true)
	if rec := doJSON(t, h, "POST", "/graph/ideas", "secret", map[string]interface{}{"idea_type": "asset", "description": "x"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("ownerless idea must be refused, got %d", rec.Code)
	}
	if rec := doJSONAs(t, h, "POST", "/graph/ideas", "secret", "c1", map[string]interface{}{"idea_type": "asset", "description": "x", "submitted_by": "c1", "visibility": "world"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad visibility must be refused, got %d", rec.Code)
	}
	rec := doJSONAs(t, h, "POST", "/graph/ideas", "secret", "c1", map[string]interface{}{"idea_type": "asset", "description": "x", "submitted_by": "c1"})
	var n locator.IdeaWire
	_ = json.Unmarshal(rec.Body.Bytes(), &n)
	if rec.Code != http.StatusCreated || n.Visibility != "private" || n.OwnerCortexID != "c1" {
		t.Fatalf("default must be private and owned: %d %+v", rec.Code, n)
	}
}
