package database

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"KNIRVCHAIN/config"

	embed "github.com/guiperry/text-embedder/pkg/embed"
)

func TestLibraryEmbeddingClientReturnsDims(t *testing.T) {
	c := NewLibraryEmbeddingClient()
	vec, err := c.GenerateEmbedding(context.Background(), "knirv chain synthetic sentence")
	if err != nil {
		t.Fatalf("GenerateEmbedding: %v", err)
	}
	if len(vec) != embed.Dims || embed.Dims != 768 {
		t.Fatalf("got %d dims, want %d (768)", len(vec), embed.Dims)
	}
	nonZero := false
	for _, v := range vec {
		if v != 0 {
			nonZero = true
			break
		}
	}
	if !nonZero {
		t.Fatal("expected a non-zero vector from the library path")
	}
}

func TestLibraryEmbeddingClientFailsClosedOnEmptyInput(t *testing.T) {
	c := NewLibraryEmbeddingClient()
	if _, err := c.GenerateEmbedding(context.Background(), "   "); err == nil {
		t.Fatal("expected error for empty input")
	}
}

func TestLibraryEmbeddingClientHonoursCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := NewLibraryEmbeddingClient().GenerateEmbedding(ctx, "x"); err == nil {
		t.Fatal("expected context error")
	}
}

func TestChromemManagerInitWithoutSidecarURL(t *testing.T) {
	t.Setenv("KNIRV_TEXT_EMBEDDER_URL", "")
	cfg := &config.ChromemConfig{Path: filepath.Join(t.TempDir(), "chromem")}
	m, err := NewChromemManager(cfg)
	if err != nil {
		t.Fatalf("NewChromemManager without sidecar URL: %v", err)
	}
	defer m.Close()
}

func TestTextEmbedderOverrideUsesExplicitURLOnly(t *testing.T) {
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if r.URL.Path != "/embed" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"embedding_signed": []float32{0.5, -0.25}})
	}))
	defer srv.Close()

	vec, err := NewTextEmbedderClient(srv.URL).GenerateEmbedding(context.Background(), "synthetic")
	if err != nil {
		t.Fatalf("override GenerateEmbedding: %v", err)
	}
	if hits != 1 || len(vec) != 2 {
		t.Fatalf("hits=%d len=%d, want 1 and 2", hits, len(vec))
	}
}

func TestTextEmbedderOverrideWithoutURLFailsClosed(t *testing.T) {
	if _, err := NewTextEmbedderClient("").GenerateEmbedding(context.Background(), "x"); err == nil {
		t.Fatal("expected error when no override URL is set")
	}
}

// KNIRV_TEXT_EMBEDDER_URL set explicitly must select the HTTP override client
// and route embeddings to it (kills the manager env-branch mutant).
func TestChromemManagerEnvOverrideSelectsHTTP(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"embedding_signed": []float32{0.5, -0.25}})
	}))
	defer srv.Close()
	t.Setenv("KNIRV_TEXT_EMBEDDER_URL", srv.URL)

	cfg := &config.ChromemConfig{Path: filepath.Join(t.TempDir(), "chromem")}
	m, err := NewChromemManager(cfg)
	if err != nil {
		t.Fatalf("NewChromemManager: %v", err)
	}
	defer m.Close()
	if _, ok := m.embeddingClient.(*TextEmbedderClient); !ok {
		t.Fatalf("override env set: embeddingClient is %T, want *TextEmbedderClient", m.embeddingClient)
	}
	vec, err := m.ef(context.Background(), "synthetic")
	if err != nil {
		t.Fatalf("ef: %v", err)
	}
	if hits.Load() != 1 || len(vec) != 2 {
		t.Fatalf("hits=%d len=%d, want 1 and 2", hits.Load(), len(vec))
	}
}

// With KNIRV_TEXT_EMBEDDER_URL unset or blank the manager must use the
// in-process library client (kills the default-selection mutant).
func TestChromemManagerDefaultSelectsLibrary(t *testing.T) {
	t.Setenv("KNIRV_TEXT_EMBEDDER_URL", "")
	cfg := &config.ChromemConfig{Path: filepath.Join(t.TempDir(), "chromem")}
	m, err := NewChromemManager(cfg)
	if err != nil {
		t.Fatalf("NewChromemManager: %v", err)
	}
	defer m.Close()
	if _, ok := m.embeddingClient.(*LibraryEmbeddingClient); !ok {
		t.Fatalf("default: embeddingClient is %T, want *LibraryEmbeddingClient", m.embeddingClient)
	}
}

// An override client with no URL must fail with the explicit fail-closed
// message, not an accidental transport error (kills the empty-URL guard mutant).
func TestTextEmbedderOverrideEmptyURLMessage(t *testing.T) {
	_, err := NewTextEmbedderClient("").GenerateEmbedding(context.Background(), "x")
	if err == nil || !strings.Contains(err.Error(), "no URL") {
		t.Fatalf("err=%v, want the explicit 'no URL' fail-closed error", err)
	}
}

// Guard: the default path must not dial the old sidecar port. We only check
// that the constructed default client has no URL, without opening any socket.
func TestDefaultEmbeddingPathHasNoSidecarAddress(t *testing.T) {
	c := NewTextEmbedderClient("")
	if c.baseURL != "" {
		t.Fatalf("baseURL=%q, want empty (no built-in :8089 default)", c.baseURL)
	}
}
