package app

import (
	"testing"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/embeddings"
	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/locator"
	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/types"
	"go.uber.org/zap"
)

func TestIdeaEmbeddingLocalityClassification(t *testing.T) {
	local, remote := locator.IdeaEmbeddingLocal, locator.IdeaEmbeddingRemote
	cases := []struct {
		name     string
		provider types.EmbeddingProviderType
		endpoint string
		want     locator.IdeaEmbeddingLocality
		ok       bool
	}{
		{"text_embedder in process", types.EmbeddingProviderTextEmbedder, "", local, true},
		{"ollama default endpoint", types.EmbeddingProviderOllama, "", local, true},
		{"ollama 127.0.0.1", types.EmbeddingProviderOllama, "http://127.0.0.1:11434", local, true},
		{"candle ::1", types.EmbeddingProviderCandle, "http://[::1]:8091", local, true},
		{"candle LOCALHOST", types.EmbeddingProviderCandle, "http://LOCALHOST:8091", local, true},
		{"candle exec worker", types.EmbeddingProviderCandle, "exec:///opt/candle-worker", local, true},
		{"ollama other host", types.EmbeddingProviderOllama, "https://embed.example.com", remote, true},
		{"candle private address", types.EmbeddingProviderCandle, "http://10.0.0.5:8091", remote, true},
		{"deterministic never for ideas", types.EmbeddingProviderDeterministic, "", "", false},
		{"stub never for ideas", types.EmbeddingProviderStub, "", "", false},
		{"unknown scheme", types.EmbeddingProviderOllama, "ftp://embed.example.com", "", false},
		{"no host", types.EmbeddingProviderOllama, "http://", "", false},
	}
	for _, c := range cases {
		got, ok := ideaEmbeddingLocality(EmbeddingConfig{Provider: c.provider, Endpoint: c.endpoint})
		if got != c.want || ok != c.ok {
			t.Fatalf("%s: locality %q ok=%v, want %q ok=%v", c.name, got, ok, c.want, c.ok)
		}
	}
}

func wired(t *testing.T, cfg EmbeddingConfig) *locator.LocatorSystem {
	t.Helper()
	svc, err := embeddings.NewEmbeddingService(embeddings.ProviderConfig{Type: cfg.Provider, Endpoint: cfg.Endpoint, Dimension: 8}, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	n := locator.NewLocatorSystem("test-peer", nil)
	wireIdeaEmbedding(n, cfg, svc, zap.NewNop())
	return n
}

// OQ-43 B at start: local is on; remote is off for every Cortex until a consent
// source exists; a fake-vector provider is never claimed as semantic.
func TestWireIdeaEmbeddingByLocality(t *testing.T) {
	if !wired(t, EmbeddingConfig{Provider: types.EmbeddingProviderTextEmbedder}).IdeaSemanticEnabledFor("stem-a", "cortex-a") {
		t.Fatal("local text_embedder: idea semantic off")
	}
	if wired(t, EmbeddingConfig{Provider: types.EmbeddingProviderOllama, Endpoint: "https://embed.example.com"}).IdeaSemanticEnabledFor("stem-a", "cortex-a") {
		t.Fatal("remote provider: idea semantic on without owner consent")
	}
	if wired(t, EmbeddingConfig{Provider: types.EmbeddingProviderDeterministic}).IdeaSemanticEnabledFor("stem-a", "cortex-a") {
		t.Fatal("deterministic provider: idea semantic claimed")
	}
}
