package registry

import (
	"context"
	"testing"
)

func TestGenerateServerID(t *testing.T) {
	s := NewMCPRegistryService()
	tests := []struct {
		input string
		want  string
	}{
		{"Hello World", "hello-world"},
		{"  Spaces  ", "--spaces--"},
		{"Special!@#Chars", "specialchars"},
		{"UpperCase", "uppercase"},
		{"git-server", "git-server"},
		{"", ""},
	}
	for _, tt := range tests {
		got := s.GenerateServerID(tt.input)
		if got != tt.want {
			t.Errorf("GenerateServerID(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}

func TestSearchRegistryCache(t *testing.T) {
	s := NewMCPRegistryService()

	s.registryCacheMutex.Lock()
	s.registryCache = []map[string]interface{}{
		{"name": "test-server", "description": "A test server for testing"},
		{"name": "git-mcp", "description": "Git integration server"},
		{"name": "database-pro", "description": "Database management server"},
	}
	s.registryCacheMutex.Unlock()

	results := s.SearchRegistryCache("test")
	if len(results) != 1 {
		t.Errorf("SearchRegistryCache('test') = %d results, want 1", len(results))
	}

	results = s.SearchRegistryCache("git")
	if len(results) != 1 {
		t.Errorf("SearchRegistryCache('git') = %d results, want 1", len(results))
	}

	results = s.SearchRegistryCache("server")
	if len(results) != 3 {
		t.Errorf("SearchRegistryCache('server') = %d results, want 3", len(results))
	}

	results = s.SearchRegistryCache("NONEXISTENT")
	if len(results) != 0 {
		t.Errorf("SearchRegistryCache('NONEXISTENT') = %d results, want 0", len(results))
	}

	results = s.SearchRegistryCache("")
	if len(results) != 3 {
		t.Errorf("SearchRegistryCache('') = %d results, want 3", len(results))
	}
}

func TestGetRegistryStatus(t *testing.T) {
	s := NewMCPRegistryService()
	status := s.GetRegistryStatus()

	if status.CuratedCount < 0 {
		t.Errorf("CuratedCount = %d, want >= 0", status.CuratedCount)
	}
	if status.RegistryCount < 0 {
		t.Errorf("RegistryCount = %d, want >= 0", status.RegistryCount)
	}
	if status.EmbeddingIndexed < 0 {
		t.Errorf("EmbeddingIndexed = %d, want >= 0", status.EmbeddingIndexed)
	}
	if status.RegistryComplete && status.RegistryCount == 0 {
		t.Error("RegistryComplete is true but RegistryCount is 0")
	}
}

func TestGetRegistryServers(t *testing.T) {
	s := NewMCPRegistryService()

	servers, err := s.GetRegistryServers(context.Background())
	if err != nil {
		t.Errorf("GetRegistryServers() error = %v", err)
	}
	if servers == nil {
		t.Error("GetRegistryServers() returned nil, expected non-nil slice")
	}

	t.Logf("GetRegistryServers() returned %d entries", len(servers))
}

func TestGetEmbeddingIndex(t *testing.T) {
	s := NewMCPRegistryService()
	idx := s.GetEmbeddingIndex()
	if idx == nil {
		t.Error("GetEmbeddingIndex() returned nil")
	}
	if idx.Len() < 0 {
		t.Errorf("Index Len() = %d, want >= 0", idx.Len())
	}
}

func TestEnrichRegistryCache(t *testing.T) {
	s := NewMCPRegistryService()

	s.servers["test-server"] = &MCPServer{
		Name:           "TestServer",
		Description:    "A test server",
		Type:           "python",
		Category:       "web",
		InstallCommand: "uvx test-server",
		RunCommand:     "uvx test-server",
		Tags:           []string{"web", "api"},
		Repository:     "https://github.com/test/test-server",
	}

	s.registryCacheMutex.Lock()
	s.registryCache = []map[string]interface{}{
		{"name": "TestServer", "description": "A test server", "version": "1.0.0"},
		{"name": "OtherServer", "description": "No match", "version": "2.0.0"},
	}
	s.registryCacheMutex.Unlock()

	s.EnrichRegistryCache()

	s.registryCacheMutex.RLock()
	entry := s.registryCache[0]
	s.registryCacheMutex.RUnlock()

	if entry["type"] != "python" {
		t.Errorf("enriched type = %v, want python", entry["type"])
	}
	if entry["category"] != "web" {
		t.Errorf("enriched category = %v, want web", entry["category"])
	}
	if entry["install_command"] != "uvx test-server" {
		t.Errorf("enriched install_command = %v, want uvx test-server", entry["install_command"])
	}

	_, ok := entry["tags"].([]string)
	if !ok {
		t.Errorf("enriched tags should be []string, got %T", entry["tags"])
	}

	s.registryCacheMutex.RLock()
	otherEntry := s.registryCache[1]
	s.registryCacheMutex.RUnlock()

	if otherEntry["type"] != nil {
		t.Errorf("non-matching entry should not be enriched, got type=%v", otherEntry["type"])
	}
}

func TestGetServers(t *testing.T) {
	s := NewMCPRegistryService()

	s.servers["s1"] = &MCPServer{
		ID: "s1", Name: "Server One", Description: "First server",
		Type: "python", Category: "web", Status: "available",
	}
	s.servers["s2"] = &MCPServer{
		ID: "s2", Name: "Server Two", Description: "Second server",
		Type: "typescript", Category: "data", Status: "installed",
	}
	s.servers["s3"] = &MCPServer{
		ID: "s3", Name: "Server Three", Description: "Third server with search term",
		Type: "python", Category: "general", Status: "available",
	}

	all := s.GetServers(MCPServerFilter{})
	if len(all) != 3 {
		t.Errorf("GetServers({}) = %d, want 3", len(all))
	}

	filtered := s.GetServers(MCPServerFilter{Category: "web"})
	if len(filtered) != 1 {
		t.Errorf("GetServers({Category:web}) = %d, want 1", len(filtered))
	}

	filtered = s.GetServers(MCPServerFilter{Type: "python"})
	if len(filtered) != 2 {
		t.Errorf("GetServers({Type:python}) = %d, want 2", len(filtered))
	}

	filtered = s.GetServers(MCPServerFilter{Status: "installed"})
	if len(filtered) != 1 {
		t.Errorf("GetServers({Status:installed}) = %d, want 1", len(filtered))
	}

	filtered = s.GetServers(MCPServerFilter{Search: "search term"})
	if len(filtered) != 1 {
		t.Errorf("GetServers({Search:search term}) = %d, want 1", len(filtered))
	}

	filtered = s.GetServers(MCPServerFilter{Tags: []string{"nonexistent"}})
	if len(filtered) != 0 {
		t.Errorf("GetServers({Tags:nonexistent}) = %d, want 0", len(filtered))
	}
}

func TestGetServerByID(t *testing.T) {
	s := NewMCPRegistryService()
	s.servers["test-id"] = &MCPServer{ID: "test-id", Name: "Test"}

	sv, err := s.GetServerByID("test-id")
	if err != nil {
		t.Errorf("GetServerByID(test-id) error = %v", err)
	}
	if sv.Name != "Test" {
		t.Errorf("GetServerByID(test-id).Name = %s, want Test", sv.Name)
	}

	_, err = s.GetServerByID("nonexistent")
	if err == nil {
		t.Error("GetServerByID(nonexistent) should return error")
	}
}

func TestUpdateServerStatus(t *testing.T) {
	s := NewMCPRegistryService()
	s.servers["test-id"] = &MCPServer{ID: "test-id", Name: "Test", Status: "available"}

	s.UpdateServerStatus("test-id", "installed")
	if s.servers["test-id"].Status != "installed" {
		t.Errorf("Status = %s, want installed", s.servers["test-id"].Status)
	}

	s.UpdateServerStatus("nonexistent", "whatever")
}

func TestGetLastSync(t *testing.T) {
	s := NewMCPRegistryService()
	zeroTime := s.GetLastSync()
	if !zeroTime.IsZero() {
		t.Error("GetLastSync() should return zero time for fresh service")
	}
}
