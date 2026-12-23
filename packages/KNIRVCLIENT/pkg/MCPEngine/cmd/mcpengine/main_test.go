package main

import "testing"

// E23: the port comes from --port, then MCP_ENGINE_PORT, then 9801. ports.config is not read.
func TestDefaultPort(t *testing.T) {
	t.Setenv("MCP_ENGINE_PORT", "")
	if got := defaultPort(); got != "9801" {
		t.Fatalf("default port %q, want 9801", got)
	}
	t.Setenv("MCP_ENGINE_PORT", "9900")
	if got := defaultPort(); got != "9900" {
		t.Fatalf("env port %q, want 9900", got)
	}
}
