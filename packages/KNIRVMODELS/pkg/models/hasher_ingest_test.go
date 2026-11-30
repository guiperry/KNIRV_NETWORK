package models

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"knirvmodels/pkg/evidence"
)

// emptyIndexedHasher is a daemon with an empty index in a temp dir, served over httptest.
func emptyIndexedHasher(t *testing.T) (*Hasher, *httptest.Server) {
	t.Helper()
	h := NewHasher(nil)
	h.UseIndex(t.TempDir(), "")
	mux := http.NewServeMux()
	h.Mount(mux, "/models/hasher")
	return h, httptest.NewServer(mux)
}

func ingestPost(t *testing.T, url string, hdr map[string]string, body string) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

const operatorHdr = "operator"

// The F2 case: a fact written through the daemon is visible to the next search on the
// daemon's own handle, with the structured fact flag set.
func TestIngestRouteIsVisibleToTheNextSearchOnTheSameHandle(t *testing.T) {
	h, srv := emptyIndexedHasher(t)
	defer srv.Close()
	base := srv.URL + "/models/hasher"

	// Open the handle first, so a stale-handle failure would show here.
	if code, _ := ingestPost(t, base+"/index/search", nil, `{"text":"Mount Everest height"}`); code != http.StatusOK {
		t.Fatalf("search before ingest: %d", code)
	}
	batch := `{"tier":"reference","docs":[{"text":"Mount Everest — height: 8849 metres.","url":"https://example.org/everest",` +
		`"facts":[{"subject":"Mount Everest","property":"height","value":"8849 metres"}]}]}`
	code, out := ingestPost(t, base+"/index/ingest", map[string]string{PrivilegeHeader: operatorHdr}, batch)
	if code != http.StatusOK || out["docs"].(float64) != 1 {
		t.Fatalf("ingest: %d %v", code, out)
	}
	code, res := ingestPost(t, base+"/index/search", nil, `{"text":"Mount Everest height","subject":"Mount Everest","property":"height","k":5}`)
	if code != http.StatusOK {
		t.Fatalf("search after ingest: %d %v", code, res)
	}
	hits, _ := res["hits"].([]any)
	fact := false
	for _, x := range hits {
		if m, ok := x.(map[string]any); ok && m["fact"] == true {
			fact = true
		}
	}
	if !fact {
		t.Fatalf("the daemon's handle did not see the fact it just wrote: %v", res)
	}
	ix, err := h.Index()
	if err != nil {
		t.Fatal(err)
	}
	if got := ix.Status().Spans; got == 0 {
		t.Fatalf("daemon status shows no spans after ingest")
	}
}

func TestIngestRouteRefusesCallersWithoutOperatorPrivilege(t *testing.T) {
	h, srv := emptyIndexedHasher(t)
	defer srv.Close()
	body := `{"tier":"reference","docs":[{"text":"A plain user tries to write this."}]}`
	if code, _ := ingestPost(t, srv.URL+"/models/hasher/index/ingest", nil, body); code != http.StatusForbidden {
		t.Fatalf("a caller with no privilege header wrote the index: %d", code)
	}
	if code, _ := ingestPost(t, srv.URL+"/models/hasher/index/ingest", map[string]string{PrivilegeHeader: "user"}, body); code != http.StatusForbidden {
		t.Fatalf("a user-privilege caller wrote the index: %d", code)
	}
	ix, _ := h.Index()
	if got := ix.Status().Spans; got != 0 {
		t.Fatalf("refused writes still changed the index: %d spans", got)
	}
}

func TestIngestRouteOnlyAcceptsReferenceAndUserTiers(t *testing.T) {
	_, srv := emptyIndexedHasher(t)
	defer srv.Close()
	hdr := map[string]string{PrivilegeHeader: operatorHdr}
	for _, tier := range []string{"quarantine", "ontology", "bogus"} {
		body := fmt.Sprintf(`{"tier":%q,"docs":[{"text":"x","url":"https://example.org/x","revision":"v1"}]}`, tier)
		if code, out := ingestPost(t, srv.URL+"/models/hasher/index/ingest", hdr, body); code != http.StatusBadRequest {
			t.Fatalf("tier %s accepted by /index/ingest: %d %v", tier, code, out)
		}
	}
	if code, _ := ingestPost(t, srv.URL+"/models/hasher/index/ingest", hdr, `{"tier":"reference","docs":[]}`); code != http.StatusBadRequest {
		t.Fatalf("empty batch accepted: %d", code)
	}
}

func TestIngestRouteUserTierNeedsATenantAndScopesIt(t *testing.T) {
	_, srv := emptyIndexedHasher(t)
	defer srv.Close()
	hdr := map[string]string{PrivilegeHeader: operatorHdr}
	code, out := ingestPost(t, srv.URL+"/models/hasher/index/ingest", hdr, `{"tier":"user","docs":[{"text":"Acme note."}]}`)
	if code != http.StatusBadRequest || !strings.Contains(fmt.Sprint(out["error"]), "tenant is required") {
		t.Fatalf("a user-tier batch without a tenant: want 400 naming the tenant, got %d %v", code, out)
	}
	if code, _ := ingestPost(t, srv.URL+"/models/hasher/index/ingest", hdr, `{"tier":"user","tenant":"acme","docs":[{"text":"Acme note: Kestrel base camp opens 2027."}]}`); code != http.StatusOK {
		t.Fatalf("acme user note: %d", code)
	}
	search := func(tenant string) int {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/models/hasher/index/search", strings.NewReader(`{"text":"Kestrel base camp"}`))
		if tenant != "" {
			req.Header.Set(TenantHeader, tenant)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var r evidence.Result
		json.NewDecoder(resp.Body).Decode(&r)
		return len(r.Hits)
	}
	if n := search("acme"); n != 1 {
		t.Fatalf("acme cannot see its own note: %d hits", n)
	}
	if n := search("globex"); n != 0 {
		t.Fatalf("globex saw acme's note: %d hits", n)
	}
}

func TestIngestRouteMethodAndIndexAvailability(t *testing.T) {
	_, srv := emptyIndexedHasher(t)
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/models/hasher/index/ingest")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET on /index/ingest: %d", resp.StatusCode)
	}

	bare := NewHasher(nil)
	mux := http.NewServeMux()
	bare.Mount(mux, "/models/hasher")
	srv2 := httptest.NewServer(mux)
	defer srv2.Close()
	code, _ := ingestPost(t, srv2.URL+"/models/hasher/index/ingest", map[string]string{PrivilegeHeader: operatorHdr}, `{"tier":"reference","docs":[{"text":"x"}]}`)
	if code != http.StatusServiceUnavailable {
		t.Fatalf("no index configured: %d", code)
	}
}

// Concurrent batches and searches on the one handle: no lost batch, no race (run with -race).
func TestIngestRouteConcurrentBatchesAndSearches(t *testing.T) {
	h, srv := emptyIndexedHasher(t)
	defer srv.Close()
	const writers, perWriter = 4, 5
	var wg sync.WaitGroup
	errs := make(chan string, writers*perWriter*2)
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < perWriter; i++ {
				body := fmt.Sprintf(`{"tier":"reference","docs":[{"text":"Writer %d batch %d reports the Alder range is %d metres high.","url":"https://example.org/%d/%d"}]}`, w, i, 1000+w*10+i, w, i)
				if code, out := ingestPost(t, srv.URL+"/models/hasher/index/ingest", map[string]string{PrivilegeHeader: operatorHdr}, body); code != http.StatusOK {
					errs <- fmt.Sprintf("ingest %d/%d: %d %v", w, i, code, out)
				}
				if code, _ := ingestPost(t, srv.URL+"/models/hasher/index/search", nil, `{"text":"Alder range metres"}`); code != http.StatusOK {
					errs <- fmt.Sprintf("search %d/%d: %d", w, i, code)
				}
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Error(e)
	}
	ix, err := h.Index()
	if err != nil {
		t.Fatal(err)
	}
	if got := ix.Status().Spans; got != writers*perWriter {
		t.Fatalf("spans = %d, want %d: a batch was lost", got, writers*perWriter)
	}
}
