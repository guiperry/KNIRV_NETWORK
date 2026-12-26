package network

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/locator"
)

// idea_create_headers_test.go: T-348 / design §3.1, v2-a, R3: create-header rules and
// Stem-partition reads for ideas.

func doIdeaCall(t *testing.T, h http.Handler, method, path, cortex, stem string, body interface{}) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-KNIRV-Internal-Token", "secret")
	if cortex != "" {
		req.Header.Set("X-KNIRV-Cortex-ID", cortex)
	}
	if stem != "" {
		req.Header.Set("X-KNIRV-Stem-ID", stem)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func ideaBody(owner string) map[string]interface{} {
	return map[string]interface{}{"idea_type": "feature", "description": "stem partition idea", "submitted_by": owner}
}

func TestIdeaCreateCortexHeaderMismatchRefused(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "secret")
	h := contextIdeaRouter(t, true)
	rec := doIdeaCall(t, h, "POST", "/graph/ideas", "cortex-b", "stem-s1", ideaBody("cortex-a"))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("cortex mismatch create accepted: %d %s", rec.Code, rec.Body.String())
	}
}

func TestIdeaCreateStemHeaderMismatchRefused(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "secret")
	h := contextIdeaRouter(t, true)
	body := ideaBody("cortex-a")
	body["captured_by_stem_id"] = "stem-s2"
	rec := doIdeaCall(t, h, "POST", "/graph/ideas", "cortex-a", "stem-s1", body)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("stem mismatch create accepted: %d %s", rec.Code, rec.Body.String())
	}
}

func TestIdeaCreateRequiresStemHeader(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "secret")
	h := contextIdeaRouter(t, true)
	if rec := doIdeaCall(t, h, "POST", "/graph/ideas", "cortex-a", "", ideaBody("cortex-a")); rec.Code != http.StatusBadRequest {
		t.Fatalf("create without Stem header: %d", rec.Code)
	}
}

func TestIdeaReadStemPartition(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "secret")
	h := contextIdeaRouter(t, true)
	rec := doIdeaCall(t, h, "POST", "/graph/ideas", "cortex-a", "stem-s1", ideaBody("cortex-a"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create on s1: %d %s", rec.Code, rec.Body.String())
	}
	var made locator.IdeaWire
	_ = json.Unmarshal(rec.Body.Bytes(), &made)
	if made.CapturedByStemID != "stem-s1" {
		t.Fatalf("captured_by_stem_id %q, want stem-s1", made.CapturedByStemID)
	}

	var own []locator.IdeaWire
	_ = json.Unmarshal(doIdeaCall(t, h, "GET", "/graph/ideas", "cortex-a", "stem-s1", nil).Body.Bytes(), &own)
	if len(own) != 1 {
		t.Fatalf("own stem list: %d", len(own))
	}
	var other []locator.IdeaWire
	_ = json.Unmarshal(doIdeaCall(t, h, "GET", "/graph/ideas", "cortex-a", "stem-s2", nil).Body.Bytes(), &other)
	if len(other) != 0 {
		t.Fatalf("other stem of the same cortex saw %d ideas", len(other))
	}
	if rec := doIdeaCall(t, h, "GET", "/graph/ideas/"+made.ID, "cortex-a", "stem-s2", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("other stem read idea by id: %d", rec.Code)
	}
	if rec := doIdeaCall(t, h, "GET", "/graph/ideas/"+made.ID, "cortex-a", "", nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("read without Stem header: %d", rec.Code)
	}
}
