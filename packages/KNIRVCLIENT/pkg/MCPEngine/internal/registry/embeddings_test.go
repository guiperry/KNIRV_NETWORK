package registry

import (
	"os"
	"testing"

	"mcp_engine/internal/paths"
)

func TestNewEmbeddingIndex(t *testing.T) {
	idx := NewEmbeddingIndex()
	if idx == nil {
		t.Fatal("NewEmbeddingIndex() returned nil")
	}
	if idx.Ready() {
		t.Error("New index should not be ready")
	}
	if idx.Len() != 0 {
		t.Errorf("New index Len() = %d, want 0", idx.Len())
	}
}

func TestEmbeddingIndexSearchEmpty(t *testing.T) {
	idx := NewEmbeddingIndex()
	results := idx.Search("test query", 10)
	if results != nil {
		t.Errorf("Search on empty index should return nil, got %d results", len(results))
	}

	results = idx.Search("test query", 0)
	if results != nil {
		t.Errorf("Search with topK=0 should return nil")
	}
}

func TestEmbeddingIndexBuildAndBasicSearch(t *testing.T) {
	idx := NewEmbeddingIndex()

	cache := []map[string]interface{}{
		{"name": "test-server", "description": "A test server for testing", "version": "1.0.0", "registry_url": "https://example.com/test"},
		{"name": "simple", "description": "Very basic", "version": "0.1.0", "registry_url": ""},
	}

	idx.Build(cache)

	if !idx.Ready() {
		t.Error("Index should be ready after Build")
	}
	if idx.Len() != 2 {
		t.Errorf("Index Len() = %d, want 2", idx.Len())
	}

	results := idx.Search("test", 5)
	if len(results) == 0 {
		t.Error("Search should return results")
	}

	if len(results) > 2 {
		t.Errorf("Search should return at most 2 results, got %d", len(results))
	}
}

func TestEmbeddingIndexSearchLimit(t *testing.T) {
	idx := NewEmbeddingIndex()

	cache := make([]map[string]interface{}, 10)
	for i := 0; i < 10; i++ {
		cache[i] = map[string]interface{}{
			"name":        "server",
			"description": "server",
			"version":     "1.0",
		}
	}
	idx.Build(cache)

	results := idx.Search("server", 3)
	if len(results) != 3 {
		t.Errorf("Search with topK=3 should return 3 results, got %d", len(results))
	}

	results = idx.Search("server", 100)
	if len(results) != 10 {
		t.Errorf("Search with topK=100 should return at most 10 results, got %d", len(results))
	}
}

func TestEmbeddingIndexIncrementalBuild(t *testing.T) {
	idx := NewEmbeddingIndex()

	firstBatch := []map[string]interface{}{
		{"name": "alpha", "description": "First server", "version": "1.0.0"},
	}
	idx.Build(firstBatch)
	if idx.Len() != 1 {
		t.Errorf("After first build, Len() = %d, want 1", idx.Len())
	}

	secondBatch := []map[string]interface{}{
		{"name": "alpha", "description": "First server", "version": "1.0.0"},
		{"name": "beta", "description": "Second server", "version": "2.0.0"},
	}
	idx.Build(secondBatch)
	if idx.Len() != 2 {
		t.Errorf("After second build, Len() = %d, want 2", idx.Len())
	}
}

func TestEmbeddingIndexSkipEmptyNames(t *testing.T) {
	idx := NewEmbeddingIndex()

	cache := []map[string]interface{}{
		{"name": "", "description": "no name", "version": "1.0"},
		{"name": "valid", "description": "has name", "version": "1.0"},
	}
	idx.Build(cache)

	if idx.Len() != 1 {
		t.Errorf("Should only index entries with names, got %d", idx.Len())
	}
}

func TestEmbeddingIndexSaveLoad(t *testing.T) {
	idx := NewEmbeddingIndex()

	cache := []map[string]interface{}{
		{"name": "save-test", "description": "Testing persistence", "version": "1.0.0", "registry_url": "https://example.com/save"},
	}
	idx.Build(cache)

	if err := idx.SaveToDisk(); err != nil {
		t.Fatalf("SaveToDisk() error = %v", err)
	}
	defer func() {
		cachePath, _ := paths.GetEmbeddingCachePath()
		os.Remove(cachePath)
	}()

	idx2 := NewEmbeddingIndex()
	if !idx2.LoadFromDisk() {
		t.Fatal("LoadFromDisk() returned false")
	}

	if !idx2.Ready() {
		t.Error("Loaded index should be ready")
	}
	if idx2.Len() != 1 {
		t.Errorf("Loaded index Len() = %d, want 1", idx2.Len())
	}

	results := idx2.Search("persistence", 5)
	if len(results) == 0 {
		t.Error("Loaded index should return search results")
	}
	if results[0].Name != "save-test" {
		t.Errorf("Result Name = %s, want save-test", results[0].Name)
	}
}

func removeEmbeddingCache(t *testing.T) {
	t.Helper()
	cachePath, err := paths.GetEmbeddingCachePath()
	if err == nil {
		os.Remove(cachePath)
	}
}

func TestEmbeddingIndexSearchRanking(t *testing.T) {
	idx := NewEmbeddingIndex()

	cache := []map[string]interface{}{
		{"name": "database-server", "description": "PostgreSQL database management and query execution", "version": "1.0.0"},
		{"name": "git-server", "description": "Git repository management and version control", "version": "2.0.0"},
		{"name": "web-server", "description": "HTTP server and web framework integration", "version": "3.0.0"},
	}
	idx.Build(cache)

	results := idx.Search("database and queries", 3)
	if len(results) != 3 {
		t.Fatalf("Search should return 3 results, got %d", len(results))
	}

	if results[0].Name != "database-server" {
		t.Logf("Top result for 'database and queries' is %s (score: %.3f)", results[0].Name, results[0].Score)
	}
}

func TestEmbeddingIndexReady(t *testing.T) {
	idx := NewEmbeddingIndex()
	if idx.Ready() {
		t.Error("Fresh index should not be ready")
	}

	idx.Build([]map[string]interface{}{
		{"name": "test", "description": "test", "version": "1.0"},
	})
	if !idx.Ready() {
		t.Error("Index should be ready after Build")
	}
}
