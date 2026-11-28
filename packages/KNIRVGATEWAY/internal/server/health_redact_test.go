package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/config"
	"github.com/golang-jwt/jwt/v5"
)

// Keys and tokens are generated at test time; no literal secret is printed.
const healthTestInternalToken = "health-test-internal-token-0001"

func healthTestServer() *Server {
	return &Server{config: &config.Config{InternalAuthToken: healthTestInternalToken, NetworkMode: "testnet", Port: 8888}}
}

func callHealth(t *testing.T, s *Server, headers map[string]string) map[string]interface{} {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	s.handleHealth(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("/health status = %d, want 200", rec.Code)
	}
	var body map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode /health body: %v", err)
	}
	return body
}

// assertRedacted fails unless body is exactly the minimal unauthenticated body.
func assertRedacted(t *testing.T, body map[string]interface{}) {
	t.Helper()
	if len(body) != 1 || body["status"] != "ok" {
		t.Fatalf("unauthenticated /health body = %v, want only {\"status\":\"ok\"}", body)
	}
	for _, leaked := range []string{"dht", "network", "nodeRole", "chainId", "port", "timestamp"} {
		if _, ok := body[leaked]; ok {
			t.Errorf("unauthenticated /health leaks %q", leaked)
		}
	}
}

// assertFull fails unless body is the full detail body.
func assertFull(t *testing.T, body map[string]interface{}) {
	t.Helper()
	if body["status"] != "healthy" {
		t.Fatalf("privileged /health status = %v, want healthy", body["status"])
	}
	for _, want := range []string{"dht", "network", "nodeRole", "chainId", "port", "timestamp"} {
		if _, ok := body[want]; !ok {
			t.Errorf("privileged /health missing %q", want)
		}
	}
}

func TestHealthUnauthenticatedIsRedacted(t *testing.T) {
	s := healthTestServer()
	assertRedacted(t, callHealth(t, s, nil))
	// A cross-origin browser probe is also unauthenticated: same minimal body.
	assertRedacted(t, callHealth(t, s, map[string]string{"Origin": "https://example.invalid"}))
}

func TestHealthWrongOrMissingInternalTokenIsRedacted(t *testing.T) {
	s := healthTestServer()
	assertRedacted(t, callHealth(t, s, map[string]string{"X-KNIRV-Internal-Token": "not-the-token"}))
	assertRedacted(t, callHealth(t, s, map[string]string{"X-KNIRV-Internal-Token": ""}))
	// Gateway with no internal token configured: an empty header must not match.
	empty := &Server{config: &config.Config{}}
	assertRedacted(t, callHealth(t, empty, map[string]string{"X-KNIRV-Internal-Token": ""}))
}

func TestHealthInternalTokenCallerGetsFullBody(t *testing.T) {
	assertFull(t, callHealth(t, healthTestServer(), map[string]string{"X-KNIRV-Internal-Token": healthTestInternalToken}))
}

func TestHealthAdminJWTCallerGetsFullBody(t *testing.T) {
	secret := "health-test-jwt-secret-" + healthTestInternalToken
	t.Setenv("KNIRV_JWT_SECRET", secret)
	tok := signAdminToken(t, jwt.SigningMethodHS256, secret, jwt.MapClaims{
		"role": "admin", "sub": "test-admin",
		"exp":  time.Now().Add(time.Hour).Unix(),
	})
	assertFull(t, callHealth(t, healthTestServer(), map[string]string{"Authorization": "Bearer " + tok}))
}

func TestHealthNonAdminOrForgedJWTIsRedacted(t *testing.T) {
	secret := "health-test-jwt-secret-" + healthTestInternalToken
	t.Setenv("KNIRV_JWT_SECRET", secret)
	s := healthTestServer()

	userTok := signAdminToken(t, jwt.SigningMethodHS256, secret, jwt.MapClaims{
		"role": "user", "sub": "test-admin",
		"exp":  time.Now().Add(time.Hour).Unix(),
	})
	assertRedacted(t, callHealth(t, s, map[string]string{"Authorization": "Bearer " + userTok}))

	forgedTok := signAdminToken(t, jwt.SigningMethodHS256, secret+"-other", jwt.MapClaims{
		"role": "admin", "sub": "test-admin",
		"exp":  time.Now().Add(time.Hour).Unix(),
	})
	assertRedacted(t, callHealth(t, s, map[string]string{"Authorization": "Bearer " + forgedTok}))
}

// The internal token is only read from the X-KNIRV-Internal-Token header, never
// the query string: a token in the URL must not unlock the full body.
func TestHealthQueryStringTokenIsRedacted(t *testing.T) {
	s := healthTestServer()
	req := httptest.NewRequest(http.MethodGet, "/health?token="+healthTestInternalToken, nil)
	rec := httptest.NewRecorder()
	s.handleHealth(rec, req)
	var body map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode /health body: %v", err)
	}
	assertRedacted(t, body)
}

// With no internal token configured and no header sent, the caller must stay
// redacted: an empty configured token must never match an empty header.
func TestHealthUnsetInternalTokenNoHeaderIsRedacted(t *testing.T) {
	assertRedacted(t, callHealth(t, &Server{config: &config.Config{}}, nil))
}

// /dht/cache-status exposes resource cache entries: unauthenticated callers get
// 401 before any DHT lookup; privileged callers pass the gate.
func TestCacheStatusRequiresPrivilege(t *testing.T) {
	s := healthTestServer() // dhtManager is nil, so only the gate can produce 401
	req := httptest.NewRequest(http.MethodGet, "/dht/cache-status", nil)
	rec := httptest.NewRecorder()
	s.handleCacheStatus(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated /dht/cache-status = %d, want 401", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "resources") || strings.Contains(rec.Body.String(), "count") {
		t.Errorf("unauthenticated /dht/cache-status body leaks cache fields: %q", rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/dht/cache-status", nil)
	req.Header.Set("X-KNIRV-Internal-Token", healthTestInternalToken)
	rec = httptest.NewRecorder()
	s.handleCacheStatus(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("privileged /dht/cache-status with nil DHT = %d, want 503 (gate passed)", rec.Code)
	}
}

// The unauthenticated /dht/cache-status response is exactly the unauthorized error,
// and the handler returns before any DHT lookup (a nil DHT would give 503 otherwise).
func TestCacheStatusUnauthorizedBodyIsExactAndNoDHTLookup(t *testing.T) {
	s := healthTestServer()
	req := httptest.NewRequest(http.MethodGet, "/dht/cache-status", nil)
	rec := httptest.NewRecorder()
	s.handleCacheStatus(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated /dht/cache-status = %d, want 401", rec.Code)
	}
	if got := strings.TrimSpace(rec.Body.String()); got != `{"error":"unauthorized"}` {
		t.Fatalf("unauthenticated /dht/cache-status body = %q, want exactly the unauthorized error", got)
	}
}

// A wrong non-empty internal token is rejected; the gate is not just an empty-header check.
func TestCacheStatusWrongTokenIsUnauthorized(t *testing.T) {
	s := healthTestServer()
	req := httptest.NewRequest(http.MethodGet, "/dht/cache-status", nil)
	req.Header.Set("X-KNIRV-Internal-Token", "not-the-token")
	rec := httptest.NewRecorder()
	s.handleCacheStatus(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong-token /dht/cache-status = %d, want 401", rec.Code)
	}
}

// A truncated configured token (a prefix of the real one) must not unlock the full body.
func TestHealthTruncatedInternalTokenIsRedacted(t *testing.T) {
	truncated := healthTestInternalToken[:len(healthTestInternalToken)-1]
	assertRedacted(t, callHealth(t, healthTestServer(), map[string]string{"X-KNIRV-Internal-Token": truncated}))
}

// /p2p/peers exposes connected peers: unauthenticated callers get 401 before any DHT lookup.
func TestP2PPeersRequiresPrivilege(t *testing.T) {
	s := healthTestServer() // dhtManager is nil, so only the gate can produce 401
	req := httptest.NewRequest(http.MethodGet, "/p2p/peers", nil)
	rec := httptest.NewRecorder()
	s.handleP2PPeers(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated /p2p/peers = %d, want 401", rec.Code)
	}
	if got := strings.TrimSpace(rec.Body.String()); got != `{"error":"unauthorized"}` {
		t.Fatalf("unauthenticated /p2p/peers body = %q, want exactly the unauthorized error", got)
	}
}

func TestP2PPeersWrongTokenIsUnauthorized(t *testing.T) {
	s := healthTestServer()
	req := httptest.NewRequest(http.MethodGet, "/p2p/peers", nil)
	req.Header.Set("X-KNIRV-Internal-Token", "not-the-token")
	rec := httptest.NewRecorder()
	s.handleP2PPeers(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong-token /p2p/peers = %d, want 401", rec.Code)
	}
}

func TestP2PPeersTruncatedTokenIsUnauthorized(t *testing.T) {
	s := healthTestServer()
	truncated := healthTestInternalToken[:len(healthTestInternalToken)-1]
	req := httptest.NewRequest(http.MethodGet, "/p2p/peers", nil)
	req.Header.Set("X-KNIRV-Internal-Token", truncated)
	rec := httptest.NewRecorder()
	s.handleP2PPeers(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("truncated-token /p2p/peers = %d, want 401", rec.Code)
	}
}

func TestP2PPeersPrivilegedPassesGate(t *testing.T) {
	s := healthTestServer() // nil DHT: 503 proves the gate passed
	req := httptest.NewRequest(http.MethodGet, "/p2p/peers", nil)
	req.Header.Set("X-KNIRV-Internal-Token", healthTestInternalToken)
	rec := httptest.NewRecorder()
	s.handleP2PPeers(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("privileged /p2p/peers with nil DHT = %d, want 503 (gate passed)", rec.Code)
	}
}
