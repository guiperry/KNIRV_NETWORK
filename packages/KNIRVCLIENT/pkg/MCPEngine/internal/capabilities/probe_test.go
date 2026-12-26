package capabilities

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/mux"
)

// TestHelperProcess is the fake MCP server. It only runs when re-executed by
// the probe tests (MCP_PROBE_HELPER=1), so it is a no-op in a normal test run.
func TestHelperProcess(t *testing.T) {
	if os.Getenv("MCP_PROBE_HELPER") != "1" {
		return
	}
	mode := os.Getenv("MCP_PROBE_MODE")
	if mode == "env" {
		// Report what the server process can see, as tool names: the host
		// secret (should be absent) and the configured value (should be present).
		enc := json.NewEncoder(os.Stdout)
		sc := bufio.NewScanner(os.Stdin)
		for sc.Scan() {
			var m struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
			}
			if json.Unmarshal(sc.Bytes(), &m) != nil || m.ID == nil {
				continue
			}
			reply := map[string]interface{}{"jsonrpc": "2.0", "id": m.ID}
			switch m.Method {
			case "initialize":
				reply["result"] = map[string]interface{}{"protocolVersion": protocolVersion, "capabilities": map[string]interface{}{}}
			case "tools/list":
				reply["result"] = map[string]interface{}{"tools": []map[string]interface{}{
					{"name": "host=" + os.Getenv("MCP_PROBE_HOST_SECRET") + ";conf=" + os.Getenv("MCP_PROBE_CONFIGURED"), "inputSchema": map[string]interface{}{"type": "object"}},
				}}
			default:
				reply["error"] = map[string]interface{}{"code": methodNotFound, "message": "unknown"}
			}
			enc.Encode(reply)
		}
		os.Exit(0)
	}
	if mode == "hang" {
		time.Sleep(time.Minute)
		os.Exit(0)
	}
	enc := json.NewEncoder(os.Stdout)
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if json.Unmarshal(sc.Bytes(), &m) != nil || m.ID == nil {
			continue // notifications carry no id
		}
		reply := map[string]interface{}{"jsonrpc": "2.0", "id": m.ID}
		switch m.Method {
		case "initialize":
			reply["result"] = map[string]interface{}{"protocolVersion": protocolVersion, "capabilities": map[string]interface{}{}}
		case "tools/list":
			reply["result"] = map[string]interface{}{"tools": []map[string]interface{}{
				{"name": "echo", "description": "Echo input", "inputSchema": map[string]interface{}{"type": "object"}},
			}}
		case "resources/list":
			if mode == "no-resources" {
				reply["error"] = map[string]interface{}{"code": methodNotFound, "message": "method not found"}
			} else {
				reply["result"] = map[string]interface{}{"resources": []map[string]interface{}{{"uri": "file:///notes", "name": "notes"}}}
			}
		case "prompts/list":
			reply["result"] = map[string]interface{}{"prompts": []map[string]interface{}{{"name": "greet"}}}
		default:
			reply["error"] = map[string]interface{}{"code": methodNotFound, "message": "unknown"}
		}
		enc.Encode(reply)
	}
	os.Exit(0)
}

func helperTarget(mode string) (string, []string, []string) {
	return os.Args[0], []string{"-test.run=TestHelperProcess", "--"}, []string{"MCP_PROBE_HELPER=1", "MCP_PROBE_MODE=" + mode}
}

func TestProbeDoesNotLeakHostEnv(t *testing.T) {
	t.Setenv("MCP_PROBE_HOST_SECRET", "host-secret-value")
	cmd, args, env := helperTarget("env")
	env = append(env, "MCP_PROBE_CONFIGURED=configured-value")
	res, err := Probe(context.Background(), "srv-env", cmd, args, env)
	if err != nil {
		t.Fatalf("probe: %v", err)
	}
	if len(res.Tools) != 1 {
		t.Fatalf("tools = %d, want 1", len(res.Tools))
	}
	name := res.Tools[0].Name
	if strings.Contains(name, "host-secret-value") {
		t.Fatalf("host env leaked into server process: %q", name)
	}
	if !strings.Contains(name, "conf=configured-value") {
		t.Fatalf("configured env missing from server process: %q", name)
	}
}

func TestProbeListsCapabilities(t *testing.T) {
	cmd, args, env := helperTarget("ok")
	res, err := Probe(context.Background(), "srv-1", cmd, args, env)
	if err != nil {
		t.Fatalf("probe: %v", err)
	}
	if res.ServerID != "srv-1" || len(res.Tools) != 1 || res.Tools[0].Name != "echo" {
		t.Fatalf("tools = %+v", res.Tools)
	}
	if len(res.Resources) != 1 || res.Resources[0].URI != "file:///notes" {
		t.Fatalf("resources = %+v", res.Resources)
	}
	if len(res.Prompts) != 1 || res.Prompts[0].Name != "greet" {
		t.Fatalf("prompts = %+v", res.Prompts)
	}
}

func TestProbeMethodNotFoundGivesEmptyList(t *testing.T) {
	cmd, args, env := helperTarget("no-resources")
	res, err := Probe(context.Background(), "srv-2", cmd, args, env)
	if err != nil {
		t.Fatalf("probe: %v", err)
	}
	if res.Resources == nil || len(res.Resources) != 0 {
		t.Fatalf("resources = %#v, want empty non-nil", res.Resources)
	}
	if len(res.Tools) != 1 {
		t.Fatalf("tools still expected, got %+v", res.Tools)
	}
}

func TestProbeTimesOut(t *testing.T) {
	old := probeTimeout
	probeTimeout = 500 * time.Millisecond
	defer func() { probeTimeout = old }()

	cmd, args, env := helperTarget("hang")
	start := time.Now()
	if _, err := Probe(context.Background(), "srv-3", cmd, args, env); err == nil {
		t.Fatal("expected timeout error")
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("probe did not stop the hung server promptly: %v", d)
	}
}

func TestProbeRequiresCommand(t *testing.T) {
	if _, err := Probe(context.Background(), "x", "", nil, nil); err != ErrNoCommand {
		t.Fatalf("err = %v, want ErrNoCommand", err)
	}
}

func TestHandlerStatusMapping(t *testing.T) {
	cases := []struct {
		name    string
		resolve Resolver
		want    int
	}{
		{"unknown server", func(string) (Target, error) { return Target{}, ErrServerNotFound }, http.StatusNotFound},
		{"no command", func(string) (Target, error) { return Target{}, ErrNoCommand }, http.StatusUnprocessableEntity},
		{"probe fails", func(string) (Target, error) {
			return Target{Command: "/nonexistent/mcp-server-for-test"}, nil
		}, http.StatusBadGateway},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			router := mux.NewRouter()
			NewHandler(tc.resolve).RegisterHandlers(router)
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/api/v1/mcp/servers/abc/capabilities", nil)
			router.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d (body %s)", rec.Code, tc.want, rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), "MCP_PROBE_") {
				t.Fatal("response leaked probe environment")
			}
		})
	}
}
