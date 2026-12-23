package configwriter

import (
	"context"
	"testing"

	"mcp_engine/internal/inference"
)

// E15: a server with no stored plan is never written as a default "npx" entry.
func TestRegisterServerRefusesNilPlan(t *testing.T) {
	w := NewConfigWriterService(NewAgentDiscoveryService(), t.TempDir())
	res, err := w.RegisterServer(context.Background(), "any-id", nil, nil, nil)
	if err == nil {
		t.Fatal("nil plan accepted; would write a default command")
	}
	if res != nil {
		t.Fatalf("results returned for a refused registration: %+v", res)
	}
}

// E15: the stored plan is looked up through the configured source.
func TestStoredPlanUsesSource(t *testing.T) {
	w := NewConfigWriterService(NewAgentDiscoveryService(), t.TempDir())
	if _, err := w.StoredPlan("x"); err == nil {
		t.Fatal("StoredPlan without a source should fail")
	}
	w.SetPlanSource(func(id string) (*inference.InstallationPlan, error) {
		return &inference.InstallationPlan{ServerName: id, MCPConfig: inference.MCPConfigSpec{Command: "run-" + id}}, nil
	})
	p, err := w.StoredPlan("x")
	if err != nil || p.MCPConfig.Command != "run-x" {
		t.Fatalf("stored plan not used: %+v, %v", p, err)
	}
}
