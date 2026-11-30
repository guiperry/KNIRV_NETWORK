package validationchain

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"knirv-server/internal/pidstop"
)

var (
	instance *ValidationChain
	once     sync.Once
)

// validationChainRecord is the pidstop record name of the validation-chain child.
const validationChainRecord = "validation_chain"

// extractBinary stages the embedded binary. It is a variable so tests can observe the order
// in which Start stops a stale child and stages the new one.
var extractBinary = ExtractEmbeddedBinary

// ValidationChain manages the embedded Validation Chain binary as a
// subprocess, bound to a Unix domain socket. This is the sole owner of its
// lifecycle — backend_server (in the separate KNIRV_CORP repo) only holds an
// HTTP client dialing the same socket; it does not spawn its own copy and
// nothing exposes a TCP port for it. KNIRVGATEWAY/backend_server proxy
// requests to it over that socket (see api_router.go's chain proxy routes).
type ValidationChain struct {
	ctx               context.Context
	cancelFunc        context.CancelFunc
	cmd               *exec.Cmd
	socketPath        string
	client            *http.Client
	restartMu         sync.Mutex
	running           bool
	servicePrivateKey string
	// runDir is the launcher run dir holding the child's pid record (pidstop). Start refuses
	// to start the child while it is unset or untrusted. Set by SetRunDir.
	runDir string
	// stopOps is a test seam for the pidstop side effects. nil uses pidstop.DefaultOps.
	stopOps *pidstop.Ops
}

// Get returns the singleton ValidationChain instance.
func Get() *ValidationChain {
	once.Do(func() {
		instance = &ValidationChain{}
	})
	return instance
}

// unixHTTPClient builds an http.Client that dials a Unix domain socket
// regardless of the URL host given to it — callers use the "http://unix"
// base URL by convention (matching pkg/knirvoracle/client.go's pattern).
func unixHTTPClient(socketPath string, timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", socketPath)
			},
		},
	}
}

// Start extracts the embedded binary (if not already staged) and launches it
// as a subprocess bound to socketPath, waiting for its /health endpoint
// before returning.
// validationChainDataDir is a var only so tests can point it at a temp dir; production never reassigns it.
var validationChainDataDir = "/var/lib/knirvserver/validationchain/data"

// healthTimeout bounds the wait for the child's /health endpoint in Start. A var only so tests can shorten it.
var healthTimeout = 30 * time.Second

func (vc *ValidationChain) Start(ctx context.Context, socketPath, servicePrivateKey string) error {
	vc.restartMu.Lock()
	defer vc.restartMu.Unlock()

	if vc.running {
		return fmt.Errorf("validation chain already running")
	}

	// Stop a validation-chain child an earlier launcher recorded and did not stop, before a
	// new one starts. Refuses to start at all when the run dir is unset or untrusted.
	if _, err := vc.stopStaleChild(); err != nil {
		return err
	}

	binPath, err := extractBinary("")
	if err != nil {
		return fmt.Errorf("failed to stage validation chain binary: %w", err)
	}

	vc.ctx, vc.cancelFunc = context.WithCancel(ctx)
	vc.socketPath = socketPath
	vc.servicePrivateKey = servicePrivateKey
	vc.client = unixHTTPClient(socketPath, 5*time.Second)

	if err := os.MkdirAll(dirOf(socketPath), 0o700); err != nil {
		return fmt.Errorf("create socket directory: %w", err)
	}
	if err := os.MkdirAll(validationChainDataDir, 0o755); err != nil {
		return fmt.Errorf("create validation chain data directory: %w", err)
	}
	_ = os.Remove(socketPath) // clear a stale socket file from a previous run

	vc.cmd = exec.CommandContext(vc.ctx, binPath)
	vc.cmd.Env = append(os.Environ(),
		fmt.Sprintf("VALIDATION_CHAIN_SOCKET_PATH=%s", socketPath),
		"VALIDATION_CHAIN_ID=knirv-validation-1",
		fmt.Sprintf("VALIDATION_CHAIN_SERVICE_PRIVATE_KEY=%s", servicePrivateKey),
		fmt.Sprintf("DATA_PATH=%s", validationChainDataDir),
	)
	vc.cmd.Stdout = os.Stdout
	vc.cmd.Stderr = os.Stderr
	vc.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	if err := vc.cmd.Start(); err != nil {
		return fmt.Errorf("failed to start validation chain: %w", err)
	}

	// A child that cannot be recorded is never left running unrecorded (fail closed).
	if err := vc.recordChild(vc.cmd); err != nil {
		_ = syscall.Kill(-vc.cmd.Process.Pid, syscall.SIGKILL)
		return fmt.Errorf("validation chain not recorded, stopped: %w", err)
	}

	if err := vc.waitForHealth(vc.ctx, healthTimeout); err != nil {
		_ = syscall.Kill(-vc.cmd.Process.Pid, syscall.SIGKILL)
		_ = vc.cmd.Wait() // observe the exit before the record is forgotten
		vc.forgetChild(vc.cmd)
		return err
	}

	vc.running = true
	go vc.monitorProcess(binPath)

	return nil
}

func dirOf(path string) string {
	for i := len(path) - 1; i >= 0; i-- {
		if path[i] == '/' {
			return path[:i]
		}
	}
	return "."
}

func (vc *ValidationChain) waitForHealth(ctx context.Context, timeout time.Duration) error {
	deadline, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-deadline.Done():
			return fmt.Errorf("timeout waiting for validation chain health check")
		case <-ticker.C:
			resp, err := vc.client.Get("http://unix/health")
			if err == nil {
				resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					return nil
				}
			}
		}
	}
}

func (vc *ValidationChain) monitorProcess(binPath string) {
	for {
		_ = vc.cmd.Wait()
		vc.restartMu.Lock()

		// The child's exit is observed here, so its pid record is forgotten here, on every path
		// (stopped, crashed, or context done). forgetChild removes it only while it names this pid.
		vc.forgetChild(vc.cmd)

		if !vc.running {
			vc.restartMu.Unlock()
			return
		}

		select {
		case <-vc.ctx.Done():
			vc.running = false
			vc.restartMu.Unlock()
			return
		default:
		}

		time.Sleep(2 * time.Second)

		_ = os.Remove(vc.socketPath)
		vc.cmd = exec.CommandContext(vc.ctx, binPath)
		vc.cmd.Env = append(os.Environ(),
			fmt.Sprintf("VALIDATION_CHAIN_SOCKET_PATH=%s", vc.socketPath),
			"VALIDATION_CHAIN_ID=knirv-validation-1",
			fmt.Sprintf("VALIDATION_CHAIN_SERVICE_PRIVATE_KEY=%s", vc.servicePrivateKey),
			fmt.Sprintf("DATA_PATH=%s", validationChainDataDir),
		)
		vc.cmd.Stdout = os.Stdout
		vc.cmd.Stderr = os.Stderr
		vc.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

		if err := vc.cmd.Start(); err != nil {
			vc.restartMu.Unlock()
			continue
		}

		if err := vc.recordChild(vc.cmd); err != nil {
			_ = syscall.Kill(-vc.cmd.Process.Pid, syscall.SIGKILL)
			vc.restartMu.Unlock()
			continue
		}

		vc.restartMu.Unlock()
	}
}

// Stop gracefully stops the validation chain subprocess.
func (vc *ValidationChain) Stop() error {
	vc.restartMu.Lock()
	defer vc.restartMu.Unlock()

	if !vc.running {
		return nil
	}

	vc.running = false
	vc.cancelFunc()

	// The pid record is not forgotten here. monitorProcess forgets it once the child's exit is
	// observed, so a launcher that dies before the child exits leaves a record for the next start.
	if vc.cmd != nil && vc.cmd.Process != nil {
		syscall.Kill(-vc.cmd.Process.Pid, syscall.SIGTERM)
	}
	_ = os.Remove(vc.socketPath)

	return nil
}

// HealthCheck verifies the validation chain subprocess is running.
func (vc *ValidationChain) HealthCheck() error {
	vc.restartMu.Lock()
	defer vc.restartMu.Unlock()

	if !vc.running {
		return fmt.Errorf("validation chain not running")
	}
	resp, err := vc.client.Get("http://unix/health")
	if err != nil {
		return fmt.Errorf("validation chain health check failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("validation chain health check returned %d", resp.StatusCode)
	}
	return nil
}

// SocketPath returns the Unix domain socket path the validation chain
// subprocess listens on, valid once Start has succeeded.
func (vc *ValidationChain) SocketPath() string {
	return vc.socketPath
}

// SetRunDir sets the launcher run dir where the validation-chain child's pid record is kept.
// Start refuses to start the child while no run dir is set.
func (vc *ValidationChain) SetRunDir(runDir string) {
	vc.restartMu.Lock()
	defer vc.restartMu.Unlock()
	vc.runDir = runDir
}

func (vc *ValidationChain) ops() pidstop.Ops {
	if vc.stopOps != nil {
		return *vc.stopOps
	}
	return pidstop.DefaultOps()
}

// stopStaleChild stops the validation-chain child recorded in the run dir by an earlier
// launcher that died without stopping it. Only the recorded pid is signalled, and only while
// pidstop finds it is still that process (argv0 and start time). A missing, invalid or reused
// record signals nothing. It returns an error, and the caller starts nothing, when the run dir
// is unset or untrusted (pidstop.CheckRunDir). A missing run dir is allowed: recordChild
// creates it. The caller holds restartMu.
func (vc *ValidationChain) stopStaleChild() (pidstop.Outcome, error) {
	if vc.runDir == "" {
		return pidstop.NotRecorded, errors.New("validation chain not started: no launcher run dir (a later launcher could not stop this child)")
	}
	if err := pidstop.CheckRunDir(vc.runDir); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return pidstop.Refused, fmt.Errorf("validation chain not started: run dir not trusted: %w", err)
	}
	path, err := pidstop.PathFor(vc.runDir, validationChainRecord)
	if err != nil {
		return pidstop.Refused, err
	}
	outcome, err := pidstop.StopRecorded(path, vc.ops())
	if outcome == pidstop.Refused {
		// The old child could not be checked or stopped. Starting a new one beside it would
		// leave the old one untracked, so fail closed.
		return outcome, fmt.Errorf("validation chain not started: stale child record %s could not be stopped (%w); the old child may still run", path, err)
	}
	if err != nil {
		log.Printf("stale validation chain record %s not usable (outcome %d): %v; starting anyway", path, outcome, err)
	} else if outcome == pidstop.Stopped || outcome == pidstop.Killed {
		log.Printf("stopped stale validation chain recorded in %s (outcome %d)", path, outcome)
	}
	return outcome, nil
}

// recordChild records the started child under the run dir, so a later launcher can stop it.
func (vc *ValidationChain) recordChild(cmd *exec.Cmd) error {
	return pidstop.RecordCmd(vc.runDir, validationChainRecord, cmd)
}

// forgetChild removes the pid record of cmd's process. Callers invoke it only after cmd has
// exited (its Wait has returned), never on Stop alone: a child that is still alive must keep its
// record so a later launcher can stop it. pidstop.Remove deletes the record only while it still
// names this pid.
func (vc *ValidationChain) forgetChild(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil || vc.runDir == "" {
		return
	}
	if path, err := pidstop.PathFor(vc.runDir, validationChainRecord); err == nil {
		pidstop.Remove(path, cmd.Process.Pid)
	}
}
