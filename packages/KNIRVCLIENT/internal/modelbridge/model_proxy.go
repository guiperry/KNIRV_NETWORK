package modelbridge

// model_proxy.go supervises the model bridge. The bridge (embedded
// CLIProxyAPI, CPA Manager Plus and the gateway tunnel) lives in KNIRVCLI now,
// as `knirv proxy`, in packages/cli/internal/modelproxy. This file only starts
// that CLI command as a child process, reads its status lines, and asks it to
// stop or report status. The Client never holds a model-bridge socket, and it
// does not pass the Controller token to the proxy: the CLI reads the same
// user-only controller-session.json the Client wrote.
//
// Structural boundary: the bridge still has no path to a PTY or session
// registry. That rule is enforced by the CLI's boundary_test.go.

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"time"

	"knirv-installer/internal/services"
)

// ProxyStatus mirrors `knirv proxy status --json`. The field names are the CLI's contract.
type ProxyStatus struct {
	Running  bool   `json:"running"`
	Phase    string `json:"phase,omitempty"`
	PID      int    `json:"pid,omitempty"`
	Addr     string `json:"addr,omitempty"`
	Healthy  bool   `json:"healthy"`
	CPAMPURL string `json:"cpampUrl,omitempty"`
}

var modelProxy struct {
	sync.Mutex
	cmd *exec.Cmd
}

// proxyCommand runs `knirv proxy <args>` and returns its combined output.
func proxyCommand(ctx context.Context, args ...string) ([]byte, error) {
	cli, ok := InstalledCLI()
	if !ok {
		return nil, fmt.Errorf("the KNIRV CLI is not installed")
	}
	cmd := exec.CommandContext(ctx, cli, append([]string{"proxy"}, args...)...)
	return cmd.CombinedOutput()
}

// ModelProxyStatus asks the CLI whether the bridge is running.
func ModelProxyStatus(ctx context.Context) (ProxyStatus, error) {
	out, err := proxyCommand(ctx, "status", "--json")
	if err != nil {
		return ProxyStatus{}, fmt.Errorf("%s", CompactCommandError(out, err))
	}
	// The CLI's logging can share the stream, so decode the JSON object only.
	text := string(out)
	start := strings.Index(text, "{")
	if start < 0 {
		return ProxyStatus{}, fmt.Errorf("unexpected status output: %q", text)
	}
	var st ProxyStatus
	if err := json.NewDecoder(strings.NewReader(text[start:])).Decode(&st); err != nil {
		return ProxyStatus{}, fmt.Errorf("decode proxy status: %w", err)
	}
	return st, nil
}

// EnsureModelBridgeRunning starts `knirv proxy start` as a detached child, if it
// is not already running, and waits until the CLI reports it running. Its output
// lines are forwarded to status.
func EnsureModelBridgeRunning(ctx context.Context, status func(string)) (ProxyStatus, error) {
	if status == nil {
		status = func(string) {}
	}
	if st, err := ModelProxyStatus(ctx); err == nil && st.Running {
		return st, nil
	}

	cli, ok := InstalledCLI()
	if !ok {
		return ProxyStatus{}, fmt.Errorf("install the KNIRV CLI before starting the model bridge")
	}

	modelProxy.Lock()
	defer modelProxy.Unlock()
	if modelProxy.cmd != nil {
		return ProxyStatus{}, fmt.Errorf("the model bridge is already starting")
	}

	// Not tied to ctx: the bridge outlives this call and is stopped explicitly.
	cmd := exec.Command(cli, "proxy", "start")
	services.DetachProc(cmd)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return ProxyStatus{}, err
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		return ProxyStatus{}, fmt.Errorf("start model bridge: %w", err)
	}
	modelProxy.cmd = cmd

	go func() {
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			if line := strings.TrimSpace(scanner.Text()); line != "" {
				status(line)
			}
		}
	}()
	go func() {
		err := cmd.Wait()
		modelProxy.Lock()
		if modelProxy.cmd == cmd {
			modelProxy.cmd = nil
		}
		modelProxy.Unlock()
		if err != nil {
			status("Model bridge exited: " + err.Error())
		} else {
			status("Model bridge exited.")
		}
	}()

	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		if st, err := ModelProxyStatus(ctx); err == nil && st.Running && st.Healthy {
			return st, nil
		}
		select {
		case <-ctx.Done():
			return ProxyStatus{}, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	return ProxyStatus{}, fmt.Errorf("model bridge did not become ready within 2 minutes")
}

// StopModelBridgeRuntime asks `knirv proxy stop` to stop the bridge, including
// CPA Manager Plus when the CLI spawned it. It reports whether a running bridge
// was stopped. Used by the manual Disable button and by app quit, so it blocks
// until the CLI has exited.
func StopModelBridgeRuntime() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	out, err := proxyCommand(ctx, "stop")
	if err != nil {
		return false
	}
	return strings.Contains(string(out), "model bridge stopped")
}

// InstalledCLI reports the KNIRV CLI on PATH. Shared by the desktop client's
// CLI state and the model bridge supervisor.
func InstalledCLI() (string, bool) {
	path, err := exec.LookPath("knirv")
	return path, err == nil
}

// CompactCommandError returns the last non-empty output line, or the error text
// when the command printed nothing.
func CompactCommandError(output []byte, err error) string {
	line := strings.TrimSpace(string(output))
	if line == "" {
		return err.Error()
	}
	lines := strings.Split(line, "\n")
	return lines[len(lines)-1]
}
