package knirvgateway

import (
	"path/filepath"
	"strings"
	"testing"

	"go.uber.org/zap"
)

// The gateway child must get KNIRV_MODELS_SOCKET_PATH exactly when a models socket is
// configured, and an empty path adds no entry.
func TestSocketPathEnvIncludesModelsSocketOnlyWhenSet(t *testing.T) {
	sock := "/run/knirv/sockets/knirvmodels.sock"
	with := socketPathEnv(&ManagerConfig{ModelsSocketPath: sock})
	if !containsEnv(with, "KNIRV_MODELS_SOCKET_PATH="+sock) {
		t.Fatalf("KNIRV_MODELS_SOCKET_PATH missing from %v", with)
	}
	for _, e := range socketPathEnv(&ManagerConfig{}) {
		if strings.HasPrefix(e, "KNIRV_MODELS_SOCKET_PATH=") {
			t.Fatalf("unexpected KNIRV_MODELS_SOCKET_PATH with empty config: %q", e)
		}
	}
}

// NewManager defaults the models socket to <app>/sockets/knirvmodels.sock under
// KNIRV_APP_DATA_DIR, the path the knirvmodels manager listens on.
func TestNewManagerDefaultsModelsSocketToAppSocketsDir(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("KNIRV_APP_DATA_DIR", dir)
	m := NewManager(&ManagerConfig{}, zap.NewNop())
	want := filepath.Join(dir, "sockets", "knirvmodels.sock")
	if m.config.ModelsSocketPath != want {
		t.Fatalf("ModelsSocketPath = %q, want %q", m.config.ModelsSocketPath, want)
	}
	if !containsEnv(socketPathEnv(m.config), "KNIRV_MODELS_SOCKET_PATH="+want) {
		t.Fatalf("child env for defaulted manager lacks KNIRV_MODELS_SOCKET_PATH=%s", want)
	}
}

// An explicitly configured models socket is kept, not replaced by the default.
func TestNewManagerKeepsExplicitModelsSocket(t *testing.T) {
	t.Setenv("KNIRV_APP_DATA_DIR", t.TempDir())
	const sock = "/run/knirv/explicit-models.sock"
	m := NewManager(&ManagerConfig{ModelsSocketPath: sock}, zap.NewNop())
	if m.config.ModelsSocketPath != sock {
		t.Fatalf("ModelsSocketPath = %q, want explicit %q", m.config.ModelsSocketPath, sock)
	}
}
