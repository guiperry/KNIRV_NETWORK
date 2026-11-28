package knirvgateway

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"go.uber.org/zap"
)

// Stop wiring: the deferred tunnel token removal in Manager.Stop must run on every path. These
// tests drive Stop with a real child process owned by the test (no gateway binary, no network).
// Start is NOT driven here: it needs a real gateway binary, a health endpoint and fixed ports. Its
// token decision is gatewayTokenEnv, tested in tunnel_token_gate_bgte4_test.go.

// stopWiringRun makes a private app data dir with run/, plants a token file there, and returns
// the run dir and the planted file path. It checks that getGatewayAppDataDir resolves to that dir,
// so Stop cannot reach the real app data dir.
func stopWiringRun(t *testing.T) (string, string) {
	t.Helper()
	base := t.TempDir()
	t.Setenv("KNIRV_APP_DATA_DIR", base)
	if got := getGatewayAppDataDir(); got != base {
		t.Fatalf("app data dir %q, want the test dir %q: Stop would not be isolated", got, base)
	}
	runDir := filepath.Join(base, "run")
	if err := os.Mkdir(runDir, 0700); err != nil {
		t.Fatal(err)
	}
	path, err := writeTunnelTokenFile(runDir, "canary-wiring-token-value")
	if err != nil {
		t.Fatalf("plant token file: %v", err)
	}
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("planted file missing before Stop: %v", err)
	}
	return runDir, path
}

func TestStopRemovesTokenFileGracefulPath(t *testing.T) {
	_, path := stopWiringRun(t)
	cmd := exec.Command("sleep", "60")
	cmd.SysProcAttr = newProcessGroupAttr()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = killProcessGroup(cmd.Process.Pid); _, _ = cmd.Process.Wait() })
	m := &Manager{logger: zap.NewNop(), config: &ManagerConfig{StopTimeout: 5 * time.Second}, cmd: cmd, running: true}
	if err := m.Stop(t.Context()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("token file still present after graceful Stop: %v", err)
	}
}

// The child ignores SIGTERM (its shell traps TERM, and sleep inherits the ignore), so Stop takes
// the forced-kill path after StopTimeout. The file must still be removed.
func TestStopRemovesTokenFileForcedKillPath(t *testing.T) {
	_, path := stopWiringRun(t)
	ready := filepath.Join(t.TempDir(), "ready")
	cmd := exec.Command("sh", "-c", `trap "" TERM; touch "$1"; sleep 60`, "sh", ready)
	cmd.SysProcAttr = newProcessGroupAttr()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = killProcessGroup(cmd.Process.Pid); _, _ = cmd.Process.Wait() })
	// Wait until the shell has installed the TERM trap, so SIGTERM cannot arrive first.
	for deadline := time.Now().Add(5 * time.Second); ; {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("child never installed its TERM trap")
		}
		time.Sleep(10 * time.Millisecond)
	}
	m := &Manager{logger: zap.NewNop(), config: &ManagerConfig{StopTimeout: 300 * time.Millisecond}, cmd: cmd, running: true}
	start := time.Now()
	// The forced path returns Stop's "forced shutdown after timeout" error by design; any other
	// error is a failure.
	if err := m.Stop(t.Context()); err != nil && err.Error() != "forced shutdown after timeout" {
		t.Fatalf("Stop: %v", err)
	}
	if time.Since(start) < 250*time.Millisecond {
		t.Fatalf("Stop returned before StopTimeout: the forced-kill path was not taken")
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("token file still present after forced-kill Stop: %v", err)
	}
}

// Stop with nothing running returns early, and the deferred removal must still run.
func TestStopRemovesTokenFileWhenNotRunning(t *testing.T) {
	_, path := stopWiringRun(t)
	m := &Manager{logger: zap.NewNop(), config: &ManagerConfig{StopTimeout: time.Second}}
	if err := m.Stop(t.Context()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("token file still present after not-running Stop: %v", err)
	}
}
