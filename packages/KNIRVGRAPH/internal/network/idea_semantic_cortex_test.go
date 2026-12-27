package network

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/locator"
	"github.com/gorilla/mux"
	"go.uber.org/zap"
)

// allowCortex is an OQ-43 B consent source that grants exactly one Cortex.
type allowCortex string

func (a allowCortex) RemoteEmbeddingAllowed(stemID, cortexID string) bool {
	return stemID != "" && cortexID == string(a)
}

// fixedEmbedding returns one unit vector for any text.
type fixedEmbedding struct{}

func (fixedEmbedding) Embed(string) ([]float64, error) { return []float64{1, 0}, nil }
func (fixedEmbedding) EmbedBatch(texts []string) ([][]float64, error) {
	out := make([][]float64, len(texts))
	for i := range texts {
		out[i] = []float64{1, 0}
	}
	return out, nil
}

// ideaRouterWithNRVI4 serves the context-idea routes over an NRV the test can configure.
func ideaRouterWithNRVI4(t *testing.T) (http.Handler, *locator.LocatorSystem) {
	t.Helper()
	rpc := &RPCServer{logger: zap.NewNop(), nrvSystem: locator.NewLocatorSystem("test-peer", nil)}
	r := mux.NewRouter()
	rpc.registerContextIdeaRoutes(r)
	return r, rpc.nrvSystem
}

// matchSemanticFlag returns the "semantic" flag of GET /graph/ideas/match for one caller.
func matchSemanticFlag(t *testing.T, h http.Handler, cortex, stem string) bool {
	t.Helper()
	rec := doIdeaCall(t, h, "GET", "/graph/ideas/match?repo=/a", cortex, stem, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("match %s: %d %s", cortex, rec.Code, rec.Body.String())
	}
	var out struct {
		Semantic *bool `json:"semantic"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.Semantic == nil {
		t.Fatalf("match %s: semantic flag missing: %v %s", cortex, err, rec.Body.String())
	}
	return *out.Semantic
}

// T-244 I4 / OQ-43 B: the match response's semantic flag is the caller's own:
// on for the consenting Cortex, off for another, never one global claim.
func TestMatchSemanticIsPerCortex(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "secret")
	h, nrv := ideaRouterWithNRVI4(t)
	if matchSemanticFlag(t, h, "cortex-a", "stem-a") {
		t.Fatal("no provider: semantic claimed")
	}
	if err := nrv.SetIdeaEmbeddingProvider(fixedEmbedding{}, locator.IdeaEmbeddingRemote, allowCortex("cortex-a")); err != nil {
		t.Fatal(err)
	}
	if !matchSemanticFlag(t, h, "cortex-a", "stem-a") {
		t.Fatal("consenting cortex: semantic = false, want true")
	}
	if matchSemanticFlag(t, h, "cortex-b", "stem-b") {
		t.Fatal("other cortex: semantic = true, want false")
	}
}
