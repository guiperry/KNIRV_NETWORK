package controller

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestKnirvbaseFlightAddrStandaloneLeavesBinaryDefault(t *testing.T) {
	t.Setenv("KNIRV_MODELS_SOCKET_PATH", "")
	if got := knirvbaseFlightAddr(); got != "" {
		t.Fatalf("standalone flight addr = %q, want empty (binary default)", got)
	}
}

func TestKnirvbaseFlightAddrUnderKNIRVServerIsUnixSocket(t *testing.T) {
	// t.TempDir names are too long for the 108-byte Unix socket limit, so use a short dir.
	app, err := os.MkdirTemp("", "kb")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(app) })
	t.Setenv("KNIRV_APP_DATA_DIR", app)
	t.Setenv("KNIRV_MODELS_SOCKET_PATH", filepath.Join(app, "sockets", "knirvmodels.sock"))

	got := knirvbaseFlightAddr()
	want := "unix:" + filepath.Join(app, "sockets", "knirvbase", "flight.sock")
	if got != want {
		t.Fatalf("flight addr = %q, want %q", got, want)
	}
	if strings.Contains(got, "0.0.0.0") || strings.Contains(got, ":8815") {
		t.Fatalf("flight addr %q must not be a TCP bind", got)
	}
	fi, err := os.Stat(filepath.Join(app, "sockets", "knirvbase"))
	if err != nil {
		t.Fatalf("socket dir not created: %v", err)
	}
	if !fi.IsDir() || fi.Mode().Perm() != 0700 {
		t.Fatalf("socket dir mode = %v, want dir 0700", fi.Mode())
	}
}

func TestKnirvbaseFlightAddrLongPathFallsBackToLoopback(t *testing.T) {
	long := filepath.Join(t.TempDir(), strings.Repeat("x", 120))
	t.Setenv("KNIRV_APP_DATA_DIR", long)
	t.Setenv("KNIRV_MODELS_SOCKET_PATH", filepath.Join(long, "sockets", "knirvmodels.sock"))

	if got := knirvbaseFlightAddr(); got != knirvbaseLoopbackFlightAddr {
		t.Fatalf("long path flight addr = %q, want loopback %q", got, knirvbaseLoopbackFlightAddr)
	}
}
