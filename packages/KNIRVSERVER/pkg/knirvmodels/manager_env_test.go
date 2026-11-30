package knirvmodels

import (
	"path/filepath"
	"strings"
	"testing"

	"go.uber.org/zap"
)

// lastEnv returns the value of the last KEY=value entry for key, which is the one a
// child process sees when a key is repeated.
func lastEnv(env []string, key string) (string, bool) {
	val, found := "", false
	for _, kv := range env {
		if strings.HasPrefix(kv, key+"=") {
			val, found = strings.TrimPrefix(kv, key+"="), true
		}
	}
	return val, found
}

// The knirvmodels child must get the same socket path the manager listens on, so the
// child's hasher-host switches to socket mode and the gateway proxies the right socket.
func TestChildEnvSetsModelsSocketPath(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "sockets", "knirvmodels.sock")
	m := NewManager(&ManagerConfig{SocketPath: sock, DataPath: "/data/knirvmodels"}, zap.NewNop())

	env := m.childEnv()
	got, ok := lastEnv(env, "KNIRV_MODELS_SOCKET_PATH")
	if !ok {
		t.Fatal("child env has no KNIRV_MODELS_SOCKET_PATH")
	}
	if got != sock {
		t.Errorf("KNIRV_MODELS_SOCKET_PATH = %q, want the manager socket %q", got, sock)
	}
	if d, _ := lastEnv(env, "KNIRV_MODELS_DATA_PATH"); d != "/data/knirvmodels" {
		t.Errorf("KNIRV_MODELS_DATA_PATH = %q", d)
	}
}

// An inherited KNIRV_MODELS_SOCKET_PATH (for example one left in the parent shell) must
// not win over the manager's own socket: the child must see the manager's path.
func TestChildEnvOverrideReplacesInheritedSocket(t *testing.T) {
	t.Setenv("KNIRV_MODELS_SOCKET_PATH", "/var/run/knirvmodels.sock")
	sock := filepath.Join(t.TempDir(), "knirvmodels.sock")
	m := NewManager(&ManagerConfig{SocketPath: sock}, zap.NewNop())

	got, _ := lastEnv(m.childEnv(), "KNIRV_MODELS_SOCKET_PATH")
	if got != sock {
		t.Errorf("inherited socket env leaked into child: got %q, want %q", got, sock)
	}
}
