package cloudflare

import (
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Tests for the response-body ceiling in do() (apiResponseMaxBytes).
// Every test uses a loopback httptest server and a counting transport, so
// the bytes the client actually read from the body are measured, not assumed.

const blCanary = "bl-canary-7f3a9c-SECRET"

const (
	blPrefix = `{"success":true,"result":"`
	blSuffix = `"}`
)

// blBody returns a JSON success body of exactly total bytes. The canary sits
// at the start of the result string.
func blBody(total int, canary string) []byte {
	pad := total - len(blPrefix) - len(blSuffix) - len(canary)
	if pad < 0 {
		panic("blBody: total too small")
	}
	var b bytes.Buffer
	b.Grow(total)
	b.WriteString(blPrefix)
	b.WriteString(canary)
	b.WriteString(strings.Repeat("a", pad))
	b.WriteString(blSuffix)
	return b.Bytes()
}

// blTransport counts bytes read from every response body and counts Close calls.
type blTransport struct {
	base   *http.Transport
	read   atomic.Int64
	closed atomic.Int64
}

type blBodyWrap struct {
	rc io.ReadCloser
	tr *blTransport
}

func (b *blBodyWrap) Read(p []byte) (int, error) {
	n, err := b.rc.Read(p)
	b.tr.read.Add(int64(n))
	return n, err
}

func (b *blBodyWrap) Close() error {
	b.tr.closed.Add(1)
	return b.rc.Close()
}

func (t *blTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	resp.Body = &blBodyWrap{rc: resp.Body, tr: t}
	return resp, nil
}

// blClient returns an API wired to a fresh server running h, plus its counting transport.
func blClient(t *testing.T, h http.Handler) (*API, *blTransport) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	tr := &blTransport{base: &http.Transport{}}
	t.Cleanup(tr.base.CloseIdleConnections)
	api := &API{
		token:      "bl-token",
		accountID:  "bl-acc",
		httpClient: &http.Client{Transport: tr, Timeout: 30 * time.Second},
		baseURL:    srv.URL,
	}
	return api, tr
}

// blAllocBound caps the bytes do() may allocate while handling an over-cap
// body. A full buffer of a 1 GiB body needs over 1 GiB, so this separates
// "bounded at the cap" from "buffered in full".
const blAllocBound = 256 << 20

// blTotalAlloc returns the bytes allocated process-wide while fn runs.
func blTotalAlloc(fn func()) uint64 {
	var a, b runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&a)
	fn()
	runtime.ReadMemStats(&b)
	return b.TotalAlloc - a.TotalAlloc
}

// blCaptureLog redirects the standard logger into a buffer for the test.
func blCaptureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })
	return &buf
}

func blFixed(body []byte, status int) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(status)
		_, _ = w.Write(body)
	})
}

func TestBodyLimitNormalRoundTripUnchanged(t *testing.T) {
	body := []byte(`{"success":true,"errors":[],"messages":[],"result":{"id":"t-1","name":"demo"}}`)
	api, tr := blClient(t, blFixed(body, http.StatusOK))

	r, err := api.do("GET", "/x", nil)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	m, ok := r.Result.(map[string]interface{})
	if !ok || m["id"] != "t-1" || m["name"] != "demo" {
		t.Fatalf("result changed: %#v", r.Result)
	}
	if tr.closed.Load() != 1 {
		t.Fatalf("body closed %d times, want 1", tr.closed.Load())
	}
}

func TestBodyLimitExactCapAccepted(t *testing.T) {
	body := blBody(apiResponseMaxBytes, "")
	api, tr := blClient(t, blFixed(body, http.StatusOK))

	r, err := api.do("GET", "/x", nil)
	if err != nil {
		t.Fatalf("exact-cap body rejected: %v", err)
	}
	s, ok := r.Result.(string)
	if !ok || len(s) != apiResponseMaxBytes-len(blPrefix)-len(blSuffix) {
		t.Fatalf("exact-cap result not returned whole: ok=%v len=%d", ok, len(s))
	}
	if n := tr.read.Load(); n > apiResponseMaxBytes+1 {
		t.Fatalf("read %d bytes, limit %d", n, apiResponseMaxBytes+1)
	}
}

func TestBodyLimitCapPlusOneRejectedWithoutBodyBytes(t *testing.T) {
	logs := blCaptureLog(t)
	body := blBody(apiResponseMaxBytes+1, blCanary)
	api, tr := blClient(t, blFixed(body, http.StatusOK))

	r, err := api.do("GET", "/x", nil)
	if err == nil {
		t.Fatalf("cap+1 body accepted (result %T)", r.Result)
	}
	if !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("want ErrResponseTooLarge, got %v", err)
	}
	if r != nil {
		t.Fatalf("truncated response returned alongside error")
	}
	if strings.Contains(err.Error(), blCanary) || strings.Contains(err.Error(), "aaaa") {
		t.Fatalf("error text carries body bytes: %q", err.Error())
	}
	if strings.Contains(logs.String(), blCanary) {
		t.Fatalf("log carries body bytes")
	}
	if n := tr.read.Load(); n > apiResponseMaxBytes+1 {
		t.Fatalf("read %d bytes, limit %d", n, apiResponseMaxBytes+1)
	}
	if tr.closed.Load() != 1 {
		t.Fatalf("body closed %d times, want 1", tr.closed.Load())
	}
}

func TestBodyLimitNon2xxOverCapBounded(t *testing.T) {
	logs := blCaptureLog(t)
	body := blBody(apiResponseMaxBytes+4096, blCanary)
	api, tr := blClient(t, blFixed(body, http.StatusInternalServerError))

	_, err := api.do("POST", "/x", map[string]string{"a": "b"})
	if !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("non-2xx over cap: want ErrResponseTooLarge, got %v", err)
	}
	if strings.Contains(err.Error(), blCanary) || strings.Contains(logs.String(), blCanary) {
		t.Fatalf("canary leaked on non-2xx over-cap path")
	}
	if n := tr.read.Load(); n > apiResponseMaxBytes+1 {
		t.Fatalf("read %d bytes, limit %d", n, apiResponseMaxBytes+1)
	}
}

func TestBodyLimitNon2xxSmallErrorPathUnchanged(t *testing.T) {
	body := []byte(`{"success":false,"errors":[{"code":1000,"message":"nope"}],"result":null}`)
	api, _ := blClient(t, blFixed(body, http.StatusBadRequest))

	_, err := api.do("GET", "/x", nil)
	if err == nil || errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("small API error: got %v", err)
	}
	if !strings.Contains(err.Error(), "API error") || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("API error text changed: %v", err)
	}
}

// An endless streaming body: the server writes until the client closes.
// The client must give up within the bound, and must have read at most cap+1.
func TestBodyLimitEndlessStreamBounded(t *testing.T) {
	var served atomic.Int64
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		chunk := bytes.Repeat([]byte("x"), 32<<10)
		for {
			select {
			case <-r.Context().Done():
				return
			default:
			}
			n, err := w.Write(chunk)
			served.Add(int64(n))
			if err != nil {
				return
			}
		}
	})
	api, tr := blClient(t, h)

	var err error
	start := time.Now()
	alloc := blTotalAlloc(func() { _, err = api.do("GET", "/x", nil) })
	elapsed := time.Since(start)

	if alloc > blAllocBound {
		t.Fatalf("endless stream: do() allocated %d bytes, bound %d", alloc, blAllocBound)
	}
	if !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("endless stream: want ErrResponseTooLarge, got %v", err)
	}
	if bound := 10 * time.Second * time.Duration(raceFactor); elapsed > bound {
		t.Fatalf("endless stream took %v, bound %v", elapsed, bound)
	}
	if n := tr.read.Load(); n > apiResponseMaxBytes+1 {
		t.Fatalf("client read %d bytes of an endless stream, limit %d", n, apiResponseMaxBytes+1)
	}
	if tr.closed.Load() != 1 {
		t.Fatalf("body closed %d times, want 1", tr.closed.Load())
	}
}

// A gzip bomb: 1 GiB of zeros, compressed on the fly. The limit counts the
// decompressed bytes, so the client must stop after about cap+1 of them.
func TestBodyLimitGzipBombBoundedDecompressed(t *testing.T) {
	const bombBytes = 1 << 30
	var written atomic.Int64
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Encoding", "gzip")
		gz := gzip.NewWriter(w)
		zeros := make([]byte, 64<<10)
		for sent := 0; sent < bombBytes; sent += len(zeros) {
			if r.Context().Err() != nil {
				break
			}
			n, err := gz.Write(zeros)
			written.Add(int64(n))
			if err != nil {
				return
			}
		}
		_ = gz.Close()
	})
	api, tr := blClient(t, h)

	var err error
	alloc := blTotalAlloc(func() { _, err = api.do("GET", "/x", nil) })

	if alloc > blAllocBound {
		t.Fatalf("gzip bomb: do() allocated %d bytes, bound %d (buffered beyond the cap)", alloc, blAllocBound)
	}
	if !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("gzip bomb: want ErrResponseTooLarge, got %v", err)
	}
	if n := tr.read.Load(); n > apiResponseMaxBytes+1 {
		t.Fatalf("gzip bomb: client read %d decompressed bytes, limit %d", n, apiResponseMaxBytes+1)
	}
}

// A small gzip body still decodes to the same result as an identity body.
func TestBodyLimitGzipNormalBodyDecodes(t *testing.T) {
	var zbuf bytes.Buffer
	zw := gzip.NewWriter(&zbuf)
	_, _ = zw.Write([]byte(`{"success":true,"result":{"id":"gz-1"}}`))
	_ = zw.Close()
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(zbuf.Bytes())
	})
	api, _ := blClient(t, h)

	r, err := api.do("GET", "/x", nil)
	if err != nil {
		t.Fatalf("gzip normal body: %v", err)
	}
	if m, ok := r.Result.(map[string]interface{}); !ok || m["id"] != "gz-1" {
		t.Fatalf("gzip result changed: %#v", r.Result)
	}
}

// A chunked body that stays under the cap is read whole.
func TestBodyLimitChunkedUnderCapWhole(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		f, _ := w.(http.Flusher)
		_, _ = w.Write([]byte(`{"success":true,"result":"`))
		f.Flush()
		_, _ = w.Write([]byte(`chunk-two"}`))
	})
	api, _ := blClient(t, h)

	r, err := api.do("GET", "/x", nil)
	if err != nil {
		t.Fatalf("chunked body: %v", err)
	}
	if s, ok := r.Result.(string); !ok || s != "chunk-two" {
		t.Fatalf("chunked result changed: %#v", r.Result)
	}
}

// A slow trickle is stopped by the client timeout, not by the cap, and must
// not leave goroutines behind.
func TestBodyLimitSlowTrickleRespectsTimeoutNoLeak(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		f, _ := w.(http.Flusher)
		_, _ = w.Write([]byte(`{"success":true,"result":"`))
		f.Flush()
		for {
			select {
			case <-r.Context().Done():
				return
			case <-time.After(50 * time.Millisecond):
			}
			if _, err := w.Write([]byte("a")); err != nil {
				return
			}
			f.Flush()
		}
	})
	api, tr := blClient(t, h)
	api.httpClient.Timeout = 300 * time.Millisecond

	before := runtime.NumGoroutine()
	start := time.Now()
	_, err := api.do("GET", "/x", nil)
	elapsed := time.Since(start)

	if err == nil {
		t.Fatalf("trickle body accepted")
	}
	if errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("trickle hit the size cap, not the timeout: %v", err)
	}
	if bound := 5 * time.Second * time.Duration(raceFactor); elapsed > bound {
		t.Fatalf("trickle took %v, bound %v", elapsed, bound)
	}
	if tr.closed.Load() != 1 {
		t.Fatalf("body closed %d times, want 1", tr.closed.Load())
	}
	tr.base.CloseIdleConnections()
	deadline := time.Now().Add(5 * time.Second * time.Duration(raceFactor))
	for runtime.NumGoroutine() > before+2 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if after := runtime.NumGoroutine(); after > before+2 {
		t.Fatalf("goroutines: before %d, after %d", before, after)
	}
}

// A connection cut mid-body is a read error, not a size error, and is reported as such.
func TestBodyLimitMidBodyCutIsReadError(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Errorf("no hijacker")
			return
		}
		conn, rw, err := hj.Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		defer conn.Close()
		_, _ = rw.WriteString("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 100\r\n\r\n" + `{"success":`)
		_ = rw.Flush()
	})
	api, tr := blClient(t, h)

	_, err := api.do("GET", "/x", nil)
	if err == nil {
		t.Fatalf("cut body accepted")
	}
	if errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("cut body reported as too large: %v", err)
	}
	if !strings.Contains(err.Error(), "read response") {
		t.Fatalf("cut body: want read error, got %v", err)
	}
	if tr.closed.Load() != 1 {
		t.Fatalf("body closed %d times, want 1", tr.closed.Load())
	}
}

// The tunnel token fetch goes through do(): an over-cap token response is refused
// and the token never appears in the error.
func TestBodyLimitTunnelTokenOverCapNoToken(t *testing.T) {
	logs := blCaptureLog(t)
	const tokenCanary = "eyJhIjoiYmwtdG9rZW4tY2FuYXJ5In0-TUNNELTOKEN"
	wantPath := "/accounts/bl-acc/cfd_tunnel/tun-1/token"
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != wantPath {
			http.NotFound(w, r)
			return
		}
		body := blBody(apiResponseMaxBytes+1, tokenCanary)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	})
	api, _ := blClient(t, h)

	tok, err := api.GetTunnelToken("tun-1")
	if err == nil {
		t.Fatalf("over-cap token response accepted (token len %d)", len(tok))
	}
	if !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("token: want ErrResponseTooLarge, got %v", err)
	}
	if tok != "" {
		t.Fatalf("token returned on error")
	}
	if strings.Contains(err.Error(), tokenCanary) || strings.Contains(logs.String(), tokenCanary) {
		t.Fatalf("token leaked on over-cap token fetch")
	}
}

// Normal token fetch still returns the token.
func TestBodyLimitTunnelTokenNormalReturned(t *testing.T) {
	const tok = "tunnel-token-ok"
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"success":true,"result":"` + tok + `"}`))
	})
	api, _ := blClient(t, h)

	got, err := api.GetTunnelToken("tun-1")
	if err != nil {
		t.Fatalf("token fetch: %v", err)
	}
	if got != tok {
		t.Fatalf("token = %q, want %q", got, tok)
	}
}
