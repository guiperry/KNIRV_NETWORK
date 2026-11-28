package launcher

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestLauncherAndGatewayAgentControlSocketAgree(t *testing.T) {
	appDataDir := t.TempDir()
	socketPath := defaultAgentControlSocketPath(appDataDir)
	want := filepath.Join(appDataDir, "sockets", "agent-control.sock")
	if socketPath != want {
		t.Fatalf("launcher agent-control socket = %q, want %q", socketPath, want)
	}
	if strings.Contains(socketPath, "knirvagent-control.sock") {
		t.Fatalf("launcher still uses the stale socket name: %q", socketPath)
	}

	env := agentControlSocketEnv(appDataDir)
	wantEnv := agentControlSocketEnvName + "=" + want
	if env != wantEnv {
		t.Fatalf("gateway-facing env = %q, want %q", env, wantEnv)
	}
	if !strings.HasSuffix(env, filepath.Join("sockets", "agent-control.sock")) {
		t.Fatalf("gateway-facing env does not carry the launcher socket path: %q", env)
	}
}
