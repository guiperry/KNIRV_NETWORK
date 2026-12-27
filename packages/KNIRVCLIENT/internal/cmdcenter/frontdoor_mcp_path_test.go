package cmdcenter

import "testing"

// The /svc/mcp/ route must land on MCPEngine's /api/v1/mcp base, since
// MCPEngine serves nothing at its root (T-663).
func TestFrontDoorMCPUpstreamBasePath(t *testing.T) {
	cfg, err := FrontDoorConfig("tok")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range cfg.Routes {
		if r.Prefix == "/svc/mcp/" {
			if r.Upstream.Path != "/api/v1/mcp" {
				t.Fatalf("mcp upstream path %q, want /api/v1/mcp", r.Upstream.Path)
			}
			return
		}
	}
	t.Fatal("no /svc/mcp/ route")
}
