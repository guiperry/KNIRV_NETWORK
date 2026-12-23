package registry

import (
	"reflect"
	"testing"
	"time"

	"github.com/guiperry/text-embedder/pkg/embed"
)

// E19: a changed description is re-embedded even though the name is unchanged.
func TestChangedDescriptionIsReembedded(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	idx := NewEmbeddingIndex()
	idx.Build([]map[string]interface{}{{"name": "srv", "description": "old text", "version": "1"}})
	idx.Build([]map[string]interface{}{{"name": "srv", "description": "new text", "version": "1"}})

	idx.mu.RLock()
	got := idx.entries[0]
	idx.mu.RUnlock()
	want := embed.Embed(embeddingText("srv", "new text"))
	if !reflect.DeepEqual(got.Vector, want) {
		t.Fatal("vector still built from the old description")
	}
}

// E18: a complete registry with no index gets one on EnsureEmbeddingIndex.
func TestEnsureEmbeddingIndexBuildsForCompleteRegistry(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	svc := NewMCPRegistryService()
	svc.registryCacheMutex.Lock()
	svc.registryCache = []map[string]interface{}{{"name": "a", "description": "d", "version": "1"}}
	svc.registryCacheMutex.Unlock()
	svc.persistedComplete = true

	svc.EnsureEmbeddingIndex()
	deadline := time.Now().Add(10 * time.Second)
	for !svc.GetEmbeddingIndex().Ready() {
		if time.Now().After(deadline) {
			t.Fatal("embedding index not built for a complete registry")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
