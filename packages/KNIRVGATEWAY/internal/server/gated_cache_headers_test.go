package server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/config"
)

// gatedCacheToken is the gateway's internal token for this test only. It is a
// fixed fake value, never a real secret.
const gatedCacheToken = "gated-cache-test-internal-token-0004"

// gatedCacheRoutes is the route table: every privilege-gated route, in the
// spellings a client can use. A route added here must carry the helper in
// server.go, or the test below fails for it in both modes.
var gatedCacheRoutes = []struct {
	method string
	path   string
}{
	{http.MethodGet, "/health"},
	{http.MethodGet, "/dht/cache-status"},
	{http.MethodGet, "/p2p/peers"},
	{http.MethodGet, "/p2p/self-addrs"},
	{http.MethodGet, "/p2p/peer-id"},
	{http.MethodGet, "/api/chain/info"},
	{http.MethodHead, "/api/chain/info"},
	{http.MethodGet, "/api/chain/devs"},
	{http.MethodHead, "/api/chain/devs"},
	{http.MethodGet, "/devs"},
	{http.MethodHead, "/devs"},
}

// gatedCacheChainStub is the chain socket. It sends its own Cache-Control and
// Vary, as a real upstream could, so the test proves the gateway overrides them
// on both the privileged passthrough and the redacted path.
type gatedCacheChainStub struct{}

func (gatedCacheChainStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "public, max-age=60")
	w.Header().Set("Vary", "Accept-Encoding")
	switch r.URL.Path {
	case "/info":
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"dev_id":"`+devsTestPeerID+`","multiaddrs":["`+devsTestAddr+`"],"http_port":8080,"chain_id":"test"}`)
	case "/devs":
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, devsTestBody)
	default:
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{}`)
	}
}

func gatedCacheServer(t *testing.T) *httptest.Server {
	t.Helper()
	sock := startUnixUpstream(t, gatedCacheChainStub{})
	s := testServer(&config.Config{ChainSocketPath: sock, Port: 8888, InternalAuthToken: gatedCacheToken})
	ts := httptest.NewServer(s.router)
	t.Cleanup(ts.Close)
	return ts
}

func gatedCacheDo(t *testing.T, ts *httptest.Server, method, path string, headers map[string]string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, ts.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	return resp
}

// assertGatedCacheHeaders fails unless the response is uncacheable and varied on
// both credential headers.
func assertGatedCacheHeaders(t *testing.T, label string, h http.Header) {
	t.Helper()
	if cc := h.Values("Cache-Control"); len(cc) != 1 || cc[0] != "no-store" {
		t.Errorf("%s: Cache-Control = %q, want exactly [no-store]", label, cc)
	}
	// The list is spelled out here, not read from gatedVaryHeaders, so that
	// emptying the package variable cannot make this check vacuous.
	for _, want := range []string{"Authorization", "X-KNIRV-Internal-Token"} {
		if !varyHasToken(h, want) {
			t.Errorf("%s: Vary = %q, missing %s", label, h.Values("Vary"), want)
		}
	}
}

// TestGatedRoutesCarryNoStoreAndVaryInBothModes runs every table route through the
// real router, once unprivileged (redacted or refused) and once privileged.
func TestGatedRoutesCarryNoStoreAndVaryInBothModes(t *testing.T) {
	ts := gatedCacheServer(t)
	modes := []struct {
		name    string
		headers map[string]string
	}{
		{"unprivileged", nil},
		{"privileged", map[string]string{"X-KNIRV-Internal-Token": gatedCacheToken}},
	}
	for _, rt := range gatedCacheRoutes {
		for _, m := range modes {
			label := rt.method + " " + rt.path + " (" + m.name + ")"
			resp := gatedCacheDo(t, ts, rt.method, rt.path, m.headers)
			assertGatedCacheHeaders(t, label, resp.Header)
		}
	}
}

// TestGatedCacheHelperSetsHeadersWithoutWrite covers a handler that never writes:
// the headers are set on entry, so the response still carries them.
func TestGatedCacheHelperSetsHeadersWithoutWrite(t *testing.T) {
	h := withGatedCacheHeaders(func(w http.ResponseWriter, r *http.Request) {})
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
	assertGatedCacheHeaders(t, "handler with no write", rec.Result().Header)
}

// TestGatedCacheHelperOverridesUpstreamAtCommit covers a handler that sets its own
// Cache-Control and Vary before committing, as the chain proxy does. The commit
// must replace Cache-Control and keep the gated Vary tokens alongside the
// upstream one.
func TestGatedCacheHelperOverridesUpstreamAtCommit(t *testing.T) {
	h := withGatedCacheHeaders(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=60")
		w.Header().Set("Vary", "Accept-Encoding")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("x"))
	})
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
	hdr := rec.Result().Header
	assertGatedCacheHeaders(t, "upstream cache headers", hdr)
	if !varyHasToken(hdr, "Accept-Encoding") {
		t.Errorf("upstream Vary token Accept-Encoding was dropped: %q", hdr.Values("Vary"))
	}
}

// TestWriteOnlyCommit covers a handler that sets an upstream Cache-Control and
// then calls Write with no WriteHeader (implicit 200). Only the Write path
// commits the response here, so Write must re-apply no-store.
func TestWriteOnlyCommit(t *testing.T) {
	h := withGatedCacheHeaders(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=60")
		_, _ = w.Write([]byte("x"))
	})
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
	if cc := rec.Result().Header.Get("Cache-Control"); cc != gatedCacheControl {
		t.Errorf("write-only commit: Cache-Control = %q, want %q", cc, gatedCacheControl)
	}
}

// TestErrorStatusCommit covers a handler that commits an error status (404) after
// setting an upstream Cache-Control. The error response must also be no-store.
func TestErrorStatusCommit(t *testing.T) {
	h := withGatedCacheHeaders(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=60")
		w.WriteHeader(http.StatusNotFound)
	})
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
	if cc := rec.Result().Header.Get("Cache-Control"); cc != gatedCacheControl {
		t.Errorf("404 commit: Cache-Control = %q, want %q", cc, gatedCacheControl)
	}
}

// TestHelperFlushThroughWrapper checks that http.ResponseController reaches Flush
// through the gated writer (via Unwrap), so the chain proxy can still stream.
func TestHelperFlushThroughWrapper(t *testing.T) {
	h := withGatedCacheHeaders(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("x"))
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Errorf("Flush through gated writer: %v", err)
		}
	})
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
	if !rec.Flushed {
		t.Errorf("Flush did not reach the underlying writer")
	}
}

// TestVaryNoDuplicates checks that an upstream Vary already naming Authorization
// (in a different case) does not get a second Authorization token from the helper,
// while the upstream's other tokens are kept.
func TestVaryNoDuplicates(t *testing.T) {
	h := withGatedCacheHeaders(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Vary", "authorization, Accept-Encoding")
		w.WriteHeader(http.StatusOK)
	})
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
	hdr := rec.Result().Header
	n := 0
	for _, v := range hdr.Values("Vary") {
		for _, tok := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(tok), "Authorization") {
				n++
			}
		}
	}
	if n != 1 {
		t.Errorf("Authorization named %d times in Vary %q, want 1", n, hdr.Values("Vary"))
	}
	if !varyHasToken(hdr, "Accept-Encoding") {
		t.Errorf("upstream Vary token Accept-Encoding was dropped: %q", hdr.Values("Vary"))
	}
	if !varyHasToken(hdr, "X-KNIRV-Internal-Token") {
		t.Errorf("gated Vary token X-KNIRV-Internal-Token missing: %q", hdr.Values("Vary"))
	}
}
