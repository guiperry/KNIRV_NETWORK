package checkpoint

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func retryTestPoster(roundTripper http.RoundTripper) *Poster {
	return &Poster{
		baseURL:             DefaultOracleLocalURL,
		httpClient:          &http.Client{Transport: roundTripper},
		verifierDeadline:    time.Second,
		verifierBackoffBase: time.Millisecond,
		verifierBackoffMax:  10 * time.Millisecond,
	}
}

func response(status int, retryAfter string) *http.Response {
	header := make(http.Header)
	if retryAfter != "" {
		header.Set("Retry-After", retryAfter)
	}
	return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(`{"ok":true}`))}
}

func TestPostJSONRetriesOnly503WithRetryAfterFloor(t *testing.T) {
	var mu sync.Mutex
	attempts := 0
	poster := retryTestPoster(roundTripFunc(func(*http.Request) (*http.Response, error) {
		mu.Lock()
		defer mu.Unlock()
		attempts++
		if attempts < 3 {
			return response(http.StatusServiceUnavailable, "0"), nil
		}
		return response(http.StatusOK, ""), nil
	}))
	started := time.Now()
	if _, err := poster.postJSON(context.Background(), "/oracle/v3/checkpoints", map[string]string{"x": "y"}); err != nil {
		t.Fatalf("postJSON: %v", err)
	}
	if got := time.Since(started); got < 2*minRetryAfterWait {
		t.Fatalf("retry wait = %s, want at least %s", got, 2*minRetryAfterWait)
	}
	if attempts != 3 {
		t.Fatalf("attempts = %d, want 3", attempts)
	}
}

func TestPostJSONDoesNotRetryNon503(t *testing.T) {
	attempts := 0
	poster := retryTestPoster(roundTripFunc(func(*http.Request) (*http.Response, error) {
		attempts++
		return response(http.StatusUnprocessableEntity, ""), nil
	}))
	if _, err := poster.postJSON(context.Background(), "/oracle/v3/checkpoints", map[string]string{}); err == nil {
		t.Fatalf("postJSON unexpectedly succeeded")
	}
	if attempts != 1 {
		t.Fatalf("attempts = %d, want 1", attempts)
	}
}

func TestPostJSONStopsAtRetryDeadline(t *testing.T) {
	attempts := 0
	poster := retryTestPoster(roundTripFunc(func(*http.Request) (*http.Response, error) {
		attempts++
		return response(http.StatusServiceUnavailable, "1"), nil
	}))
	poster.verifierDeadline = 50 * time.Millisecond
	_, err := poster.postJSON(context.Background(), "/oracle/v3/checkpoints", map[string]string{})
	if err == nil || !strings.Contains(err.Error(), "retry deadline") {
		t.Fatalf("postJSON error = %v, want retry deadline", err)
	}
	if attempts != 1 {
		t.Fatalf("attempts = %d, want 1", attempts)
	}
}

func TestParseRetryAfterClampsAndUsesProvidedClock(t *testing.T) {
	now := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	if got, ok := parseRetryAfter("99999999999999999999", now); !ok || got != time.Duration(maxRetryAfterSeconds)*time.Second {
		t.Fatalf("huge retry-after = (%s, %t)", got, ok)
	}
	if got, ok := parseRetryAfter(now.Add(time.Second).Format(http.TimeFormat), now); !ok || got != time.Second {
		t.Fatalf("date retry-after = (%s, %t), want (1s, true)", got, ok)
	}
}

func TestRuntimeCloseCancelsRunContext(t *testing.T) {
	runtime := NewRuntime("", "", "", nil)
	ctx, cancel := runtime.runContext(context.Background())
	defer cancel()
	runtime.Close()
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("Close did not cancel the run context")
	}
}

// Mutant killer: only 503 is retryable; a 500 must fail on the first attempt.
func TestMutantKillerNoRetryOn500(t *testing.T) {
	attempts := 0
	poster := retryTestPoster(roundTripFunc(func(*http.Request) (*http.Response, error) {
		attempts++
		return response(http.StatusInternalServerError, ""), nil
	}))
	if _, err := poster.postJSON(context.Background(), "/oracle/v3/checkpoints", map[string]string{}); err == nil {
		t.Fatal("postJSON unexpectedly succeeded on 500")
	}
	if attempts != 1 {
		t.Fatalf("attempts on 500 = %d, want 1", attempts)
	}
}

// Mutant killer: a huge Retry-After is clamped to maxRetryAfterSeconds.
func TestMutantKillerRetryAfterClamp(t *testing.T) {
	now := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	if got, ok := parseRetryAfter("10000000000", now); !ok || got != time.Duration(maxRetryAfterSeconds)*time.Second {
		t.Fatalf("clamp: got (%s, %t), want (%s, true)", got, ok, time.Duration(maxRetryAfterSeconds)*time.Second)
	}
}

// Mutant killer: without a Retry-After header the backoff doubles per attempt
// and is capped at the max.
func TestMutantKillerBackoffDoubles(t *testing.T) {
	p := &Poster{verifierBackoffBase: time.Millisecond, verifierBackoffMax: 10 * time.Millisecond}
	want := []time.Duration{1, 2, 4, 8, 10, 10}
	for attempt, w := range want {
		if got := p.verifierBackoff(attempt); got != w*time.Millisecond {
			t.Fatalf("verifierBackoff(%d) = %s, want %s", attempt, got, w*time.Millisecond)
		}
	}
}

func TestRetryDeadlineDefaultAndEnvOverride(t *testing.T) {
	t.Setenv("KNIRV_VERIFIER_RETRY_DEADLINE", "")
	if got := verifierRetryDeadlineFromEnv(); got != 90*time.Second {
		t.Fatalf("default deadline = %s, want 90s", got)
	}
	t.Setenv("KNIRV_VERIFIER_RETRY_DEADLINE", "bogus")
	if got := verifierRetryDeadlineFromEnv(); got != 90*time.Second {
		t.Fatalf("invalid override deadline = %s, want 90s", got)
	}
	t.Setenv("KNIRV_VERIFIER_RETRY_DEADLINE", "5s")
	if got := verifierRetryDeadlineFromEnv(); got != 5*time.Second {
		t.Fatalf("override deadline = %s, want 5s", got)
	}
}

// A 503 storm must end at the deadline, not run on indefinitely.
func TestRetryStormBoundedByDeadline(t *testing.T) {
	poster := retryTestPoster(roundTripFunc(func(*http.Request) (*http.Response, error) {
		return response(http.StatusServiceUnavailable, ""), nil
	}))
	poster.verifierDeadline = 80 * time.Millisecond
	started := time.Now()
	_, err := poster.postJSON(context.Background(), "/oracle/v3/checkpoints", map[string]string{})
	elapsed := time.Since(started)
	if err == nil || !strings.Contains(err.Error(), "Oracle gateway still unavailable") {
		t.Fatalf("postJSON error = %v, want Oracle gateway deadline error", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("503 storm lasted %s with an 80ms deadline", elapsed)
	}
}

// One stalled Oracle gateway must not block the checkpoint tick beyond the
// retry deadline, and the tick must not advance its state on failure. Run can
// spend about 180 seconds in one tick when ensureRegistered and tick each use
// their own 90-second postJSON deadline.
func TestTickNotBlockedBeyondRetryDeadline(t *testing.T) {
	key := make([]byte, 32)
	key[31] = 1 // synthetic test scalar, not a provisioned key
	signer, err := knirvsigning.NewLocalSigner(key)
	if err != nil {
		t.Fatalf("NewLocalSigner: %v", err)
	}
	chainJSON := func(body string) *http.Response {
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
	}
	rt := &Runtime{
		signer: signer,
		httpClient: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Path {
			case "/chain/height":
				return chainJSON(`{"height":5}`), nil
			case "/blocks":
				return chainJSON(`[{"index":5,"hash":"` + strings.Repeat("0", 64) + `"}]`), nil
			}
			return nil, io.ErrUnexpectedEOF
		})},
		poster: retryTestPoster(roundTripFunc(func(*http.Request) (*http.Response, error) {
			return response(http.StatusServiceUnavailable, ""), nil
		})),
	}
	rt.poster.verifierDeadline = 100 * time.Millisecond

	started := time.Now()
	if err := rt.tick(context.Background()); err == nil {
		t.Fatal("tick succeeded against a 503 storm")
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("tick blocked for %s with a 100ms retry deadline", elapsed)
	}
	if rt.lastEnd != 0 {
		t.Fatalf("lastEnd advanced to %d on a failed post", rt.lastEnd)
	}
}

// Mutant killer: only 503 is retryable; a 429 must fail on the first attempt.
func TestKillerNoRetryOn429(t *testing.T) {
	attempts := 0
	poster := retryTestPoster(roundTripFunc(func(*http.Request) (*http.Response, error) {
		attempts++
		return response(http.StatusTooManyRequests, ""), nil
	}))
	if _, err := poster.postJSON(context.Background(), "/oracle/v3/checkpoints", map[string]string{}); err == nil {
		t.Fatal("postJSON unexpectedly succeeded on 429")
	}
	if attempts != 1 {
		t.Fatalf("attempts on 429 = %d, want 1", attempts)
	}
}

// Mutant killer: with a 1ms backoff, a retry deadline must stop a 503 storm
// well before 200 attempts. A mutant that ignores the deadline reaches 200.
func TestKillerDeadlineStopsStormByAttemptCount(t *testing.T) {
	attempts := 0
	poster := retryTestPoster(roundTripFunc(func(*http.Request) (*http.Response, error) {
		attempts++
		if attempts >= 200 {
			return response(http.StatusOK, ""), nil
		}
		return response(http.StatusServiceUnavailable, ""), nil
	}))
	poster.verifierBackoffBase = time.Millisecond
	poster.verifierBackoffMax = time.Millisecond
	poster.verifierDeadline = 80 * time.Millisecond
	if _, err := poster.postJSON(context.Background(), "/oracle/v3/checkpoints", map[string]string{}); err == nil {
		t.Fatal("storm returned success; deadline not enforced")
	}
	if attempts >= 200 {
		t.Fatalf("deadline did not stop storm: %d attempts", attempts)
	}
}
