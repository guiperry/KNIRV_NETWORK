package computeruse

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
)

// minimalEnv is the only environment a Controller-driven command gets. Host
// variables (tokens, keys, credentials) are never passed on.
func minimalEnv() []string {
	env := []string{"LANG=C.UTF-8", "LC_ALL=C.UTF-8"}
	if p := os.Getenv("PATH"); p != "" {
		env = append(env, "PATH="+p)
	}
	return env
}

// Driver performs actions for one app. A driver is called only after the
// Core has verified the request, the grant and the session.
type Driver interface {
	App() string
	Perform(ctx context.Context, a Action) (Result, error)
}

// CommandRunner runs one argv. It never goes through a shell.
type CommandRunner interface {
	Run(ctx context.Context, argv []string) ([]byte, error)
}

// MaxOutputBytes caps the stdout kept from one command. Extra output is
// discarded so a chatty command cannot exhaust host memory.
const MaxOutputBytes = 1 << 20

// ExecRunner is the production CommandRunner.
type ExecRunner struct{}

// Run executes argv[0] with the remaining arguments and returns stdout, capped
// at MaxOutputBytes.
func (ExecRunner) Run(ctx context.Context, argv []string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = minimalEnv()
	var out bytes.Buffer
	cmd.Stdout = &limitedWriter{buf: &out, max: MaxOutputBytes}
	if err := cmd.Run(); err != nil {
		return out.Bytes(), fmt.Errorf("command failed: %w", err)
	}
	return out.Bytes(), nil
}

// limitedWriter keeps at most max bytes and reports every write as complete.
type limitedWriter struct {
	buf *bytes.Buffer
	max int
}

func (w *limitedWriter) Write(p []byte) (int, error) {
	if room := w.max - w.buf.Len(); room > 0 {
		if len(p) > room {
			w.buf.Write(p[:room])
		} else {
			w.buf.Write(p)
		}
	}
	return len(p), nil
}

// HostShellDriver is the first driver: it runs an argv on the host. Args must
// be {"argv": ["prog", "arg", ...]}; there is no shell string form, so the
// Controller cannot inject shell syntax.
type HostShellDriver struct {
	Runner CommandRunner
}

// App returns the app name this driver serves.
func (d *HostShellDriver) App() string { return "host-shell" }

// Perform handles the "shell" action.
func (d *HostShellDriver) Perform(ctx context.Context, a Action) (Result, error) {
	if a.Action != "shell" {
		return Result{}, fmt.Errorf("%w: host-shell has no action %q", ErrRefused, a.Action)
	}
	var args struct {
		Argv []string `json:"argv"`
	}
	if err := json.Unmarshal(a.Args, &args); err != nil || len(args.Argv) == 0 || args.Argv[0] == "" {
		return Result{}, errors.New("computeruse: shell args need a non-empty argv")
	}
	if d.Runner == nil {
		return Result{}, errors.New("computeruse: host-shell has no runner")
	}
	out, err := d.Runner.Run(ctx, args.Argv)
	if err != nil {
		return Result{OK: false}, err
	}
	raw, _ := json.Marshal(string(out))
	return Result{OK: true, Output: raw}, nil
}
