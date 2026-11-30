package database

import (
	"context"
	"fmt"
	"strings"

	embed "github.com/guiperry/text-embedder/pkg/embed"
)

// LibraryEmbeddingClient embeds text in-process with the text-embedder Go
// library (pkg/embed, v0.1.0). It needs no sidecar process and no network.
// The vectors are embed.Dims (768) wide and come from embed.ModelID; they are
// the same vector space the text-embedder service wrapped.
//
// It fails closed on empty input and on a dimension mismatch. It never falls
// back to another embedder or vector space.
type LibraryEmbeddingClient struct{}

// NewLibraryEmbeddingClient returns the default in-process embedder.
func NewLibraryEmbeddingClient() *LibraryEmbeddingClient {
	return &LibraryEmbeddingClient{}
}

// GenerateEmbedding returns an embed.Dims-length vector for text.
func (c *LibraryEmbeddingClient) GenerateEmbedding(ctx context.Context, text string) ([]float32, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(text) == "" {
		return nil, fmt.Errorf("text-embedder: empty input")
	}
	vec := embed.Embed(text)
	if len(vec) != embed.Dims {
		return nil, fmt.Errorf("text-embedder: got %d dims, want %d (%s)", len(vec), embed.Dims, embed.ModelID)
	}
	return vec, nil
}
