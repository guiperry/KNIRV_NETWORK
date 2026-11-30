package models

import (
	"bytes"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"knirvmodels/pkg/evidence"
	"knirvmodels/pkg/livesearch"
)

// A failed index write is a 500 with a fixed text, and the daemon log carries only the
// error class: never the filesystem path of the index, never the document text.
func TestIndexWriteFailureLogCarriesNoPathOrText(t *testing.T) {
	dir := t.TempDir()
	h := NewHasher(nil)
	h.UseIndex(dir, "")
	mux := http.NewServeMux()
	h.Mount(mux, "/models/hasher")
	srv := httptest.NewServer(mux)
	defer srv.Close()

	if _, err := h.Index(); err != nil {
		t.Fatal(err)
	}
	// A directory where the ledger file belongs makes the batch's final append fail, after
	// the segment is written, with an error that names the ledger's path.
	ledger := filepath.Join(dir, "evidence_writes.jsonl")
	if err := os.Mkdir(ledger, 0o750); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(prev)

	const secretText = "Mount Everest is 8849 metres high."
	body := `{"tier":"reference","docs":[{"text":"` + secretText + `","url":"https://example.org/e"}]}`
	code, out := ingestPost(t, srv.URL+"/models/hasher/index/ingest", map[string]string{PrivilegeHeader: operatorHdr}, body)
	if code != http.StatusInternalServerError {
		t.Fatalf("ledger write failure: want 500, got %d %v", code, out)
	}
	logged := buf.String()
	if !strings.Contains(logged, "HASHER: index ingest failed") {
		t.Fatalf("no ingest failure line in the log: %q", logged)
	}
	if strings.Contains(logged, dir) || strings.Contains(logged, ledger) {
		t.Fatalf("log line carries a filesystem path: %q", logged)
	}
	if strings.Contains(logged, "Everest") || strings.Contains(logged, secretText) {
		t.Fatalf("log line carries document text: %q", logged)
	}
}

// A failed live-retriever build is reported as a class. The build error can include the
// index directory, but that operational detail must not escape through the daemon log.
func TestLiveBuildFailureLogCarriesNoRawError(t *testing.T) {
	dir := t.TempDir()
	h := NewHasher(nil)
	h.UseIndex(dir, "")
	raw := fmt.Errorf("live retriever source unavailable at %s", dir)
	h.UseLive(func(_ *evidence.Index, _ string) (*livesearch.Retriever, error) {
		return nil, raw
	})

	var buf bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(previous)
	if _, err := h.Retriever(); !errors.Is(err, errLiveUnavailable) {
		t.Fatalf("live build failure: want errLiveUnavailable, got %v", err)
	}
	logged := buf.String()
	if !strings.Contains(logged, "HASHER: live lookup build failed") {
		t.Fatalf("no live-build failure line in log: %q", logged)
	}
	if strings.Contains(logged, raw.Error()) || strings.Contains(logged, dir) {
		t.Fatalf("live-build log carries raw error details: %q", logged)
	}
}

// /index/verify answers GET only; any other method is refused.
func TestIndexVerifyRouteRefusesOtherMethods(t *testing.T) {
	_, srv := emptyIndexedHasher(t)
	defer srv.Close()
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		req, err := http.NewRequest(m, srv.URL+"/models/hasher/index/verify", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusMethodNotAllowed {
			t.Fatalf("%s /index/verify: want 405, got %d", m, resp.StatusCode)
		}
	}
}
