package controller

import (
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestHasherHostTransportArgsDeployed(t *testing.T) {
	dir := t.TempDir()
	got := hasherHostTransportArgs(dir, true)
	want := []string{
		"--knirvserver-deployed",
		"--socket=" + filepath.Join(dir, "hasher-host.sock"),
		"--grpc-socket=" + filepath.Join(dir, "hasher-host-grpc.sock"),
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("deployed args = %v, want %v", got, want)
	}
}

func TestHasherHostTransportArgsStandalone(t *testing.T) {
	if got := hasherHostTransportArgs(t.TempDir(), false); got != nil {
		t.Errorf("standalone args = %v, want none", got)
	}
}

func TestUnderKNIRVServerFromEnv(t *testing.T) {
	t.Setenv(modelsSocketEnv, "")
	if underKNIRVServer() {
		t.Error("underKNIRVServer() = true with empty env, want false")
	}
	t.Setenv(modelsSocketEnv, "/var/lib/knirvserver/sockets/knirvmodels.sock")
	if !underKNIRVServer() {
		t.Error("underKNIRVServer() = false with env set, want true")
	}
}

func TestHasherHostSocketDirIsPrivate(t *testing.T) {
	app := t.TempDir()
	t.Setenv("KNIRV_APP_DATA_DIR", app)
	dir, err := hasherHostSocketDir()
	if err != nil {
		t.Fatalf("hasherHostSocketDir: %v", err)
	}
	if want := filepath.Join(app, "sockets", "hasher"); dir != want {
		t.Errorf("hasherHostSocketDir() = %q, want %q", dir, want)
	}
	fi, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if perm := fi.Mode().Perm(); perm != 0o700 {
		t.Errorf("hasher socket dir perm = %o, want 0700", perm)
	}
}

func TestDeployedHasherHostSocketPath(t *testing.T) {
	app := t.TempDir()
	t.Setenv("KNIRV_APP_DATA_DIR", app)
	t.Setenv(modelsSocketEnv, "")
	if got := DeployedHasherHostSocket(); got != "" {
		t.Errorf("standalone DeployedHasherHostSocket() = %q, want empty", got)
	}
	t.Setenv(modelsSocketEnv, filepath.Join(app, "sockets", "knirvmodels.sock"))
	want := filepath.Join(app, "sockets", "hasher", "hasher-host.sock")
	if got := DeployedHasherHostSocket(); got != want {
		t.Errorf("deployed DeployedHasherHostSocket() = %q, want %q", got, want)
	}
}

// serveHealth starts a fake hasher-host health endpoint on a Unix socket in a
// temp dir. It returns the socket path. Nothing listens on TCP.
func serveHealth(t *testing.T, body string) string {
	t.Helper()
	return serveHealthStatus(t, http.StatusOK, body)
}

func serveHealthStatus(t *testing.T, status int, body string) string {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "h.sock")
	lis, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	})
	srv := &http.Server{Handler: mux}
	go srv.Serve(lis)
	t.Cleanup(func() { srv.Close() })
	return sock
}

func TestHasherHostSocketHealthyDialsSocket(t *testing.T) {
	sock := serveHealth(t, `{"direct_mode":false,"direct_jitter":false}`)
	if !hasherHostSocketHealthy(sock, false, false) {
		t.Error("healthy socket in matching mode reported unhealthy")
	}
	if !hasherHostSocketAlive(sock) {
		t.Error("hasherHostSocketAlive false for a live socket")
	}
}

func TestHasherHostSocketHealthyRejectsModeMismatch(t *testing.T) {
	sock := serveHealth(t, `{"direct_mode":false}`)
	if hasherHostSocketHealthy(sock, true, false) {
		t.Error("direct-mode request reused a CGMiner-mode host")
	}
}

// V3: a body that decodes to a matching mode is still unhealthy when the status is not 200.
func TestHasherHostSocketRejectsNon200(t *testing.T) {
	sock := serveHealthStatus(t, http.StatusServiceUnavailable, `{"direct_mode":false,"direct_jitter":false}`)
	if hasherHostSocketHealthy(sock, false, false) {
		t.Error("503 health response with matching mode reported healthy")
	}
	if hasherHostSocketAlive(sock) {
		t.Error("503 health response reported alive")
	}
}

func TestHasherHostSocketAbsentIsNotHealthy(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "absent.sock")
	if hasherHostSocketHealthy(missing, false, false) || hasherHostSocketAlive(missing) {
		t.Error("missing socket reported as running")
	}
}

// Guards that the decode path matches the health JSON shape.
func TestHasherHostModeDecode(t *testing.T) {
	var h hasherHostMode
	if err := json.Unmarshal([]byte(`{"direct_mode":true,"direct_jitter":true}`), &h); err != nil {
		t.Fatal(err)
	}
	if !h.matches(true, true) {
		t.Error("decoded direct+jitter host should match direct+jitter request")
	}
}
