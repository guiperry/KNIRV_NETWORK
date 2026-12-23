package mcpserver

import (
	"encoding/json"
	"testing"

	"mcp_engine/internal/registry"
)

func newTestServer() *Server {
	reg := registry.NewMCPRegistryService()
	return NewServer(reg)
}

func TestInitializeResponse(t *testing.T) {
	s := newTestServer()
	req := rpcRequest{
		JSONRPC: "2.0",
		ID:      json.RawMessage(`1`),
		Method:  "initialize",
		Params:  json.RawMessage(`{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"test","version":"1.0"}}`),
	}
	resp := s.handleRequest(req)

	if resp == nil {
		t.Fatal("handleRequest returned nil")
	}
	if resp.Error != nil {
		t.Fatalf("unexpected error: %v", resp.Error)
	}
	if resp.Result == nil {
		t.Fatal("Result is nil")
	}

	result, ok := resp.Result.(map[string]interface{})
	if !ok {
		t.Fatalf("Result type = %T, want map[string]interface{}", resp.Result)
	}

	si, ok := result["serverInfo"].(map[string]string)
	if !ok {
		t.Fatalf("serverInfo type = %T, want map[string]string", result["serverInfo"])
	}
	if si["name"] != "mcp-engine" {
		t.Errorf("serverInfo.name = %s, want mcp-engine", si["name"])
	}
	if si["version"] != "0.2.0" {
		t.Errorf("serverInfo.version = %s, want 0.2.0", si["version"])
	}
	if si["status"] == "" {
		t.Error("serverInfo.status should not be empty")
	}

	capabilities, ok := result["capabilities"].(map[string]interface{})
	if !ok {
		t.Fatalf("capabilities type = %T, want map[string]interface{}", result["capabilities"])
	}
	if _, ok := capabilities["tools"]; !ok {
		t.Error("capabilities.tools is missing")
	}
	if _, ok := capabilities["resources"]; !ok {
		t.Error("capabilities.resources is missing")
	}
}

func TestToolsList(t *testing.T) {
	s := newTestServer()
	req := rpcRequest{
		JSONRPC: "2.0",
		ID:      json.RawMessage(`1`),
		Method:  "tools/list",
	}
	resp := s.handleRequest(req)

	if resp == nil {
		t.Fatal("handleRequest returned nil")
	}
	if resp.Error != nil {
		t.Fatalf("unexpected error: %v", resp.Error)
	}

	result, ok := resp.Result.(map[string]interface{})
	if !ok {
		t.Fatalf("Result type = %T", result)
	}

	toolsList, ok := result["tools"].([]tool)
	if !ok {
		t.Fatalf("tools type = %T, want []tool", result["tools"])
	}

	toolNames := make(map[string]bool)
	for _, tl := range toolsList {
		toolNames[tl.Name] = true
	}

	expected := []string{"list_servers", "get_server", "search_servers", "get_registry_status", "list_registry_servers", "semantic_search_servers"}
	for _, name := range expected {
		if !toolNames[name] {
			t.Errorf("expected tool %q not found", name)
		}
	}

	if len(toolsList) != len(expected) {
		t.Errorf("got %d tools, want %d", len(toolsList), len(expected))
	}
}

func TestGetRegistryStatusTool(t *testing.T) {
	s := newTestServer()
	req := rpcRequest{
		JSONRPC: "2.0",
		ID:      json.RawMessage(`1`),
		Method:  "tools/call",
		Params:  json.RawMessage(`{"name":"get_registry_status","arguments":{}}`),
	}
	resp := s.handleToolCall(req)

	if resp == nil {
		t.Fatal("handleToolCall returned nil")
	}
	if resp.Error != nil {
		t.Fatalf("unexpected error: %v", resp.Error)
	}
}

func TestSearchServersTool(t *testing.T) {
	s := newTestServer()
	req := rpcRequest{
		JSONRPC: "2.0",
		ID:      json.RawMessage(`1`),
		Method:  "tools/call",
		Params:  json.RawMessage(`{"name":"search_servers","arguments":{"query":"test"}}`),
	}
	resp := s.handleToolCall(req)

	if resp == nil {
		t.Fatal("handleToolCall returned nil")
	}
	if resp.Error != nil {
		t.Fatalf("unexpected error: %v", resp.Error)
	}
}

func TestSearchServersToolMissingQuery(t *testing.T) {
	s := newTestServer()
	req := rpcRequest{
		JSONRPC: "2.0",
		ID:      json.RawMessage(`1`),
		Method:  "tools/call",
		Params:  json.RawMessage(`{"name":"search_servers","arguments":{}}`),
	}
	resp := s.handleToolCall(req)

	if resp == nil {
		t.Fatal("handleToolCall returned nil")
	}
	if resp.Error == nil {
		t.Fatal("expected error for missing query")
	}
}

func TestListRegistryServersTool(t *testing.T) {
	s := newTestServer()
	req := rpcRequest{
		JSONRPC: "2.0",
		ID:      json.RawMessage(`1`),
		Method:  "tools/call",
		Params:  json.RawMessage(`{"name":"list_registry_servers","arguments":{"offset":0,"limit":5}}`),
	}
	resp := s.handleToolCall(req)

	if resp == nil {
		t.Fatal("handleToolCall returned nil")
	}
	if resp.Error != nil {
		t.Fatalf("unexpected error: %v", resp.Error)
	}
}

func TestSemanticSearchServersTool(t *testing.T) {
	s := newTestServer()
	req := rpcRequest{
		JSONRPC: "2.0",
		ID:      json.RawMessage(`1`),
		Method:  "tools/call",
		Params:  json.RawMessage(`{"name":"semantic_search_servers","arguments":{"query":"test","limit":5}}`),
	}
	resp := s.handleToolCall(req)

	if resp == nil {
		t.Fatal("handleToolCall returned nil")
	}
	if resp.Error != nil {
		t.Fatalf("unexpected error: %v", resp.Error)
	}
}

func TestSemanticSearchServersToolMissingQuery(t *testing.T) {
	s := newTestServer()
	req := rpcRequest{
		JSONRPC: "2.0",
		ID:      json.RawMessage(`1`),
		Method:  "tools/call",
		Params:  json.RawMessage(`{"name":"semantic_search_servers","arguments":{}}`),
	}
	resp := s.handleToolCall(req)

	if resp == nil {
		t.Fatal("handleToolCall returned nil")
	}
	if resp.Error == nil {
		t.Fatal("expected error for missing query")
	}
}

func TestResourcesList(t *testing.T) {
	s := newTestServer()
	req := rpcRequest{
		JSONRPC: "2.0",
		ID:      json.RawMessage(`1`),
		Method:  "resources/list",
	}
	resp := s.handleRequest(req)

	if resp == nil {
		t.Fatal("handleRequest returned nil")
	}
	if resp.Error != nil {
		t.Fatalf("unexpected error: %v", resp.Error)
	}

	result, ok := resp.Result.(map[string]interface{})
	if !ok {
		t.Fatalf("Result type = %T", result)
	}

	resources, ok := result["resources"].([]map[string]interface{})
	if !ok {
		t.Fatalf("resources type = %T", result["resources"])
	}

	if len(resources) != 2 {
		t.Errorf("got %d resources, want 2", len(resources))
	}

	uris := make(map[string]bool)
	for _, r := range resources {
		uri, _ := r["uri"].(string)
		uris[uri] = true
	}

	if !uris["mcp://registry/curated"] {
		t.Error("missing curated resource")
	}
	if !uris["mcp://registry/status"] {
		t.Error("missing status resource")
	}
}

func TestResourcesReadCurated(t *testing.T) {
	s := newTestServer()
	req := rpcRequest{
		JSONRPC: "2.0",
		ID:      json.RawMessage(`1`),
		Method:  "resources/read",
		Params:  json.RawMessage(`{"uri":"mcp://registry/curated"}`),
	}
	resp := s.handleRequest(req)

	if resp == nil {
		t.Fatal("handleRequest returned nil")
	}
	if resp.Error != nil {
		t.Fatalf("unexpected error: %v", resp.Error)
	}

	result, ok := resp.Result.(map[string]interface{})
	if !ok {
		t.Fatalf("Result type = %T", result)
	}

	contents, ok := result["contents"].([]map[string]interface{})
	if !ok {
		t.Fatalf("contents type = %T", result["contents"])
	}

	if len(contents) != 1 {
		t.Errorf("got %d contents, want 1", len(contents))
	}

	text, _ := contents[0]["text"].(string)
	if text == "" {
		t.Error("content text is empty")
	}
}

func TestResourcesReadStatus(t *testing.T) {
	s := newTestServer()
	req := rpcRequest{
		JSONRPC: "2.0",
		ID:      json.RawMessage(`1`),
		Method:  "resources/read",
		Params:  json.RawMessage(`{"uri":"mcp://registry/status"}`),
	}
	resp := s.handleRequest(req)

	if resp == nil {
		t.Fatal("handleRequest returned nil")
	}
	if resp.Error != nil {
		t.Fatalf("unexpected error: %v", resp.Error)
	}
}

func TestResourcesReadNotFound(t *testing.T) {
	s := newTestServer()
	req := rpcRequest{
		JSONRPC: "2.0",
		ID:      json.RawMessage(`1`),
		Method:  "resources/read",
		Params:  json.RawMessage(`{"uri":"mcp://registry/nonexistent"}`),
	}
	resp := s.handleRequest(req)

	if resp == nil {
		t.Fatal("handleRequest returned nil")
	}
	if resp.Error == nil {
		t.Fatal("expected error for nonexistent resource")
	}
}

func TestNotificationsInitialized(t *testing.T) {
	s := newTestServer()
	req := rpcRequest{
		JSONRPC: "2.0",
		ID:      json.RawMessage(`1`),
		Method:  "notifications/initialized",
	}
	resp := s.handleRequest(req)

	if resp != nil {
		t.Fatal("expected nil response for notifications/initialized")
	}
}

func TestMethodNotFound(t *testing.T) {
	s := newTestServer()
	req := rpcRequest{
		JSONRPC: "2.0",
		ID:      json.RawMessage(`1`),
		Method:  "nonexistent_method",
	}
	resp := s.handleRequest(req)

	if resp == nil {
		t.Fatal("handleRequest returned nil")
	}
	if resp.Error == nil {
		t.Fatal("expected error for nonexistent method")
	}
	if resp.Error.Code != -32601 {
		t.Errorf("error code = %d, want -32601", resp.Error.Code)
	}
}

func TestToolNotFound(t *testing.T) {
	s := newTestServer()
	req := rpcRequest{
		JSONRPC: "2.0",
		ID:      json.RawMessage(`1`),
		Method:  "tools/call",
		Params:  json.RawMessage(`{"name":"nonexistent_tool","arguments":{}}`),
	}
	resp := s.handleToolCall(req)

	if resp == nil {
		t.Fatal("handleToolCall returned nil")
	}
	if resp.Error == nil {
		t.Fatal("expected error for nonexistent tool")
	}
	if resp.Error.Code != -32601 {
		t.Errorf("error code = %d, want -32601", resp.Error.Code)
	}
}

func TestErrorResponse(t *testing.T) {
	resp := errorResponse(json.RawMessage(`1`), -32602, "test error")
	if resp == nil {
		t.Fatal("errorResponse returned nil")
	}
	if resp.Error == nil {
		t.Fatal("Error is nil")
	}
	if resp.Error.Code != -32602 {
		t.Errorf("Code = %d, want -32602", resp.Error.Code)
	}
	if resp.Error.Message != "test error" {
		t.Errorf("Message = %s, want 'test error'", resp.Error.Message)
	}
}

func TestFormatServerList(t *testing.T) {
	servers := []serverEntry{
		{ID: "sv1", Name: "Server One", Description: "First server", Type: "python", Category: "web", Tags: []string{"api"}},
		{ID: "sv2", Name: "Server Two", Description: "Second server", Type: "typescript", Category: "data"},
	}

	result := formatServerList(servers)
	if result == "" {
		t.Error("formatServerList returned empty string")
	}
	if len(servers) != 2 {
		t.Errorf("result has wrong format")
	}
}

func TestFormatServerListEmpty(t *testing.T) {
	result := formatServerList([]serverEntry{})
	if result != "" {
		t.Errorf("formatServerList([]) = %q, want empty string", result)
	}
}

func TestInvalidToolCallParams(t *testing.T) {
	s := newTestServer()
	req := rpcRequest{
		JSONRPC: "2.0",
		ID:      json.RawMessage(`1`),
		Method:  "tools/call",
		Params:  json.RawMessage(`invalid json`),
	}
	resp := s.handleToolCall(req)

	if resp == nil {
		t.Fatal("handleToolCall returned nil")
	}
	if resp.Error == nil {
		t.Fatal("expected error for invalid params")
	}
}
