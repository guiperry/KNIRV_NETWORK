package knirvchain

import (
	"context"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// T-813 test patch (t38, scratch only). Covers the T-656 launcher (item 3) acceptance
// criteria and failure paths. Item 2 (chain ID to relay signer) has no production call
// site in these repos yet, so it has no test here (see card comment).

func validCfg() LaunchConfig {
	return LaunchConfig{
		Binary:  "/opt/knirv/knirvchain",
		DataDir: "/var/lib/knirv/chain",
		Port:    8545,
		Token:   "fixed-test-token",
	}
}

func envValue(env []string, key string) (string, bool) {
	prefix := key + "="
	for _, kv := range env {
		if strings.HasPrefix(kv, prefix) {
			return strings.TrimPrefix(kv, prefix), true
		}
	}
	return "", false
}

func envCount(env []string, key string) int {
	n := 0
	for _, kv := range env {
		if strings.HasPrefix(kv, key+"=") {
			n++
		}
	}
	return n
}

func TestBuildChainServiceBindsLoopbackOnly(t *testing.T) {
	svc, err := BuildChainService(validCfg())
	if err != nil {
		t.Fatalf("BuildChainService: %v", err)
	}
	bind, ok := envValue(svc.Env, "KNIRV_CHAIN_BIND")
	if !ok || bind != "127.0.0.1" {
		t.Fatalf("KNIRV_CHAIN_BIND = %q (present=%v), want 127.0.0.1", bind, ok)
	}
	if n := envCount(svc.Env, "KNIRV_CHAIN_BIND"); n != 1 {
		t.Fatalf("KNIRV_CHAIN_BIND set %d times, want exactly 1", n)
	}
	if svc.HealthURL != "http://127.0.0.1:8545/health" {
		t.Fatalf("health URL = %q, want loopback /health", svc.HealthURL)
	}
}

func TestBuildChainServiceNonInteractiveClientOnly(t *testing.T) {
	svc, err := BuildChainService(validCfg())
	if err != nil {
		t.Fatalf("BuildChainService: %v", err)
	}
	want := map[string]bool{"--client-only": false, "--non-interactive": false}
	for _, a := range svc.Args {
		if _, ok := want[a]; ok {
			want[a] = true
		}
	}
	for flag, seen := range want {
		if !seen {
			t.Errorf("args %v missing %s", svc.Args, flag)
		}
	}
}

func TestBuildChainServicePortAndDataDir(t *testing.T) {
	svc, err := BuildChainService(validCfg())
	if err != nil {
		t.Fatalf("BuildChainService: %v", err)
	}
	if p, _ := envValue(svc.Env, "KNIRV_HTTP_PORT"); p != "8545" {
		t.Errorf("KNIRV_HTTP_PORT = %q, want 8545", p)
	}
	if len(svc.Ports) != 1 || svc.Ports[0] != 8545 {
		t.Errorf("Ports = %v, want [8545]", svc.Ports)
	}
	if d, _ := envValue(svc.Env, "KNIRV_DATA_DIR"); d != "/var/lib/knirv/chain" {
		t.Errorf("KNIRV_DATA_DIR = %q", d)
	}
	if svc.DataDir != "/var/lib/knirv/chain" {
		t.Errorf("DataDir = %q", svc.DataDir)
	}
}

func TestBuildChainServiceUsesGivenToken(t *testing.T) {
	svc, err := BuildChainService(validCfg())
	if err != nil {
		t.Fatalf("BuildChainService: %v", err)
	}
	if tok, _ := envValue(svc.Env, internalTokenEnv); tok != "fixed-test-token" {
		t.Errorf("%s = %q, want the given token", internalTokenEnv, tok)
	}
}

func TestBuildChainServiceGeneratesTokenWhenEmpty(t *testing.T) {
	cfg := validCfg()
	cfg.Token = ""
	a, err := BuildChainService(cfg)
	if err != nil {
		t.Fatalf("BuildChainService: %v", err)
	}
	b, err := BuildChainService(cfg)
	if err != nil {
		t.Fatalf("BuildChainService (second): %v", err)
	}
	ta, _ := envValue(a.Env, internalTokenEnv)
	tb, _ := envValue(b.Env, internalTokenEnv)
	if len(ta) != 64 {
		t.Fatalf("generated token length = %d, want 64 hex chars", len(ta))
	}
	if _, err := hex.DecodeString(ta); err != nil {
		t.Fatalf("generated token not hex: %v", err)
	}
	if ta == tb {
		t.Fatal("two launches produced the same token; each launch must get a fresh one")
	}
}

func TestBuildChainServiceChainIDOnlyWhenSet(t *testing.T) {
	cfg := validCfg()
	cfg.ChainID = "knirv-test-1"
	withID, err := BuildChainService(cfg)
	if err != nil {
		t.Fatalf("BuildChainService with chain id: %v", err)
	}
	if id, ok := envValue(withID.Env, "KNIRV_CHAIN_ID"); !ok || id != "knirv-test-1" {
		t.Fatalf("KNIRV_CHAIN_ID = %q (present=%v), want knirv-test-1", id, ok)
	}

	cfg.ChainID = ""
	noID, err := BuildChainService(cfg)
	if err != nil {
		t.Fatalf("BuildChainService without chain id: %v", err)
	}
	if envCount(noID.Env, "KNIRV_CHAIN_ID") != 0 {
		t.Fatal("KNIRV_CHAIN_ID must be absent when ChainID is empty (chain uses its own config)")
	}
}

func TestBuildChainServiceValidates(t *testing.T) {
	svc, err := BuildChainService(validCfg())
	if err != nil {
		t.Fatalf("BuildChainService: %v", err)
	}
	if err := svc.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
}

func TestBuildChainServiceRejectsBadInput(t *testing.T) {
	cases := []struct {
		name string
		mut  func(*LaunchConfig)
	}{
		{"empty binary", func(c *LaunchConfig) { c.Binary = "   " }},
		{"port zero", func(c *LaunchConfig) { c.Port = 0 }},
		{"port above 65535", func(c *LaunchConfig) { c.Port = 65536 }},
		{"empty data dir", func(c *LaunchConfig) { c.DataDir = "" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validCfg()
			tc.mut(&cfg)
			if _, err := BuildChainService(cfg); err == nil {
				t.Fatalf("%s: want error, got nil", tc.name)
			}
		})
	}
}

func TestNewLaunchTokenFreshHex(t *testing.T) {
	a, err := NewLaunchToken()
	if err != nil {
		t.Fatalf("NewLaunchToken: %v", err)
	}
	b, err := NewLaunchToken()
	if err != nil {
		t.Fatalf("NewLaunchToken (second): %v", err)
	}
	if len(a) != 64 || len(b) != 64 {
		t.Fatalf("token lengths %d, %d; want 64", len(a), len(b))
	}
	if a == b {
		t.Fatal("two tokens equal")
	}
}

func TestRequireLoopbackURL(t *testing.T) {
	ok := []string{
		"http://127.0.0.1:8080/health",
		"http://localhost:8080/health",
		"http://[::1]:8080/health",
		"http://127.10.0.2:9/health",
	}
	for _, u := range ok {
		if err := requireLoopbackURL(u); err != nil {
			t.Errorf("loopback %q rejected: %v", u, err)
		}
	}
	bad := []string{
		"http://10.0.0.5:8080/health",
		"http://example.com/health",
		"http://0.0.0.0:8080/health",
		"http://192.168.1.10:8080/health",
	}
	for _, u := range bad {
		if err := requireLoopbackURL(u); err == nil {
			t.Errorf("non-loopback %q accepted", u)
		}
	}
}

func TestFetchChainStatusDecodesHealth(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok","chain_id":"knirv-test-1","height":42,"peer_count":3}`))
	}))
	defer srv.Close()

	st, err := FetchChainStatus(context.Background(), srv.Client(), srv.URL)
	if err != nil {
		t.Fatalf("FetchChainStatus: %v", err)
	}
	if st.Status != "ok" || st.ChainID != "knirv-test-1" || st.Height != 42 || st.PeerCount != 3 {
		t.Fatalf("decoded status = %+v", st)
	}
}

func TestFetchChainStatusNon200IsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("syncing"))
	}))
	defer srv.Close()

	_, err := FetchChainStatus(context.Background(), srv.Client(), srv.URL)
	if err == nil || !strings.Contains(err.Error(), "health status 503") {
		t.Fatalf("want health status 503 error, got %v", err)
	}
}

func TestFetchChainStatusBadJSONIsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("not json"))
	}))
	defer srv.Close()

	if _, err := FetchChainStatus(context.Background(), srv.Client(), srv.URL); err == nil {
		t.Fatal("want decode error for non-JSON health body, got nil")
	}
}

func TestFetchChainStatusRefusesRemoteTarget(t *testing.T) {
	if _, err := FetchChainStatus(context.Background(), nil, "http://10.0.0.5:8080"); err == nil {
		t.Fatal("want refusal for non-loopback base URL, got nil")
	}
}
