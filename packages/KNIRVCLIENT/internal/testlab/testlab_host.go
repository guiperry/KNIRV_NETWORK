package testlab

// testlab_host.go hosts Testlab inside the desktop client. Testlab is run as a
// supervised child, the fallback the plan allows (D3), because its main package
// has process-global startup that cannot be imported safely. The child runs in
// production mode, the same way the Electron shell runs it, on a loopback port
// that the child reports through --gui-port-file.
//
// Sandbox requirement: Testlab executes tools, so it only starts where bubblewrap
// is available (Linux). This gate is enforced here before the child starts.
// Testlab's own sandbox manager still applies its read-only base and network
// namespace inside that.

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

const testlabBinaryName = "testlab"

var testlabHost struct {
	sync.Mutex
	cmd *exec.Cmd
	url string
}

// requireSandbox is the Testlab sandbox gate. It fails closed: Testlab does not
// start on platforms without bubblewrap.
func requireSandbox() error {
	if runtime.GOOS != "linux" {
		return fmt.Errorf("Testlab sandboxing is supported only on Linux (bubblewrap); this OS is %s", runtime.GOOS)
	}
	if _, err := exec.LookPath("bwrap"); err != nil {
		return errors.New("Testlab requires bubblewrap (bwrap) on PATH for its sandbox; install it and try again")
	}
	return nil
}

// testlabBinary finds the Testlab binary: TESTLAB_BINARY, then next to this
// executable, then PATH.
func testlabBinary() (string, error) {
	if override := strings.TrimSpace(os.Getenv("TESTLAB_BINARY")); override != "" {
		return override, nil
	}
	if exe, err := os.Executable(); err == nil {
		candidate := filepath.Join(filepath.Dir(exe), testlabBinaryName)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate, nil
		}
	}
	path, err := exec.LookPath(testlabBinaryName)
	if err != nil {
		return "", errors.New("the Testlab binary was not found; install Testlab or set TESTLAB_BINARY")
	}
	return path, nil
}

// EnsureTestlabRunning starts the Testlab child if it is not already running and
// returns its base URL. It fails if the sandbox gate or the binary is missing.
func EnsureTestlabRunning(ctx context.Context, status func(string)) (string, error) {
	if status == nil {
		status = func(string) {}
	}
	if err := requireSandbox(); err != nil {
		return "", err
	}

	testlabHost.Lock()
	defer testlabHost.Unlock()
	if testlabHost.cmd != nil && testlabHost.cmd.ProcessState == nil && testlabHost.url != "" {
		return testlabHost.url, nil
	}

	bin, err := testlabBinary()
	if err != nil {
		return "", err
	}
	portFile, err := os.CreateTemp("", "testlab-gui-port-*")
	if err != nil {
		return "", fmt.Errorf("create Testlab port file: %w", err)
	}
	portPath := portFile.Name()
	portFile.Close()
	defer os.Remove(portPath)

	// Pick a free loopback port first so the child's preferred port is not taken.
	preferred, err := freeLoopbackPort()
	if err != nil {
		return "", err
	}

	cmd := exec.Command(bin, "--production", "--gui-port", strconv.Itoa(preferred), "--gui-port-file", portPath)
	cmd.Env = append(os.Environ(), "ELECTRON_MODE=true", "TESTLAB_DISABLE_DESKTOP=true")
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("start Testlab: %w", err)
	}
	status("Starting Testlab…")

	base, err := waitForTestlab(ctx, portPath, cmd)
	if err != nil {
		_ = cmd.Process.Kill()
		return "", err
	}
	testlabHost.cmd = cmd
	testlabHost.url = base
	go func() {
		_ = cmd.Wait()
		testlabHost.Lock()
		if testlabHost.cmd == cmd {
			testlabHost.cmd = nil
			testlabHost.url = ""
		}
		testlabHost.Unlock()
	}()
	status("Testlab running at " + base)
	return base, nil
}

func waitForTestlab(ctx context.Context, portPath string, cmd *exec.Cmd) (string, error) {
	deadline := time.Now().Add(60 * time.Second)
	client := &http.Client{Timeout: 2 * time.Second}
	for time.Now().Before(deadline) {
		if cmd.ProcessState != nil {
			return "", errors.New("Testlab exited before it became ready")
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
		data, err := os.ReadFile(portPath)
		if err != nil || len(strings.TrimSpace(string(data))) == 0 {
			continue
		}
		port, err := strconv.Atoi(strings.TrimSpace(string(data)))
		if err != nil {
			continue
		}
		base := fmt.Sprintf("http://127.0.0.1:%d", port)
		resp, err := client.Get(base + "/")
		if err != nil {
			continue
		}
		resp.Body.Close()
		if resp.StatusCode < http.StatusInternalServerError {
			return base, nil
		}
	}
	return "", errors.New("Testlab did not become ready within 60 seconds")
}

// StopTestlab stops the Testlab child, if this client started it.
func StopTestlab() {
	testlabHost.Lock()
	cmd := testlabHost.cmd
	testlabHost.cmd = nil
	testlabHost.url = ""
	testlabHost.Unlock()
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Signal(os.Interrupt)
		time.Sleep(time.Second)
		_ = cmd.Process.Kill()
	}
}

func freeLoopbackPort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

// testlabLinkTarget maps a testlab://error-node/<id> link, the form KNIRVARENA's
// "Open in Testlab" button emits, onto Testlab's dashboard route in base.
// knirvengine:// is accepted too for the one-release alias.
func testlabLinkTarget(base, link string) (string, error) {
	var rest string
	switch {
	case strings.HasPrefix(link, "testlab://"):
		rest = strings.TrimPrefix(link, "testlab://")
	case strings.HasPrefix(link, "knirvengine://"):
		rest = strings.TrimPrefix(link, "knirvengine://")
	default:
		return "", fmt.Errorf("not a Testlab link: %q", link)
	}
	parts := strings.SplitN(strings.Trim(rest, "/"), "/", 2)
	if len(parts) != 2 || parts[0] != "error-node" || parts[1] == "" {
		return "", fmt.Errorf("unsupported Testlab link: %q", link)
	}
	id, err := url.PathUnescape(parts[1])
	if err != nil {
		return "", err
	}
	return base + "/dashboard?errorNode=" + url.QueryEscape(id), nil
}
