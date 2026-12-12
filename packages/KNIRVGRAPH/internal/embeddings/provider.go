package embeddings

import (
	"context"
	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/types"

	"github.com/guiperry/text-embedder/pkg/embed"
)

type Provider interface {
	Embed(ctx context.Context, texts []string) ([][]float32, error)
	Dimension() int
	Health(ctx context.Context) error
	Close() error
}

type ProviderConfig struct {
	Type           types.EmbeddingProviderType
	Endpoint       string
	Model          string
	Dimension      int
	BatchSize      int
	TimeoutSeconds int
	APIKey         string
}

func DefaultProviderConfig(t types.EmbeddingProviderType) ProviderConfig {
	switch t {
	case types.EmbeddingProviderCandle:
		return ProviderConfig{Type: t, Endpoint: "http://localhost:8091", Model: "sentence-transformers/all-MiniLM-L6-v2", Dimension: 384, BatchSize: 32, TimeoutSeconds: 30}
	case types.EmbeddingProviderOllama:
		return ProviderConfig{Type: t, Endpoint: "http://localhost:11434", Model: "nomic-embed-text", Dimension: 768, BatchSize: 32, TimeoutSeconds: 30}
	case types.EmbeddingProviderTextEmbedder:
		return ProviderConfig{Type: t, Model: embed.ModelID, Dimension: embed.Dims, BatchSize: 64}
	default:
		return ProviderConfig{Type: types.EmbeddingProviderDeterministic, Dimension: 384, BatchSize: 32, TimeoutSeconds: 10}
	}
}

func NewProvider(config ProviderConfig) (Provider, error) {
	switch config.Type {
	case types.EmbeddingProviderCandle:
		return NewCandleProvider(config)
	case types.EmbeddingProviderOllama:
		return NewOllamaProvider(config)
	case types.EmbeddingProviderTextEmbedder:
		return NewTextEmbedderProvider(config)
	case types.EmbeddingProviderStub:
		return NewStubProvider(config)
	default:
		return NewDeterministicProvider(config)
	}
}
