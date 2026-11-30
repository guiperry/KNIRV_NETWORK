package models

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"knirvmodels/pkg/evidence"
)

// An ingest body over the 64 MiB route cap is refused, and nothing is written.
func TestIngestRouteRefusesBodyOverTheCap(t *testing.T) {
	h, srv := emptyIndexedHasher(t)
	defer srv.Close()
	base := srv.URL + "/models/hasher"
	big := `{"tier":"reference","docs":[{"text":"` + strings.Repeat("a", maxIngestBody) + `"}]}`
	code, out := ingestPost(t, base+"/index/ingest", map[string]string{PrivilegeHeader: operatorHdr}, big)
	if code != http.StatusBadRequest {
		t.Fatalf("body over the cap: want 400, got %d", code)
	}
	// The refusal must be the body cap itself, not the per-document limit that follows it.
	if msg, _ := out["error"].(string); !strings.Contains(msg, "request body too large") {
		t.Fatalf("body over the cap refused for another reason: %q", msg)
	}
	ix, err := h.Index()
	if err != nil {
		t.Fatal(err)
	}
	if ix.Status().Spans != 0 {
		t.Fatal("a refused oversize body still wrote spans")
	}
}

// A single document over evidence.MaxDocBytes is a client error, not a 500.
func TestIngestRouteRefusesADocumentOverTheLimit(t *testing.T) {
	_, srv := emptyIndexedHasher(t)
	defer srv.Close()
	body := `{"tier":"reference","docs":[{"text":"` + strings.Repeat("a", evidence.MaxDocBytes+1) + `"}]}`
	code, out := ingestPost(t, srv.URL+"/models/hasher/index/ingest", map[string]string{PrivilegeHeader: operatorHdr}, body)
	if code != http.StatusBadRequest {
		t.Fatalf("document over the limit: want 400, got %d %v", code, out)
	}
}

// A write that fails inside the index must not return the filesystem path to the caller.
// The failure is forced by a regular file where the index's batches directory must go.
func TestIngestRouteWriteFailureReturnsNoPath(t *testing.T) {
	dir := t.TempDir()
	h := NewHasher(nil)
	h.UseIndex(dir, "")
	mux := http.NewServeMux()
	h.Mount(mux, "/models/hasher")
	srv := httptest.NewServer(mux)
	defer srv.Close()
	base := srv.URL + "/models/hasher"

	if code, _ := ingestPost(t, base+"/index/search", nil, `{"text":"warm the handle"}`); code != http.StatusOK {
		t.Fatalf("search to open the index: %d", code)
	}
	// "batches" is the index's internal batch directory name.
	if err := os.WriteFile(filepath.Join(dir, "batches"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	batch := `{"tier":"reference","docs":[{"text":"Mount Everest is 8849 metres high.","url":"https://example.org/e"}]}`
	code, out := ingestPost(t, base+"/index/ingest", map[string]string{PrivilegeHeader: operatorHdr}, batch)
	if code != http.StatusInternalServerError {
		t.Fatalf("forced write failure: want 500, got %d %v", code, out)
	}
	if out["error"] != "evidence index write failed" {
		t.Fatalf("error text: want the fixed text, got %q", out["error"])
	}
	b, _ := json.Marshal(out)
	if strings.Contains(string(b), dir) {
		t.Fatalf("the response leaks a filesystem path: %s", b)
	}
}

// GET /index/verify reports the snapshots checked and none corrupt on a healthy index.
func TestIndexVerifyRouteReportsChecked(t *testing.T) {
	_, srv := emptyIndexedHasher(t)
	defer srv.Close()
	base := srv.URL + "/models/hasher"
	batch := `{"tier":"reference","docs":[{"text":"Mount Everest is 8849 metres high.","url":"https://example.org/e"}]}`
	if code, out := ingestPost(t, base+"/index/ingest", map[string]string{PrivilegeHeader: operatorHdr}, batch); code != http.StatusOK {
		t.Fatalf("ingest: %d %v", code, out)
	}
	resp, err := http.Get(base + "/index/verify")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var v struct {
		Checked int      `json:"checked"`
		Corrupt []string `json:"corrupt"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&v) != nil {
		t.Fatalf("verify: status %d", resp.StatusCode)
	}
	if v.Checked == 0 || len(v.Corrupt) != 0 {
		t.Fatalf("verify: checked=%d corrupt=%v", v.Checked, v.Corrupt)
	}
}
