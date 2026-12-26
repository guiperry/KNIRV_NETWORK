package configwriter

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/gorilla/mux"
)

func TestUnregisterFromOneAgentKeepsOthers(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "agent.json")
	if err := os.WriteFile(cfg, []byte(`{"mcpServers":{"srv":{"command":"npx"},"other":{"command":"uvx"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	w := NewConfigWriterService(NewAgentDiscoveryService(), filepath.Join(dir, "data"))
	loc := AgentConfigLocation{AgentName: "claude-code", ConfigPath: cfg, Format: "json", MCPKey: "mcpServers", Found: true}

	res := w.removeFromAgentConfig(loc, "srv")
	if !res.Success {
		t.Fatalf("unregister failed: %s", res.Error)
	}
	data, _ := os.ReadFile(cfg)
	var got map[string]map[string]interface{}
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if _, ok := got["mcpServers"]["srv"]; ok {
		t.Fatal("srv still present after unregister")
	}
	if _, ok := got["mcpServers"]["other"]; !ok {
		t.Fatal("unrelated server removed")
	}
}

func TestUnregisterUnknownAgentRefused(t *testing.T) {
	w := NewConfigWriterService(NewAgentDiscoveryService(), t.TempDir())
	_, err := w.UnregisterServerFromAgent(context.Background(), "srv", "no-such-agent-xyz")
	if !errors.Is(err, ErrUnknownAgent) {
		t.Fatalf("want ErrUnknownAgent, got %v", err)
	}
}

func TestUnregisterAgentRouteUnknownIs404(t *testing.T) {
	w := NewConfigWriterService(NewAgentDiscoveryService(), t.TempDir())
	r := mux.NewRouter()
	w.RegisterHandlers(r)
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/mcp/agents/no-such-agent-xyz/servers/srv", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("want 404, got %d", rec.Code)
	}
}
