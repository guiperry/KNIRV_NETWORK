package embeddings

import (
	"context"

	"github.com/guiperry/text-embedder/pkg/embed"
)

type textEmbedderProvider struct {
	dimension int
}

func NewTextEmbedderProvider(config ProviderConfig) (*textEmbedderProvider, error) {
	// v0.1.0 is the text-embedder algorithm itself, so no HTTP sidecar is
	// required. The algorithm always produces embed.Dims-wide vectors.
	return &textEmbedderProvider{dimension: embed.Dims}, nil
}

func (p *textEmbedderProvider) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	out := make([][]float32, len(texts))
	for i, text := range texts {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		out[i] = embed.Embed(text)
	}
	return out, nil
}

func (p *textEmbedderProvider) Dimension() int {
	return p.dimension
}

func (p *textEmbedderProvider) Health(ctx context.Context) error {
	return ctx.Err()
}

func (p *textEmbedderProvider) Close() error {
	return nil
}
