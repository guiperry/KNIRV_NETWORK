package checkpoint

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"KNIRVCHAIN/internal/blockchain"
	"KNIRVCHAIN/internal/database"
	"github.com/ethereum/go-ethereum/crypto"
)

// verifierRecorder stores the body of every request the fake verifier receives.
type verifierRecorder struct {
	mu     sync.Mutex
	bodies [][]byte
}

func (v *verifierRecorder) record(body []byte) int {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.bodies = append(v.bodies, body)
	return len(v.bodies)
}

func (v *verifierRecorder) attempts() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return len(v.bodies)
}

func verifierResponse(code int, retryAfter, body string) *http.Response {
	h := make(http.Header)
	if retryAfter != "" {
		h.Set("Retry-After", retryAfter)
	}
	return &http.Response{StatusCode: code, Header: h, Body: io.NopCloser(bytes.NewBufferString(body))}
}

const (
	verifierStartingBody = `{"status":"starting"}`
	verifierOKBody       = `{"approved":true}`
)

func newVerifierTestPoster(respond func(n int) *http.Response) (*Poster, *verifierRecorder) {
	rec := &verifierRecorder{}
	p := NewPoster(nil, "http://oracle", "")
	p.oracleUnixClient = nil
	p.verifierSocket = "/internal-test/verifier.sock"
	p.verifierBackoffBase = time.Millisecond
	p.verifierBackoffMax = 5 * time.Millisecond
	p.verifierClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(r.Body)
		return respond(rec.record(body)), nil
	})}
	return p, rec
}

func testVerifierRequest() map[string]interface{} {
	return map[string]interface{}{"checkpoint": map[string]interface{}{"chain_id": "verifier-retry", "start_height": 1, "end_height": 2}}
}

func TestVerifierRetriesThrough503UntilReady(t *testing.T) {
	p, rec := newVerifierTestPoster(func(n int) *http.Response {
		if n <= 2 {
			return verifierResponse(http.StatusServiceUnavailable, "0", verifierStartingBody)
		}
		return verifierResponse(http.StatusOK, "", verifierOKBody)
	})
	out, err := p.PostToLocalVerifier(context.Background(), testVerifierRequest())
	if err != nil {
		t.Fatalf("expected success after boot-window 503s, got %v", err)
	}
	if out["approved"] != true {
		t.Fatalf("unexpected verifier response: %v", out)
	}
	if got := rec.attempts(); got != 3 {
		t.Fatalf("attempts = %d, want 3", got)
	}
	// Every retry must resend the identical body (no changed payload, no re-signing).
	rec.mu.Lock()
	defer rec.mu.Unlock()
	for i, body := range rec.bodies {
		if !bytes.Equal(body, rec.bodies[0]) {
			t.Fatalf("attempt %d body differs from attempt 1", i+1)
		}
	}
}

func TestVerifierHonoursRetryAfter(t *testing.T) {
	p, rec := newVerifierTestPoster(func(n int) *http.Response {
		if n == 1 {
			return verifierResponse(http.StatusServiceUnavailable, "1", verifierStartingBody)
		}
		return verifierResponse(http.StatusOK, "", verifierOKBody)
	})
	start := time.Now()
	if _, err := p.PostToLocalVerifier(context.Background(), testVerifierRequest()); err != nil {
		t.Fatalf("post: %v", err)
	}
	elapsed := time.Since(start)
	if elapsed < 900*time.Millisecond {
		t.Fatalf("retried after %s, before Retry-After: 1 elapsed", elapsed)
	}
	if got := rec.attempts(); got != 2 {
		t.Fatalf("attempts = %d, want 2", got)
	}
}

func TestVerifierRetryAfterPastDeadlineFailsFast(t *testing.T) {
	p, rec := newVerifierTestPoster(func(int) *http.Response {
		return verifierResponse(http.StatusServiceUnavailable, "3600", verifierStartingBody)
	})
	p.verifierDeadline = 2 * time.Second
	start := time.Now()
	_, err := p.PostToLocalVerifier(context.Background(), testVerifierRequest())
	if err == nil || !strings.Contains(err.Error(), "still unavailable") {
		t.Fatalf("want still-unavailable error, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("waited %s although Retry-After exceeds the deadline", elapsed)
	}
	if got := rec.attempts(); got != 1 {
		t.Fatalf("attempts = %d, want 1", got)
	}
}

func TestVerifierRetryStopsAtDeadline(t *testing.T) {
	p, rec := newVerifierTestPoster(func(int) *http.Response {
		return verifierResponse(http.StatusServiceUnavailable, "", verifierStartingBody)
	})
	p.verifierDeadline = 150 * time.Millisecond
	start := time.Now()
	_, err := p.PostToLocalVerifier(context.Background(), testVerifierRequest())
	if err == nil || !strings.Contains(err.Error(), "retry deadline") {
		t.Fatalf("want retry-deadline error, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("retries ran %s, past the deadline", elapsed)
	}
	if got := rec.attempts(); got < 2 {
		t.Fatalf("attempts = %d, want retries before the deadline", got)
	}
}

func TestVerifierRetryCancelledWhileWaiting(t *testing.T) {
	p, rec := newVerifierTestPoster(func(int) *http.Response {
		return verifierResponse(http.StatusServiceUnavailable, "30", verifierStartingBody)
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	time.AfterFunc(50*time.Millisecond, cancel)
	start := time.Now()
	_, err := p.PostToLocalVerifier(ctx, testVerifierRequest())
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("cancel took %s; the Retry-After wait ignored the context", elapsed)
	}
	if got := rec.attempts(); got != 1 {
		t.Fatalf("attempts = %d, want 1", got)
	}
}

func TestVerifierDoesNotRetryOtherErrors(t *testing.T) {
	for _, code := range []int{http.StatusBadRequest, http.StatusUnprocessableEntity, http.StatusInternalServerError} {
		p, rec := newVerifierTestPoster(func(int) *http.Response {
			return verifierResponse(code, "0", `{"error":"nope"}`)
		})
		_, err := p.PostToLocalVerifier(context.Background(), testVerifierRequest())
		if err == nil {
			t.Fatalf("status %d: expected error", code)
		}
		if got := rec.attempts(); got != 1 {
			t.Fatalf("status %d: attempts = %d, want 1 (only 503 is retried)", code, got)
		}
		if !strings.Contains(err.Error(), "nope") {
			t.Fatalf("status %d: error text changed: %v", code, err)
		}
	}
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		name  string
		value string
		want  time.Duration
		ok    bool
	}{
		{"absent", "", 0, false},
		{"seconds", "5", 5 * time.Second, true},
		{"zero", "0", 0, true},
		{"negative", "-2", 0, false},
		{"garbage", "soon", 0, false},
		{"http-date-future", now.Add(90 * time.Second).Format(http.TimeFormat), 90 * time.Second, true},
		{"http-date-past", now.Add(-time.Minute).Format(http.TimeFormat), 0, true},
	}
	for _, tc := range cases {
		got, ok := parseRetryAfter(tc.value, now)
		if got != tc.want || ok != tc.ok {
			t.Errorf("%s: parseRetryAfter(%q) = (%s, %v), want (%s, %v)", tc.name, tc.value, got, ok, tc.want, tc.ok)
		}
	}
}

func TestVerifierBackoffDoublesAndCaps(t *testing.T) {
	p := &Poster{verifierBackoffBase: 250 * time.Millisecond, verifierBackoffMax: 5 * time.Second}
	want := []time.Duration{250 * time.Millisecond, 500 * time.Millisecond, time.Second, 2 * time.Second, 4 * time.Second, 5 * time.Second, 5 * time.Second}
	for i, w := range want {
		if got := p.verifierBackoff(i); got != w {
			t.Errorf("verifierBackoff(%d) = %s, want %s", i, got, w)
		}
	}
	if got := p.verifierBackoff(1000); got != 5*time.Second {
		t.Errorf("verifierBackoff(1000) = %s, want cap 5s (no overflow)", got)
	}
}

func TestVerifierRetryDeadlineFromEnv(t *testing.T) {
	cases := map[string]time.Duration{
		"":      defaultVerifierRetryDeadline,
		"45s":   45 * time.Second,
		"bogus": defaultVerifierRetryDeadline,
		"-1s":   defaultVerifierRetryDeadline,
	}
	for raw, want := range cases {
		t.Setenv("KNIRV_VERIFIER_RETRY_DEADLINE", raw)
		if got := NewPoster(nil, "http://oracle", "").verifierDeadline; got != want {
			t.Errorf("KNIRV_VERIFIER_RETRY_DEADLINE=%q: deadline = %s, want %s", raw, got, want)
		}
	}
}

// newVerifierRuntime builds a Runtime whose verifier answers via verifier(n),
// where n is the 1-based request count.
func newVerifierRuntime(t *testing.T, verifier func(n int) *http.Response) (*Runtime, *verifierRecorder) {
	t.Helper()
	key, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	address := OracleAddress(&key.PublicKey)
	blocks := []*blockchain.Block{{BlockNumber: 1, Timestamp: 1, ProposerAddress: address}, {BlockNumber: 2, Timestamp: 2, ProposerAddress: address}}
	var accum [32]byte
	for _, block := range blocks {
		block.BlockHash = block.Hash()
		blockchain.PopulateBlockMerkleRoots(block, accum)
		accum = block.Header.AccumRoot
	}
	source := &runtimeFixture{chainID: "verifier-retry-chain", blocks: blocks, authors: map[string]bool{address: true}}
	oracle := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		var body []byte
		switch r.URL.Path {
		case "/oracle/v3/registry/register":
			body, _ = json.Marshal(map[string]interface{}{"registered": true})
		case "/oracle/v3/checkpoints":
			body, _ = json.Marshal(map[string]interface{}{"mmr_position": 0, "leaf_hash": "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"})
		default:
			return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(bytes.NewBufferString(`{"error":"not found"}`))}, nil
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(body))}, nil
	})
	rec := &verifierRecorder{}
	db, err := database.NewLevelDB(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	builder := NewBuilder(source, db, 1, 1, address)
	poster := NewPoster(db, "http://oracle", "")
	poster.oracleUnixClient = nil
	poster.httpClient = &http.Client{Transport: oracle}
	poster.verifierSocket = "/internal-test/verifier.sock"
	poster.verifierBackoffBase = time.Millisecond
	poster.verifierBackoffMax = 5 * time.Millisecond
	poster.verifierClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(r.Body)
		return verifier(rec.record(body)), nil
	})}
	rt, err := NewRuntime(source, builder, poster, map[string]*ecdsa.PrivateKey{address: key})
	if err != nil {
		t.Fatal(err)
	}
	return rt, rec
}

func waitUntil(timeout time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return cond()
}

func TestRuntimeRetriesVerifierThroughBootWindow(t *testing.T) {
	rt, rec := newVerifierRuntime(t, func(n int) *http.Response {
		if n == 1 {
			return verifierResponse(http.StatusServiceUnavailable, "0", verifierStartingBody)
		}
		return verifierResponse(http.StatusOK, "", verifierOKBody)
	})
	rt.OnBlockCommitted(2)
	// Generous bound: proving the checkpoint can be slow on a loaded host. The wait
	// returns as soon as the condition holds.
	ok := waitUntil(60*time.Second, func() bool {
		st := rt.Status()
		return rec.attempts() >= 2 && st.LastSubmitStatus == SubmitSubmitted && st.LastError == ""
	})
	if !ok {
		st := rt.Status()
		t.Fatalf("checkpoint not verified after boot-window 503: attempts=%d status=%+v", rec.attempts(), st)
	}
	time.Sleep(50 * time.Millisecond)
	if got := rec.attempts(); got != 2 {
		t.Fatalf("verifier attempts = %d, want exactly 2 (no duplicate verification)", got)
	}
}

func TestRuntimeCloseCancelsVerifierRetry(t *testing.T) {
	rt, rec := newVerifierRuntime(t, func(int) *http.Response {
		return verifierResponse(http.StatusServiceUnavailable, "30", verifierStartingBody)
	})
	rt.OnBlockCommitted(2)
	if !waitUntil(60*time.Second, func() bool { return rec.attempts() >= 1 }) {
		t.Fatal("verifier was never posted")
	}
	rt.Close()
	rt.Close() // idempotent
	ok := waitUntil(60*time.Second, func() bool {
		return strings.Contains(rt.Status().LastError, "retry cancelled")
	})
	if !ok {
		t.Fatalf("Close did not cancel the verifier retry: status=%+v", rt.Status())
	}
	time.Sleep(50 * time.Millisecond)
	if got := rec.attempts(); got != 1 {
		t.Fatalf("verifier attempts after Close = %d, want 1", got)
	}
}

func TestParseRetryAfterClampsHugeValues(t *testing.T) {
	now := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	want := time.Duration(maxRetryAfterSeconds) * time.Second
	for _, value := range []string{"9999999999", "18446744074", "2147483648", "99999999999999999999"} {
		got, ok := parseRetryAfter(value, now)
		if !ok || got != want {
			t.Errorf("parseRetryAfter(%q) = (%s, %v), want (%s, true)", value, got, ok, want)
		}
		if got <= 0 {
			t.Errorf("parseRetryAfter(%q) = %s: overflowed to a non-positive wait", value, got)
		}
	}
	if got, ok := parseRetryAfter("-99999999999999999999", now); ok || got != 0 {
		t.Errorf("negative out-of-range value accepted: (%s, %v)", got, ok)
	}
}

func TestVerifierRetryAfterHugeFailsFast(t *testing.T) {
	p, rec := newVerifierTestPoster(func(int) *http.Response {
		return verifierResponse(http.StatusServiceUnavailable, "9999999999", verifierStartingBody)
	})
	p.verifierDeadline = time.Second
	start := time.Now()
	_, err := p.PostToLocalVerifier(context.Background(), testVerifierRequest())
	if err == nil || !strings.Contains(err.Error(), "still unavailable") {
		t.Fatalf("want still-unavailable error, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("took %s: a huge Retry-After must stop at once, not spin", elapsed)
	}
	if got := rec.attempts(); got != 1 {
		t.Fatalf("attempts = %d, want 1", got)
	}
}

func TestVerifierRetryAfterZeroHasFloor(t *testing.T) {
	p, rec := newVerifierTestPoster(func(n int) *http.Response {
		if n <= 2 {
			return verifierResponse(http.StatusServiceUnavailable, "0", verifierStartingBody)
		}
		return verifierResponse(http.StatusOK, "", verifierOKBody)
	})
	start := time.Now()
	if _, err := p.PostToLocalVerifier(context.Background(), testVerifierRequest()); err != nil {
		t.Fatalf("post: %v", err)
	}
	const wantFloor = 200 * time.Millisecond // two retries x 100 ms floor, hard-coded so a lowered constant is caught
	if elapsed := time.Since(start); elapsed < wantFloor {
		t.Fatalf("two Retry-After: 0 retries took %s, want at least %s (floor)", elapsed, wantFloor)
	}
	if got := rec.attempts(); got != 3 {
		t.Fatalf("attempts = %d, want 3", got)
	}
}

func TestVerifierWaitHonoursRetryAfterAndFloor(t *testing.T) {
	p := NewPoster(nil, "http://oracle", "")
	cases := []struct {
		name    string
		attempt int
		se      *statusError
		want    time.Duration
	}{
		{"zero-retry-after-floored", 0, &statusError{hasRetryAfter: true, retryAfter: 0}, minRetryAfterWait},
		{"sub-floor-retry-after-floored", 0, &statusError{hasRetryAfter: true, retryAfter: 50 * time.Millisecond}, minRetryAfterWait},
		{"retry-after-honoured", 0, &statusError{hasRetryAfter: true, retryAfter: 3 * time.Second}, 3 * time.Second},
		{"no-retry-after-backoff", 0, &statusError{}, p.verifierBackoff(0)},
		{"no-retry-after-backoff-attempt-3", 3, &statusError{}, p.verifierBackoff(3)},
	}
	for _, tc := range cases {
		if got := p.verifierWait(tc.attempt, tc.se); got != tc.want {
			t.Errorf("%s: verifierWait = %s, want %s", tc.name, got, tc.want)
		}
	}
}
