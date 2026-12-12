package replica

import (
	"context"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/guiperry/knirv-sdk-go/replication"
	signing "github.com/guiperry/knirv-sdk-go/signing"
	"github.com/knirvcorp/knirvoracle/internal/oracle/crypto"
)

// T-196 (M0-R4): a 429 from the source is retried (Retry-After honoured, capped,
// bounded) with a fresh signed pull, and does not pause the mirror. Every other
// error keeps the old fail-closed behaviour.

func testPullSigner(t *testing.T) signing.RemoteSigner {
	t.Helper()
	key, err := crypto.GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := hex.DecodeString(key.PrivateKeyHex())
	if err != nil {
		t.Fatal(err)
	}
	signer, err := signing.NewLocalSigner(raw)
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

// limitedServer answers the first `limited` authenticated requests with 429 and
// the given Retry-After, then status `after`.
type limitedServer struct {
	mu         sync.Mutex
	limited    int
	retryAfter string
	after      int
	headers    []string
}

func (s *limitedServer) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.headers = append(s.headers, req.Header.Get("X-Knirv-Replica-Auth"))
	if s.limited < 0 || len(s.headers) <= s.limited {
		if s.retryAfter != "" {
			w.Header().Set("Retry-After", s.retryAfter)
		}
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}
	w.WriteHeader(s.after)
	_, _ = w.Write([]byte(`{}`))
}

func newLimitedSource(t *testing.T, handler *limitedServer) (*HTTPSource, *[]time.Duration) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	source, err := NewHTTPSource(server.URL, "oracle-test", testPullSigner(t), server.Client())
	if err != nil {
		t.Fatal(err)
	}
	waits := &[]time.Duration{}
	source.sleep = func(_ context.Context, d time.Duration) error {
		*waits = append(*waits, d)
		return nil
	}
	return source, waits
}

func TestHTTPSourceRetries429WithFreshSignedPull(t *testing.T) {
	handler := &limitedServer{limited: 2, retryAfter: "1", after: http.StatusOK}
	source, waits := newLimitedSource(t, handler)
	if _, err := source.Registry(context.Background()); err != nil {
		t.Fatalf("registry after two 429s: %v", err)
	}
	if len(handler.headers) != 3 {
		t.Fatalf("requests = %d, want 3", len(handler.headers))
	}
	seen := map[string]bool{}
	for _, header := range handler.headers {
		if header == "" || seen[header] {
			t.Fatalf("each attempt needs a fresh signed pull; headers = %d distinct of %d", len(seen), len(handler.headers))
		}
		seen[header] = true
	}
	if len(*waits) != 2 || (*waits)[0] != time.Second || (*waits)[1] != time.Second {
		t.Fatalf("waits = %v, want [1s 1s]", *waits)
	}
}

func TestHTTPSourceRateLimitRetriesAreBoundedAndCapped(t *testing.T) {
	handler := &limitedServer{limited: -1, retryAfter: "3600"}
	source, waits := newLimitedSource(t, handler)
	_, err := source.Aux(context.Background())
	var limited *RateLimitedError
	if !errors.Is(err, ErrRateLimited) || !errors.As(err, &limited) {
		t.Fatalf("always-429 source: got %v, want *RateLimitedError", err)
	}
	if limited.RetryAfter != maxRetryAfterWait || limited.Path != "/oracle/v3/replication/aux" {
		t.Fatalf("error = %+v, want capped wait %s on the aux path", limited, maxRetryAfterWait)
	}
	if len(handler.headers) != maxRateLimitRetries+1 {
		t.Fatalf("requests = %d, want %d", len(handler.headers), maxRateLimitRetries+1)
	}
	if len(*waits) != maxRateLimitRetries {
		t.Fatalf("waits = %v, want %d", *waits, maxRateLimitRetries)
	}
	for _, wait := range *waits {
		if wait != maxRetryAfterWait {
			t.Fatalf("wait %s not capped to %s", wait, maxRetryAfterWait)
		}
	}
}

func TestHTTPSourceOtherErrorsAreNotRetried(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusInternalServerError, http.StatusServiceUnavailable} {
		handler := &limitedServer{limited: 0, after: status}
		source, waits := newLimitedSource(t, handler)
		_, err := source.Registry(context.Background())
		if err == nil || errors.Is(err, ErrRateLimited) {
			t.Fatalf("status %d: got %v, want a plain source error", status, err)
		}
		if len(handler.headers) != 1 || len(*waits) != 0 {
			t.Fatalf("status %d: requests %d waits %v, want 1 request, no wait", status, len(handler.headers), *waits)
		}
	}
}

func TestHTTPSourceRateLimitWaitStopsOnContext(t *testing.T) {
	handler := &limitedServer{limited: -1, retryAfter: "1"}
	source, _ := newLimitedSource(t, handler)
	source.sleep = func(context.Context, time.Duration) error { return context.Canceled }
	if _, err := source.State(context.Background(), 0, 10); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled wait: got %v, want context.Canceled", err)
	}
	if len(handler.headers) != 1 {
		t.Fatalf("requests = %d, want 1", len(handler.headers))
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := sleepContext(ctx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatalf("sleepContext on a cancelled context: %v", err)
	}
}

func TestRetryAfterParsing(t *testing.T) {
	for header, want := range map[string]time.Duration{
		"":             defaultRetryAfter,
		"abc":          defaultRetryAfter,
		"-1":           defaultRetryAfter,
		"1.5":          defaultRetryAfter,
		"0":            0,
		"2":            2 * time.Second,
		" 3 ":          3 * time.Second,
		"5":            maxRetryAfterWait,
		"999999999999": maxRetryAfterWait,
	} {
		if got := retryAfter(header); got != want {
			t.Errorf("retryAfter(%q) = %s, want %s", header, got, want)
		}
	}
}

// rateLimitedSource answers Head with a RateLimitedError (the HTTP source's
// final answer after its bounded retries).
type rateLimitedSource struct {
	Source
	wait  time.Duration
	calls int
}

func (s *rateLimitedSource) Head(context.Context) (replication.SignedHead, error) {
	s.calls++
	return replication.SignedHead{}, &RateLimitedError{Path: "/oracle/v3/replication/head", RetryAfter: s.wait}
}

func TestSyncSourcesRateLimitedSourceDoesNotPause(t *testing.T) {
	source, anchor := signedSource(t)
	f, err := Open(filepath.Join(t.TempDir(), "replica.json"), anchor)
	if err != nil {
		t.Fatal(err)
	}
	useTestVerification(f)
	now := time.Unix(100, 0)
	f.now = func() time.Time { return now }
	if err := f.SyncSources(context.Background(), []Source{source}); err != nil {
		t.Fatal(err)
	}
	if st := f.Status(); st.Paused || st.HeadSeq != 1 {
		t.Fatalf("synced status = %+v", st)
	}

	busy := &rateLimitedSource{wait: 2 * time.Second}
	if err := f.SyncSources(context.Background(), []Source{busy}); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("busy source: got %v, want ErrRateLimited", err)
	}
	if st := f.Status(); st.Paused || st.HeadSeq != 1 {
		t.Fatalf("a 429 paused the mirror: %+v", st)
	}
	key := retryKey(0, busy)
	if retry := f.retries[key]; retry.failures != 0 || !retry.next.Equal(now.Add(2*time.Second)) || !retry.rateLimited {
		t.Fatalf("retry after 429 = %+v, want next=now+2s, no failure counted", retry)
	}
	// While waiting for Retry-After the source is skipped and the mirror stays eligible.
	if err := f.SyncSources(context.Background(), []Source{busy}); !errors.Is(err, ErrRateLimited) || busy.calls != 1 {
		t.Fatalf("waiting: err %v calls %d, want ErrRateLimited and no new call", err, busy.calls)
	}
	if f.Status().Paused {
		t.Fatal("waiting for Retry-After paused the mirror")
	}
	now = now.Add(2 * time.Second)
	_ = f.SyncSources(context.Background(), []Source{busy})
	if busy.calls != 2 {
		t.Fatalf("calls after Retry-After = %d, want 2", busy.calls)
	}

	// A huge Retry-After is capped.
	huge := &rateLimitedSource{wait: time.Hour}
	_ = f.SyncSources(context.Background(), []Source{huge})
	if next := f.retries[retryKey(0, huge)].next; !next.Equal(now.Add(maxRateLimitedWait)) {
		t.Fatalf("huge Retry-After scheduled at %s, want now+%s", next.Sub(now), maxRateLimitedWait)
	}

	// A real failure next to a busy source still pauses (fail closed).
	busy2 := &rateLimitedSource{wait: time.Second}
	if err := f.SyncSources(context.Background(), []Source{busy2, unavailableSource{}}); err == nil {
		t.Fatal("expected an error")
	}
	if !f.Status().Paused {
		t.Fatal("an unavailable source did not pause the mirror")
	}
}

// SUP 04:48: only-429 answers keep eligibility for a bounded window, then the
// standby pauses with reason "rate limited"; the next successful pull resumes it.
func TestSyncSourcesPausesAfterRateLimitWindowThenResumes(t *testing.T) {
	t.Setenv(envRateLimitPauseWindow, "")
	source, anchor := signedSource(t)
	f, err := Open(filepath.Join(t.TempDir(), "replica.json"), anchor)
	if err != nil {
		t.Fatal(err)
	}
	if f.rateLimitWindow != DefaultRateLimitPauseWindow {
		t.Fatalf("default window = %s, want %s", f.rateLimitWindow, DefaultRateLimitPauseWindow)
	}
	useTestVerification(f)
	start := time.Unix(1_000, 0)
	now := start
	f.now = func() time.Time { return now }
	if err := f.SyncSources(context.Background(), []Source{source}); err != nil {
		t.Fatal(err)
	}

	busy := &rateLimitedSource{wait: time.Second}
	// 429 forever: eligible until the window has passed (clock injected, no sleep).
	for _, at := range []time.Duration{0, time.Minute, 4*time.Minute + 59*time.Second} {
		now = start.Add(at)
		if err := f.SyncSources(context.Background(), []Source{busy}); !errors.Is(err, ErrRateLimited) {
			t.Fatalf("at +%s: got %v, want ErrRateLimited", at, err)
		}
		if st := f.Status(); st.Paused || st.PausedReason != "" {
			t.Fatalf("paused inside the window at +%s: %+v", at, st)
		}
	}
	now = start.Add(DefaultRateLimitPauseWindow)
	err = f.SyncSources(context.Background(), []Source{busy})
	if !errors.Is(err, ErrRateLimited) || !strings.Contains(err.Error(), "standby paused (rate limited)") {
		t.Fatalf("after the window: got %v, want a rate-limited pause error", err)
	}
	if st := f.Status(); !st.Paused || st.PausedReason != PausedReasonRateLimited || st.HeadSeq != 1 {
		t.Fatalf("after the window: status %+v, want paused, reason %q, mirror kept", st, PausedReasonRateLimited)
	}
	// Waiting on Retry-After while paused keeps it paused with its reason.
	if err := f.SyncSources(context.Background(), []Source{busy}); err == nil {
		t.Fatal("expected an error while still rate limited")
	}
	if st := f.Status(); !st.Paused || st.PausedReason != PausedReasonRateLimited {
		t.Fatalf("still rate limited: %+v", st)
	}

	// The next successful pull (200) resumes it and clears the reason and the window.
	now = now.Add(2 * time.Second)
	if err := f.SyncSources(context.Background(), []Source{source}); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if st := f.Status(); st.Paused || st.PausedReason != "" {
		t.Fatalf("after a successful pull: %+v, want unpaused, no reason", st)
	}
	if !f.rateLimitedSince.IsZero() {
		t.Fatalf("window not reset after success: %s", f.rateLimitedSince)
	}
	// A new only-429 run starts a fresh window.
	if err := f.SyncSources(context.Background(), []Source{&rateLimitedSource{wait: time.Second}}); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("new run: %v", err)
	}
	if f.Status().Paused {
		t.Fatal("a fresh only-429 run paused at once")
	}
}

func TestRateLimitPauseWindowConfiguration(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(envRateLimitPauseWindow, "2m")
	f, err := Open(filepath.Join(dir, "set.json"), "root")
	if err != nil || f.rateLimitWindow != 2*time.Minute {
		t.Fatalf("2m: window %v err %v", f, err)
	}
	for _, bad := range []string{"x", "0", "-1m", "5"} {
		t.Setenv(envRateLimitPauseWindow, bad)
		if _, err := Open(filepath.Join(dir, "bad.json"), "root"); err == nil {
			t.Fatalf("window %q accepted", bad)
		}
	}
}
