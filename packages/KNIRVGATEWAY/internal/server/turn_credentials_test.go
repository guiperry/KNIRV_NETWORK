package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/turnserver"
	"github.com/gorilla/mux"
)

// Synthetic fixtures only: no real TURN secret, no live listeners.
const turnTestSecret = "synthetic-turn-secret-for-tests"

// fakeTurnIdentifier maps synthetic bearer tokens to account ids and counts
// how often the backend session check runs.
type fakeTurnIdentifier struct {
	mu     sync.Mutex
	tokens map[string]string // Authorization value -> user_id
	calls  int
	err    error // when set, every call fails with this error
}

func (f *fakeTurnIdentifier) identify(_ context.Context, authorization string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.err != nil {
		return "", f.err
	}
	if uid, ok := f.tokens[authorization]; ok {
		return uid, nil
	}
	return "", errInvalidSession
}

func (f *fakeTurnIdentifier) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func newFakeTurnIdentifier() *fakeTurnIdentifier {
	return &fakeTurnIdentifier{tokens: map[string]string{
		"Bearer device-ok":  "user-a",
		"Bearer device-ok2": "user-a", // second token of the same account
		"Bearer device-b":   "user-b",
		"Bearer no-user":    "",
	}}
}

type turnTestRig struct {
	router *mux.Router
	fake   *fakeTurnIdentifier
}

func newTurnCredentialTestRouter(secret, publicHost string, now func() time.Time, fake *fakeTurnIdentifier) turnTestRig {
	deps := turnCredentialDeps{
		secret:     secret,
		publicHost: publicHost,
		udpPort:    3478,
		tcpPort:    3479,
		identify:   fake.identify,
		now:        now,
	}
	r := mux.NewRouter()
	r.HandleFunc("/api/turn/credentials", withTurnCredentials(deps, newTurnLimiters(now), deps.handler())).Methods("POST")
	return turnTestRig{router: r, fake: fake}
}

func turnPostFrom(t *testing.T, r *mux.Router, remote, auth, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/turn/credentials", strings.NewReader(body))
	req.Host = "gw.example.test:8080"
	req.RemoteAddr = remote
	req.Header.Set("Content-Type", "application/json")
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func turnPost(t *testing.T, r *mux.Router, auth, body string) *httptest.ResponseRecorder {
	t.Helper()
	return turnPostFrom(t, r, "192.0.2.10:5000", auth, body)
}

func TestTurnCredentialsRefusesUnauthenticated(t *testing.T) {
	rig := newTurnCredentialTestRouter(turnTestSecret, "", time.Now, newFakeTurnIdentifier())
	rec := turnPost(t, rig.router, "", `{"ttl_seconds":60}`)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("no auth: want 401, got %d", rec.Code)
	}
	rec = turnPost(t, rig.router, "Bearer forged", `{"ttl_seconds":60}`)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad session: want 401, got %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), turnTestSecret) {
		t.Fatal("secret leaked in error body")
	}
}

func TestTurnCredentialsRejectsAccountWithoutUserID(t *testing.T) {
	rig := newTurnCredentialTestRouter(turnTestSecret, "", time.Now, newFakeTurnIdentifier())
	if rec := turnPost(t, rig.router, "Bearer no-user", `{}`); rec.Code != http.StatusUnauthorized {
		t.Fatalf("empty user_id: want 401, got %d", rec.Code)
	}
}

func TestTurnCredentialsBackendDownIsNot401(t *testing.T) {
	fake := newFakeTurnIdentifier()
	fake.err = errors.New("socket down")
	rig := newTurnCredentialTestRouter(turnTestSecret, "", time.Now, fake)
	for i := 0; i < turnCredentialsFailureLimitPerMinute+5; i++ {
		if rec := turnPost(t, rig.router, "Bearer device-ok", `{}`); rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("backend down: want 503, got %d", rec.Code)
		}
	}
}

func TestTurnCredentialsFailsClosedWithoutSecret(t *testing.T) {
	rig := newTurnCredentialTestRouter("", "", time.Now, newFakeTurnIdentifier())
	rec := turnPost(t, rig.router, "Bearer device-ok", `{}`)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("empty secret: want 503, got %d", rec.Code)
	}
}

func TestTurnCredentialsRejectsBadTTL(t *testing.T) {
	rig := newTurnCredentialTestRouter(turnTestSecret, "", time.Now, newFakeTurnIdentifier())
	for _, body := range []string{`{"ttl_seconds":0}`, `{"ttl_seconds":-5}`, `{"ttl_seconds":3601}`, `not json`} {
		rec := turnPost(t, rig.router, "Bearer device-ok", body)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("body %q: want 400, got %d", body, rec.Code)
		}
	}
}

func TestTurnCredentialsMintsVerifiableShortLivedCredential(t *testing.T) {
	fixed := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	rig := newTurnCredentialTestRouter(turnTestSecret, "", func() time.Time { return fixed }, newFakeTurnIdentifier())
	rec := turnPost(t, rig.router, "Bearer device-ok", `{"ttl_seconds":300}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("want 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", cc)
	}
	var resp turnCredentialResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if strings.Contains(rec.Body.String(), turnTestSecret) {
		t.Fatal("shared secret must never appear in the response")
	}
	// TURN_PUBLIC_HOST is unset here, so the caller's Host header is the fallback.
	wantURLs := []string{
		"turn:gw.example.test:3478?transport=udp",
		"turn:gw.example.test:3479?transport=tcp",
	}
	if len(resp.URLs) != 2 || resp.URLs[0] != wantURLs[0] || resp.URLs[1] != wantURLs[1] {
		t.Errorf("urls = %v, want %v", resp.URLs, wantURLs)
	}
	expiry, err := time.Parse(time.RFC3339, resp.ExpiresAt)
	if err != nil {
		t.Fatalf("expires_at not RFC3339: %v", err)
	}
	if want := fixed.Add(300 * time.Second); !expiry.Equal(want) {
		t.Errorf("expires_at = %v, want %v", expiry, want)
	}
	parts := strings.SplitN(resp.Username, ":", 2)
	if len(parts) != 2 {
		t.Fatalf("username %q lacks expiry:id shape", resp.Username)
	}
	if sec, _ := strconv.ParseInt(parts[0], 10, 64); sec != expiry.Unix() {
		t.Errorf("username expiry %s != expires_at %d", parts[0], expiry.Unix())
	}
	if want := turnserver.EphemeralPassword(turnTestSecret, resp.Username); resp.Credential != want {
		t.Errorf("credential does not match the derivation the TURN server verifies")
	}
}

func TestTurnCredentialsUsesPublicHostNotHostHeader(t *testing.T) {
	rig := newTurnCredentialTestRouter(turnTestSecret, "turn.knirv.example", time.Now, newFakeTurnIdentifier())
	rec := turnPost(t, rig.router, "Bearer device-ok", `{}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("want 200, got %d", rec.Code)
	}
	var resp turnCredentialResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	wantURLs := []string{
		"turn:turn.knirv.example:3478?transport=udp",
		"turn:turn.knirv.example:3479?transport=tcp",
	}
	if len(resp.URLs) != 2 || resp.URLs[0] != wantURLs[0] || resp.URLs[1] != wantURLs[1] {
		t.Errorf("urls = %v, want %v (caller Host header must be ignored)", resp.URLs, wantURLs)
	}
}

func TestTurnCredentialsDefaultTTL(t *testing.T) {
	fixed := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	rig := newTurnCredentialTestRouter(turnTestSecret, "", func() time.Time { return fixed }, newFakeTurnIdentifier())
	rec := turnPost(t, rig.router, "Bearer device-ok", ``)
	if rec.Code != http.StatusOK {
		t.Fatalf("empty body: want 200, got %d", rec.Code)
	}
	var resp turnCredentialResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	expiry, _ := time.Parse(time.RFC3339, resp.ExpiresAt)
	if want := fixed.Add(turnCredentialsDefaultTTLSeconds * time.Second); !expiry.Equal(want) {
		t.Errorf("default expiry = %v, want %v", expiry, want)
	}
}

// Two tokens of one account must share one bucket, so rotating tokens does not
// reset the limit.
func TestTurnCredentialsRateLimitSharedAcrossTokensOfOneIdentity(t *testing.T) {
	rig := newTurnCredentialTestRouter(turnTestSecret, "", time.Now, newFakeTurnIdentifier())
	for i := 0; i < turnCredentialsRateLimitPerMinute; i++ {
		auth := "Bearer device-ok"
		if i%2 == 1 {
			auth = "Bearer device-ok2"
		}
		if rec := turnPost(t, rig.router, auth, `{}`); rec.Code != http.StatusOK {
			t.Fatalf("request %d: want 200, got %d", i+1, rec.Code)
		}
	}
	if rec := turnPost(t, rig.router, "Bearer device-ok2", `{}`); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("over limit via second token: want 429, got %d", rec.Code)
	}
}

func TestTurnCredentialsRateLimitIsolatedBetweenIdentities(t *testing.T) {
	rig := newTurnCredentialTestRouter(turnTestSecret, "", time.Now, newFakeTurnIdentifier())
	for i := 0; i < turnCredentialsRateLimitPerMinute; i++ {
		turnPost(t, rig.router, "Bearer device-ok", `{}`)
	}
	if rec := turnPost(t, rig.router, "Bearer device-ok", `{}`); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("user-a over limit: want 429, got %d", rec.Code)
	}
	if rec := turnPost(t, rig.router, "Bearer device-b", `{}`); rec.Code != http.StatusOK {
		t.Fatalf("user-b must have its own bucket: want 200, got %d", rec.Code)
	}
}

// Failed attempts are limited per peer address, and an address over budget is
// refused before any backend call.
func TestTurnCredentialsFailureLimitPerPeerBeforeBackend(t *testing.T) {
	fake := newFakeTurnIdentifier()
	rig := newTurnCredentialTestRouter(turnTestSecret, "", time.Now, fake)
	attacker := "198.51.100.7:4000"
	for i := 0; i < turnCredentialsFailureLimitPerMinute; i++ {
		if rec := turnPostFrom(t, rig.router, attacker, "Bearer forged", `{}`); rec.Code != http.StatusUnauthorized {
			t.Fatalf("failure %d: want 401, got %d", i+1, rec.Code)
		}
	}
	before := fake.callCount()
	if rec := turnPostFrom(t, rig.router, attacker, "Bearer forged", `{}`); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("over failure budget: want 429, got %d", rec.Code)
	}
	if after := fake.callCount(); after != before {
		t.Fatalf("over-budget request reached the backend (%d -> %d calls)", before, after)
	}
	// Missing-header attempts count against the same budget.
	if rec := turnPostFrom(t, rig.router, attacker, "", `{}`); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("no-header attempt over budget: want 429, got %d", rec.Code)
	}
	// A different peer address and a valid device are unaffected.
	if rec := turnPostFrom(t, rig.router, "192.0.2.99:4000", "Bearer device-ok", `{}`); rec.Code != http.StatusOK {
		t.Fatalf("other peer with valid device: want 200, got %d", rec.Code)
	}
}

func TestTurnCredentialsMissingHeaderCountsAsFailure(t *testing.T) {
	fake := newFakeTurnIdentifier()
	rig := newTurnCredentialTestRouter(turnTestSecret, "", time.Now, fake)
	peer := "203.0.113.5:1"
	for i := 0; i < turnCredentialsFailureLimitPerMinute; i++ {
		turnPostFrom(t, rig.router, peer, "", `{}`)
	}
	if rec := turnPostFrom(t, rig.router, peer, "Bearer device-ok", `{}`); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("valid token from a peer over failure budget: want 429, got %d", rec.Code)
	}
	if fake.callCount() != 0 {
		t.Fatalf("header-less attempts must not reach the backend, got %d calls", fake.callCount())
	}
}
