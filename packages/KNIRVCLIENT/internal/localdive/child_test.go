package localdive

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// helperArgs makes the test binary act as the fake localdive child. The mode is
// passed in argv, never in env, so the child is started with the minimal env.
func helperArgs(mode string) []string {
	return []string{"-test.run=^TestHelperProcess$", "--", "localdive-helper=" + mode}
}

// helperMode returns the mode from argv, or "" when not running as the helper.
func helperMode() string {
	for _, a := range os.Args {
		if strings.HasPrefix(a, "localdive-helper=") {
			return strings.TrimPrefix(a, "localdive-helper=")
		}
	}
	return ""
}

type helperReq struct {
	ID     *int64 `json:"id"`
	Method string `json:"method"`
	Params struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	} `json:"params"`
}

// TestHelperProcess is the fake child. It runs only when the test binary is
// started by these tests with helperArgs; a normal test run skips it.
func TestHelperProcess(t *testing.T) {
	mode := helperMode()
	if mode == "" {
		t.Skip("helper process only")
	}
	r := bufio.NewReader(os.Stdin)
	w := os.Stdout
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			os.Exit(0)
		}
		var req helperReq
		if err := json.Unmarshal(line, &req); err != nil {
			os.Exit(3)
		}
		if req.ID == nil {
			continue // notification
		}
		var result any
		switch req.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": "2024-11-05", "capabilities": map[string]any{}}
		case "tools/call":
			switch mode {
			case "oversize":
				// 5 MiB with no early newline, then stop.
				_, _ = w.Write(bytes.Repeat([]byte("a"), 5<<20))
				_, _ = w.Write([]byte("\n"))
				os.Exit(0)
			case "hang":
				time.Sleep(time.Hour)
			case "env":
				result = map[string]any{"env": os.Environ()}
			default:
				result = map[string]any{"tool": req.Params.Name, "args": req.Params.Arguments}
			}
		default:
			result = nil
		}
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": *req.ID, "result": result})
		_, _ = w.Write(append(b, '\n'))
	}
}

// writeArtifact writes content to a file and returns its path and sha256 hex.
func writeArtifact(t *testing.T, content string) (path, digest string) {
	t.Helper()
	path = filepath.Join(t.TempDir(), "localdive.bin")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(content))
	return path, hex.EncodeToString(sum[:])
}

// selfArtifact returns the running test binary and its sha256, to be used as
// the pinned localdive artifact in tests that need a real child process.
func selfArtifact(t *testing.T) (path, digest string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	return exe, hex.EncodeToString(sum[:])
}

func startHelper(t *testing.T, mode string) *Child {
	t.Helper()
	path, digest := selfArtifact(t)
	c, err := Start(context.Background(), Pin{Repo: PinRepo, Commit: PinCommit, Digest: digest}, path, helperArgs(mode))
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	return c
}

func TestPinConstants(t *testing.T) {
	if len(PinCommit) != 40 {
		t.Fatalf("PinCommit must be a full 40-hex sha, got %q", PinCommit)
	}
	if !strings.HasPrefix(PinRepo, "https://") {
		t.Fatalf("PinRepo must be https: %q", PinRepo)
	}
}

func TestUnpinnedRefusesToStart(t *testing.T) {
	artifact, _ := writeArtifact(t, "x")
	_, err := Start(context.Background(), Pin{}, artifact, nil)
	if err != ErrPinUnset {
		t.Fatalf("want ErrPinUnset, got %v", err)
	}
}

// The artifact is not executable and the path is not a real binary, so any
// attempt to spawn would fail with an exec error. ErrPinMismatch proves the
// check ran before spawn.
func TestChecksumMismatchNeverSpawns(t *testing.T) {
	artifact, _ := writeArtifact(t, "payload")
	pin := Pin{Repo: PinRepo, Commit: PinCommit, Digest: strings.Repeat("0", 64)}
	_, err := Start(context.Background(), pin, artifact, nil)
	if err != ErrPinMismatch {
		t.Fatalf("want ErrPinMismatch before spawn, got %v", err)
	}
}

func TestMalformedDigestRejected(t *testing.T) {
	artifact, _ := writeArtifact(t, "x")
	if err := VerifyArtifact(artifact, "not-hex"); err == nil {
		t.Fatal("malformed digest accepted")
	}
}

func TestToolMapExposesOnlyAllowed(t *testing.T) {
	want := map[string]string{
		"status": "status", "screenshot": "screenshot", "locate": "locate",
		"click": "click", "type_text": "type_text", "press_keys": "press_keys",
		"scroll": "scroll", "open": "open",
	}
	for action, tool := range want {
		got, err := ToolFor(action)
		if err != nil || got != tool {
			t.Fatalf("ToolFor(%q) = %q, %v; want %q", action, got, err, tool)
		}
	}
	for _, action := range []string{"listen", "say", "run_task", "launch_missiles", ""} {
		if _, err := ToolFor(action); err == nil {
			t.Fatalf("ToolFor(%q) accepted; must refuse", action)
		}
	}
}

func TestArgsWhitelist(t *testing.T) {
	if _, err := Args("click", map[string]any{"x": 1, "y": 2}); err != nil {
		t.Fatalf("valid click args refused: %v", err)
	}
	if _, err := Args("click", map[string]any{"x": 1, "shell": "rm -rf /"}); err == nil {
		t.Fatal("unknown key accepted")
	}
	if _, err := Args("status", map[string]any{"x": 1}); err == nil {
		t.Fatal("status accepted args")
	}
}

func TestCallRoundTripOverStdio(t *testing.T) {
	c := startHelper(t, "ok")
	defer c.Close()

	raw, err := c.Call(context.Background(), "click", map[string]any{"x": 10, "y": 20})
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	var got struct {
		Tool string         `json:"tool"`
		Args map[string]any `json:"args"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.Tool != "click" || got.Args["x"] != float64(10) || got.Args["y"] != float64(20) {
		t.Fatalf("unexpected echo: %+v", got)
	}
}

func TestRefusedActionNeverReachesChild(t *testing.T) {
	c := startHelper(t, "ok")
	defer c.Close()
	if _, err := c.Call(context.Background(), "say", map[string]any{"text": "hi"}); err == nil {
		t.Fatal("say was forwarded")
	}
}

// C3: a child that never sends a newline must hit the size cap, not grow memory.
func TestOversizeResponseRejected(t *testing.T) {
	c := startHelper(t, "oversize")
	defer c.Close()
	_, err := c.Call(context.Background(), "click", map[string]any{"x": 1, "y": 1})
	if err == nil || !strings.Contains(err.Error(), "exceeds size cap") {
		t.Fatalf("want size-cap error, got %v", err)
	}
}

// C2: the child must run with the minimal env, never the caller's secrets.
func TestChildEnvIsMinimal(t *testing.T) {
	t.Setenv("KNIRV_TEST_SECRET", "s3cret-value")
	c := startHelper(t, "env")
	defer c.Close()
	raw, err := c.Call(context.Background(), "status", nil)
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	var got struct {
		Env []string `json:"env"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	allowed := map[string]bool{}
	for _, kv := range minimalEnv() {
		allowed[kv] = true
	}
	for _, kv := range got.Env {
		if strings.Contains(kv, "KNIRV_TEST_SECRET") || strings.Contains(kv, "s3cret") {
			t.Fatalf("parent secret leaked into child env: %q", kv)
		}
		if !allowed[kv] {
			t.Fatalf("child env entry not in minimal set: %q", kv)
		}
	}
}

// C4: Close must return even while a request is blocked on a hung child.
func TestHungChildCloseReturns(t *testing.T) {
	c := startHelper(t, "hang")
	callDone := make(chan struct{})
	go func() {
		_, _ = c.Call(context.Background(), "click", map[string]any{"x": 1, "y": 1})
		close(callDone)
	}()
	time.Sleep(100 * time.Millisecond) // let the request block on the child

	closed := make(chan struct{})
	go func() {
		_ = c.Close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(10 * time.Second):
		t.Fatal("Close blocked on a hung child")
	}
	select {
	case <-callDone:
	case <-time.After(10 * time.Second):
		t.Fatal("blocked Call did not return after Close")
	}
}
