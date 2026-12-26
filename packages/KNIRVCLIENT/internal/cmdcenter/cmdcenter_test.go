package cmdcenter

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"knirv-installer/internal/services"
)

func TestArgsNeverCleanDB(t *testing.T) {
	args := strings.Join(Args(), " ")
	if strings.Contains(args, "--clean-db") {
		t.Fatalf("backend args must not contain --clean-db: %q", args)
	}
	if !strings.Contains(args, "--production") || !strings.Contains(args, "--gui-port 47105") {
		t.Fatalf("unexpected args: %q", args)
	}
}

func TestPortsConfigFixedPorts(t *testing.T) {
	body := PortsConfig()
	for _, want := range []string{"API_PORT=47104", "GUI_PORT=47105", "PLUGIN_PORT=47110"} {
		if !strings.Contains(body, want+"\n") {
			t.Fatalf("ports.config missing %q:\n%s", want, body)
		}
	}
}

func TestWritePortsConfigWritesFile(t *testing.T) {
	dir := t.TempDir()
	if err := WritePortsConfig(dir); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "ports.config"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != PortsConfig() {
		t.Fatalf("file body mismatch")
	}
}

func TestExtractBinaryEmptyIsNotEmbedded(t *testing.T) {
	if _, err := ExtractBinary(t.TempDir(), "cc", nil); err != ErrNotEmbedded {
		t.Fatalf("want ErrNotEmbedded, got %v", err)
	}
}

func TestExtractBinaryExecMode(t *testing.T) {
	path, err := ExtractBinary(t.TempDir(), "cc", []byte("x"))
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm()&0o100 == 0 {
		t.Fatalf("extracted binary not executable: %v", fi.Mode())
	}
}

func TestNewTokenUniqueHex(t *testing.T) {
	a, err := NewToken()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := NewToken()
	if len(a) != 64 || a == b {
		t.Fatalf("token not 64-hex or repeated: %q %q", a, b)
	}
}

func TestServiceDefinitionValid(t *testing.T) {
	svc, err := Service("/x/cc", "/x", "tok")
	if err != nil {
		t.Fatalf("service: %v", err)
	}
	if err := svc.Validate(); err != nil {
		t.Fatalf("service invalid: %v", err)
	}
	if svc.Env[0] != TokenEnv+"=tok" {
		t.Fatalf("token not passed via env: %v", svc.Env)
	}
	if !strings.HasSuffix(svc.Health.URL, HealthPath) {
		t.Fatalf("health URL: %s", svc.Health.URL)
	}
}

// The client must always hand the backend a token and must refuse to start it
// without one (T-659 rev3, SUP ruling OQ-1109 item 5).
func TestServiceRefusesEmptyToken(t *testing.T) {
	for _, tok := range []string{"", "   ", "\t\n"} {
		if _, err := Service("/x/cc", "/x", tok); err != ErrNoClientToken {
			t.Fatalf("token %q: want ErrNoClientToken, got %v", tok, err)
		}
	}
}

func TestServiceAlwaysSetsTokenEnv(t *testing.T) {
	tok, err := NewToken()
	if err != nil {
		t.Fatalf("NewToken: %v", err)
	}
	svc, err := Service("/x/cc", "/x", tok)
	if err != nil {
		t.Fatalf("Service: %v", err)
	}
	found := false
	for _, kv := range svc.Env {
		if kv == TokenEnv+"="+tok {
			found = true
		}
	}
	if !found {
		t.Fatalf("KNIRV_CLIENT_TOKEN not set on service env: %v", svc.Env)
	}
}

func TestWaitHealthySendsTokenAndReturnsOnOK(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := WaitHealthy(ctx, srv.URL, "tok", 10*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if gotAuth != "Bearer tok" {
		t.Fatalf("auth header: %q", gotAuth)
	}
}

func TestWaitHealthyTimesOut(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := WaitHealthy(ctx, srv.URL, "", 10*time.Millisecond); err == nil {
		t.Fatal("want timeout error")
	}
}

func TestOpenURLUsesCommandCenterPort(t *testing.T) {
	if OpenURL() != "http://127.0.0.1:47101/" || services.PortCommandCenter != 47101 {
		t.Fatalf("open url: %s", OpenURL())
	}
}
