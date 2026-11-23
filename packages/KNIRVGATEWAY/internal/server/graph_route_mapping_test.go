package server

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/config"
)

// recordedGraphRequest is one request that reached the fake KNIRVGRAPH socket.
type recordedGraphRequest struct {
	Method string
	Path   string
	Query  string
}

// startFakeGraphSocket serves HTTP on a Unix socket and records every request.
// The socket lives in a short temp dir (Unix socket paths are length-limited).
func startFakeGraphSocket(t *testing.T) (string, func() []recordedGraphRequest) {
	t.Helper()
	dir, err := os.MkdirTemp("", "gwq82")
	if err != nil {
		t.Fatalf("mkdtemp: %v", err)
	}
	sock := filepath.Join(dir, "g.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		os.RemoveAll(dir)
		t.Fatalf("listen unix: %v", err)
	}

	var mu sync.Mutex
	var seen []recordedGraphRequest
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, recordedGraphRequest{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery})
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		io.WriteString(w, "ok")
	})}
	go srv.Serve(ln)

	t.Cleanup(func() {
		srv.Close()
		os.RemoveAll(dir)
	})

	snapshot := func() []recordedGraphRequest {
		mu.Lock()
		defer mu.Unlock()
		out := make([]recordedGraphRequest, len(seen))
		copy(out, seen)
		return out
	}
	return sock, snapshot
}

// TestGraphRouteMappingToKNIRVGraphSocket checks the public /api/graph mapping,
// the legacy aliases, and the flat /graph redirect against a fake socket.
func TestGraphRouteMappingToKNIRVGraphSocket(t *testing.T) {
	sock, seen := startFakeGraphSocket(t)
	s := testServer(&config.Config{GraphSocketPath: sock, Port: 8888})
	ts := httptest.NewServer(s.router)
	defer ts.Close()

	// Each case sends one request and expects exactly one upstream request.
	mapCases := []struct {
		name       string
		method     string
		publicPath string
		wantPath   string
		wantQuery  string
	}{
		{"canonical GET", http.MethodGet, "/api/graph/errors/commit", "/graph/errors/commit", ""},
		{"canonical POST keeps method", http.MethodPost, "/api/graph/errors/commit", "/graph/errors/commit", ""},
		{"canonical keeps query", http.MethodGet, "/api/graph/errors?state=open&x=1", "/graph/errors", "state=open&x=1"},
		{"canonical health", http.MethodGet, "/api/graph/health", "/graph/health", ""},
		{"legacy doubled prefix", http.MethodGet, "/api/graph/graph/heads", "/graph/heads", ""},
		{"legacy nrv alias", http.MethodGet, "/api/graph/nrv/errors", "/nrv/errors", ""},
	}

	for _, tc := range mapCases {
		t.Run(tc.name, func(t *testing.T) {
			before := len(seen())
			req, err := http.NewRequest(tc.method, ts.URL+tc.publicPath, nil)
			if err != nil {
				t.Fatalf("new request: %v", err)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("%s %s: %v", tc.method, tc.publicPath, err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("%s %s: status %d, want 200", tc.method, tc.publicPath, resp.StatusCode)
			}
			got := seen()
			if len(got) != before+1 {
				t.Fatalf("upstream requests: got %d new, want 1", len(got)-before)
			}
			last := got[len(got)-1]
			if last.Method != tc.method || last.Path != tc.wantPath || last.Query != tc.wantQuery {
				t.Errorf("upstream got %s %s?%s, want %s %s?%s",
					last.Method, last.Path, last.Query, tc.method, tc.wantPath, tc.wantQuery)
			}
		})
	}

	// Flat /graph/* must redirect (301) to the canonical /api/graph/* path, and
	// following the redirect must reach the correct socket route.
	redirectCases := []struct {
		name         string
		flat         string
		wantLocation string
		wantUpstream string
	}{
		{"flat commit route", "/graph/errors/commit", "/api/graph/errors/commit", "/graph/errors/commit"},
		{"flat with query", "/graph/nodes?x=1", "/api/graph/nodes?x=1", "/graph/nodes"},
	}

	noRedirect := noRedirectClient()
	for _, tc := range redirectCases {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := noRedirect.Get(ts.URL + tc.flat)
			if err != nil {
				t.Fatalf("GET %s: %v", tc.flat, err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusMovedPermanently {
				t.Fatalf("GET %s: status %d, want 301", tc.flat, resp.StatusCode)
			}
			if loc := resp.Header.Get("Location"); loc != tc.wantLocation {
				t.Fatalf("GET %s: Location %q, want %q", tc.flat, loc, tc.wantLocation)
			}

			before := len(seen())
			followResp, err := http.Get(ts.URL + tc.wantLocation)
			if err != nil {
				t.Fatalf("follow %s: %v", tc.wantLocation, err)
			}
			followResp.Body.Close()
			if followResp.StatusCode != http.StatusOK {
				t.Fatalf("follow %s: status %d, want 200 (redirect target must not 404)", tc.wantLocation, followResp.StatusCode)
			}
			got := seen()
			if len(got) != before+1 || got[len(got)-1].Path != tc.wantUpstream {
				t.Errorf("after following redirect, upstream path = %v, want %s", got[before:], tc.wantUpstream)
			}
		})
	}
}
