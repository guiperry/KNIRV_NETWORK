package localdive

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sync"
)

const maxLineBytes = 4 << 20

type rpcRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      *int64 `json:"id,omitempty"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type rpcResponse struct {
	ID     *int64          `json:"id"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// Child is a running localdive process spoken to over stdio (MCP JSON-RPC,
// newline-delimited). Requests are serialized.
type Child struct {
	mu     sync.Mutex
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	out    *bufio.Reader
	nextID int64
}

// minimalEnv is the only environment a child ever receives. The caller's
// environment is never inherited (no secrets leak into the child).
func minimalEnv() []string {
	return []string{"PATH=/usr/bin:/bin", "LANG=C.UTF-8", "LC_ALL=C.UTF-8"}
}

// Start verifies the artifact at artifactPath against pin, then executes that
// same file with args (argv, no shell) and minimalEnv. There is no separate
// binary parameter: the process that runs is always the verified artifact.
// Verification runs first, so a mismatched or unpinned artifact never spawns.
func Start(ctx context.Context, pin Pin, artifactPath string, args []string) (*Child, error) {
	if err := VerifyArtifact(artifactPath, pin.Digest); err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, artifactPath, args...)
	cmd.Env = minimalEnv()
	cmd.Stderr = io.Discard
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("localdive: stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("localdive: stdout pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("localdive: start: %w", err)
	}
	c := &Child{cmd: cmd, stdin: stdin, out: bufio.NewReaderSize(stdout, 64<<10)}
	_, err = c.request(ctx, "initialize", map[string]any{
		"protocolVersion": "2024-11-05",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "knirvclient", "version": "0"},
	})
	if err != nil {
		c.Close()
		return nil, err
	}
	if err := c.notify("notifications/initialized"); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

// Call maps action to its localdive tool, validates args, and runs tools/call.
func (c *Child) Call(ctx context.Context, action string, args map[string]any) (json.RawMessage, error) {
	tool, err := ToolFor(action)
	if err != nil {
		return nil, err
	}
	clean, err := Args(action, args)
	if err != nil {
		return nil, err
	}
	return c.request(ctx, "tools/call", map[string]any{"name": tool, "arguments": clean})
}

// Close kills the child, waits for any in-flight request to return (it can
// only return once the child's stdout closes), then reaps the process. It
// never blocks on a hung child: kill comes before taking the lock.
func (c *Child) Close() error {
	_ = c.cmd.Process.Kill()
	c.mu.Lock()
	defer c.mu.Unlock()
	_ = c.stdin.Close()
	return c.cmd.Wait()
}

func (c *Child) write(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	_, err = c.stdin.Write(b)
	return err
}

func (c *Child) notify(method string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.write(rpcRequest{JSONRPC: "2.0", Method: method})
}

var errTooLarge = errors.New("localdive: response exceeds size cap")

// readLine reads one newline-terminated line. The size cap is enforced while
// reading: each buffered chunk is checked before it is appended, so memory
// stays under maxLineBytes plus one reader buffer, even for a child that
// never sends a newline.
func (c *Child) readLine() ([]byte, error) {
	var line []byte
	for {
		chunk, err := c.out.ReadSlice('\n')
		if len(line)+len(chunk) > maxLineBytes {
			return nil, errTooLarge
		}
		line = append(line, chunk...)
		if err == nil {
			return line, nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return nil, fmt.Errorf("localdive: read: %w", err)
	}
}

func (c *Child) request(ctx context.Context, method string, params any) (json.RawMessage, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.nextID++
	id := c.nextID
	if err := c.write(rpcRequest{JSONRPC: "2.0", ID: &id, Method: method, Params: params}); err != nil {
		return nil, fmt.Errorf("localdive: write: %w", err)
	}
	type readResult struct {
		raw []byte
		err error
	}
	ch := make(chan readResult, 1)
	go func() {
		raw, err := c.readLine()
		ch <- readResult{raw, err}
	}()
	select {
	case <-ctx.Done():
		_ = c.cmd.Process.Kill()
		<-ch
		return nil, ctx.Err()
	case r := <-ch:
		if r.err != nil {
			if errors.Is(r.err, errTooLarge) {
				// The child is still writing; stop it rather than read on.
				_ = c.cmd.Process.Kill()
			}
			return nil, r.err
		}
		var resp rpcResponse
		if err := json.Unmarshal(r.raw, &resp); err != nil {
			return nil, fmt.Errorf("localdive: bad response: %w", err)
		}
		if resp.ID == nil || *resp.ID != id {
			return nil, errors.New("localdive: response id mismatch")
		}
		if resp.Error != nil {
			return nil, fmt.Errorf("localdive: %s", resp.Error.Message)
		}
		return resp.Result, nil
	}
}
