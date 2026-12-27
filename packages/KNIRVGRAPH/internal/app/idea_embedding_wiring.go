package app

import (
	"context"
	"net"
	"net/url"
	"strings"
	"time"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/embeddings"
	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/locator"
	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/types"
	"go.uber.org/zap"
)

// T-244 I4: inject the node's embedding service as the idea embedding provider at
// start, if one is configured (design §3.4; owner OQ-43 = B).
//
// - text_embedder runs in process; candle/ollama on a loopback or exec:// endpoint
//   run on this host. Both are local: idea text goes nowhere new.
// - candle/ollama on any other host are remote: per OQ-43 B they embed a Cortex's
//   idea text only with that owner's consent. No owner-signed consent source
//   exists yet, so the consent is NoRemoteEmbeddingConsent and semantic matching is
//   off for every Cortex until one lands (fail closed; the response says so).
// - deterministic and stub vectors are not embeddings of meaning: they are never
//   used for ideas, so semantic matching stays off rather than being claimed.

// ideaEmbedTimeout bounds one idea embedding call (create holds no lock while it runs).
const ideaEmbedTimeout = 30 * time.Second

// ideaEmbeddingLocality classifies a configured provider. ok is false when the
// provider must not be used for ideas.
func ideaEmbeddingLocality(cfg EmbeddingConfig) (locator.IdeaEmbeddingLocality, bool) {
	switch cfg.Provider {
	case types.EmbeddingProviderTextEmbedder:
		return locator.IdeaEmbeddingLocal, true
	case types.EmbeddingProviderCandle, types.EmbeddingProviderOllama:
		if cfg.Endpoint == "" {
			// The provider defaults to a localhost endpoint (embeddings.DefaultProviderConfig).
			return locator.IdeaEmbeddingLocal, true
		}
		return endpointLocality(cfg.Endpoint)
	default:
		return "", false
	}
}

// endpointLocality: exec:// and loopback http(s) are local, any other host is
// remote, and anything unparseable is refused.
func endpointLocality(endpoint string) (locator.IdeaEmbeddingLocality, bool) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", false
	}
	switch strings.ToLower(u.Scheme) {
	case "exec":
		return locator.IdeaEmbeddingLocal, true
	case "http", "https":
	default:
		return "", false
	}
	host := u.Hostname()
	if host == "" {
		return "", false
	}
	if strings.EqualFold(host, "localhost") {
		return locator.IdeaEmbeddingLocal, true
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return locator.IdeaEmbeddingLocal, true
	}
	return locator.IdeaEmbeddingRemote, true
}

// ideaEmbedder adapts the embedding service to the locator's provider interface.
type ideaEmbedder struct {
	svc *embeddings.EmbeddingService
}

func (e ideaEmbedder) Embed(text string) ([]float64, error) {
	ctx, cancel := context.WithTimeout(context.Background(), ideaEmbedTimeout)
	defer cancel()
	v, err := e.svc.Embed(ctx, text)
	if err != nil {
		return nil, err
	}
	return widen(v), nil
}

func (e ideaEmbedder) EmbedBatch(texts []string) ([][]float64, error) {
	ctx, cancel := context.WithTimeout(context.Background(), ideaEmbedTimeout)
	defer cancel()
	vs, err := e.svc.EmbedBatch(ctx, texts)
	if err != nil {
		return nil, err
	}
	out := make([][]float64, len(vs))
	for i, v := range vs {
		out[i] = widen(v)
	}
	return out, nil
}

func widen(v []float32) []float64 {
	out := make([]float64, len(v))
	for i, x := range v {
		out[i] = float64(x)
	}
	return out
}

// wireIdeaEmbedding installs the idea provider and reports what it did. It logs
// only the provider type and locality, never idea text or endpoints' paths (P11).
func wireIdeaEmbedding(nrv *locator.LocatorSystem, cfg EmbeddingConfig, svc *embeddings.EmbeddingService, logger *zap.Logger) {
	if nrv == nil || svc == nil {
		return
	}
	locality, ok := ideaEmbeddingLocality(cfg)
	if !ok {
		logger.Info("idea semantic matching off: the embedding provider is not used for ideas", zap.String("provider", string(cfg.Provider)))
		return
	}
	if err := nrv.SetIdeaEmbeddingProvider(ideaEmbedder{svc: svc}, locality, locator.NoRemoteEmbeddingConsent{}); err != nil {
		logger.Warn("idea semantic matching off: provider not installed", zap.Error(err))
		return
	}
	if locality == locator.IdeaEmbeddingRemote {
		logger.Info("idea semantic matching off for every Cortex: a remote provider needs per-Cortex owner consent (OQ-43 B) and no consent source exists yet",
			zap.String("provider", string(cfg.Provider)))
		return
	}
	logger.Info("idea semantic matching on (local provider)", zap.String("provider", string(cfg.Provider)))
}
