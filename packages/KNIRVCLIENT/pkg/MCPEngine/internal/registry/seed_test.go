package registry

import (
	"os"
	"path/filepath"
	"testing"
)

// A registry.json entry flagged "seed": true must be searchable, have its
// detail returned by GetServerByID (the lookup install uses), and must not
// pull unflagged cache entries into the servers map (T-663, OQ-1197 A).
func TestLoadFromDiskSeedsFlaggedServers(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "registry.json")
	body := `{"servers":[` +
		`{"id":"cowsay","name":"cowsay","description":"Test package","type":"typescript",` +
		`"category":"test","install_command":"npx -y cowsay@1.6.0","run_command":"npx -y cowsay@1.6.0 hi",` +
		`"version":"1.6.0","tags":["test"],"seed":true},` +
		`{"id":"upstream-only","name":"upstream-only","description":"cache only","type":"typescript"}` +
		`],"cursor":"","updated_at":"2026-12-27T00:00:00Z","complete":true}`
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	s := &MCPRegistryService{
		servers:          make(map[string]*MCPServer),
		registryFilePath: path,
	}
	if err := s.loadFromDisk(); err != nil {
		t.Fatalf("loadFromDisk: %v", err)
	}

	sv, err := s.GetServerByID("cowsay")
	if err != nil {
		t.Fatalf("GetServerByID(cowsay): %v", err)
	}
	if sv.InstallCommand != "npx -y cowsay@1.6.0" || sv.Status != "available" {
		t.Fatalf("seeded detail wrong: install=%q status=%q", sv.InstallCommand, sv.Status)
	}

	found := s.GetServers(MCPServerFilter{Search: "cowsay"})
	if len(found) != 1 || found[0].ID != "cowsay" {
		t.Fatalf("search for cowsay returned %d results", len(found))
	}

	if _, err := s.GetServerByID("upstream-only"); err == nil {
		t.Fatal("unflagged cache entry leaked into servers map")
	}
}
