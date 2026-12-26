// Package capabilities reports an MCP server's tools, resources and prompts.
//
// The probe starts the server's run command in a fresh process, speaks MCP over
// stdio (newline-delimited JSON-RPC 2.0), and stops the process. It never talks
// to the instance the lifecycle service runs, because that process's pipes are
// owned by the lifecycle. Stderr is discarded: it can echo configured secrets.
package capabilities

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"time"
)

// protocolVersion is the MCP revision the probe requests.
const protocolVersion = "2024-11-05"

// maxLine bounds one JSON-RPC line from the server.
const maxLine = 4 << 20

// probeTimeout bounds one whole probe. A var so tests can shorten it.
var probeTimeout = 20 * time.Second

// ErrNoCommand is returned when the server has no run command to start.
var ErrNoCommand = errors.New("server has no run command")

// Tool, Resource and Prompt mirror the MCP list results. Schemas stay raw.
type Tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"inputSchema,omitempty"`
}

type Resource struct {
	URI         string `json:"uri"`
	Name        string `json:"name,omitempty"`
	MimeType    string `json:"mimeType,omitempty"`
	Description string `json:"description,omitempty"`
}

type Prompt struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Arguments   json.RawMessage `json:"arguments,omitempty"`
}

// Result is the GET /servers/{id}/capabilities body. Lists are never null.
type Result struct {
	ServerID  string     `json:"server_id"`
	Tools     []Tool     `json:"tools"`
	Resources []Resource `json:"resources"`
	Prompts   []Prompt   `json:"prompts"`
}

type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  interface{}     `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

const methodNotFound = -32601

// Probe starts command with args and env (KEY=VALUE, appended to the host
// environment as the lifecycle does), lists capabilities, and stops the process.
// A server that does not implement resources or prompts yields an empty list.
func Probe(ctx context.Context, serverID, command string, args, env []string) (*Result, error) {
	if command == "" {
		return nil, ErrNoCommand
	}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, command, args...)
	// Minimal host env: PATH and HOME only, plus the server's own configured env.
	// The host environment (tokens, cloud creds) must not reach the server process.
	base := make([]string, 0, 2+len(env))
	for _, k := range []string{"PATH", "HOME"} {
		if v, ok := os.LookupEnv(k); ok {
			base = append(base, k+"="+v)
		}
	}
	cmd.Env = append(base, env...)
	cmd.Stderr = io.Discard
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("stdout pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start server: %w", err)
	}
	defer func() {
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64*1024), maxLine)
	enc := json.NewEncoder(stdin)

	await := func(id int) (json.RawMessage, *rpcError, error) {
		want := strconv.Itoa(id)
		for scanner.Scan() {
			var m rpcMessage
			if json.Unmarshal(scanner.Bytes(), &m) != nil {
				continue // servers may print non-JSON lines; skip them
			}
			if string(m.ID) != want {
				continue // notifications and other responses
			}
			return m.Result, m.Error, nil
		}
		if ctx.Err() != nil {
			return nil, nil, fmt.Errorf("probe timed out: %w", ctx.Err())
		}
		if err := scanner.Err(); err != nil {
			return nil, nil, fmt.Errorf("read server output: %w", err)
		}
		return nil, nil, errors.New("server exited before answering")
	}
	call := func(id int, method string, params interface{}) (json.RawMessage, *rpcError, error) {
		if err := enc.Encode(rpcMessage{JSONRPC: "2.0", ID: json.RawMessage(strconv.Itoa(id)), Method: method, Params: params}); err != nil {
			return nil, nil, fmt.Errorf("write %s: %w", method, err)
		}
		return await(id)
	}

	initParams := map[string]interface{}{
		"protocolVersion": protocolVersion,
		"capabilities":    map[string]interface{}{},
		"clientInfo":      map[string]interface{}{"name": "mcpengine-probe", "version": "0.2.0"},
	}
	if _, rpcErr, err := call(1, "initialize", initParams); err != nil {
		return nil, fmt.Errorf("initialize: %w", err)
	} else if rpcErr != nil {
		return nil, fmt.Errorf("initialize rejected: %s", rpcErr.Message)
	}
	if err := enc.Encode(rpcMessage{JSONRPC: "2.0", Method: "notifications/initialized"}); err != nil {
		return nil, fmt.Errorf("write initialized: %w", err)
	}

	res := &Result{ServerID: serverID, Tools: []Tool{}, Resources: []Resource{}, Prompts: []Prompt{}}

	toolsRaw, toolsErr, err := call(2, "tools/list", map[string]interface{}{})
	if err != nil {
		return nil, fmt.Errorf("tools/list: %w", err)
	}
	if toolsErr == nil {
		var out struct {
			Tools []Tool `json:"tools"`
		}
		if err := json.Unmarshal(toolsRaw, &out); err != nil {
			return nil, fmt.Errorf("tools/list result: %w", err)
		}
		if out.Tools != nil {
			res.Tools = out.Tools
		}
	}

	resRaw, resErr, err := call(3, "resources/list", map[string]interface{}{})
	if err != nil {
		return nil, fmt.Errorf("resources/list: %w", err)
	}
	if resErr == nil {
		var out struct {
			Resources []Resource `json:"resources"`
		}
		if err := json.Unmarshal(resRaw, &out); err != nil {
			return nil, fmt.Errorf("resources/list result: %w", err)
		}
		if out.Resources != nil {
			res.Resources = out.Resources
		}
	}

	promptsRaw, promptsErr, err := call(4, "prompts/list", map[string]interface{}{})
	if err != nil {
		return nil, fmt.Errorf("prompts/list: %w", err)
	}
	if promptsErr == nil {
		var out struct {
			Prompts []Prompt `json:"prompts"`
		}
		if err := json.Unmarshal(promptsRaw, &out); err != nil {
			return nil, fmt.Errorf("prompts/list result: %w", err)
		}
		if out.Prompts != nil {
			res.Prompts = out.Prompts
		}
	}
	return res, nil
}
