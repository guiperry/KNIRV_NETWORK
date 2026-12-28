package locator

import (
	"errors"
	"sync/atomic"
	"testing"
)

// countingEmbedder records every text it is handed, so a test can prove an idea's
// text was never sent to a provider it may not reach.
type countingEmbedder struct {
	inner EmbeddingProvider
	calls *atomic.Int64
}

func newCounting(t *testing.T) (countingEmbedder, *atomic.Int64) {
	t.Helper()
	var n atomic.Int64
	return countingEmbedder{inner: newTextEmbedderForTest(t), calls: &n}, &n
}

func (c countingEmbedder) Embed(text string) ([]float64, error) {
	c.calls.Add(1)
	return c.inner.Embed(text)
}

func (c countingEmbedder) EmbedBatch(texts []string) ([][]float64, error) {
	c.calls.Add(int64(len(texts)))
	return c.inner.EmbedBatch(texts)
}

type consentFor map[string]bool

// consentFor grants per Cortex on the DVE testDVE only (T-355: consent is per (DVE, Cortex)).
func (c consentFor) RemoteEmbeddingAllowed(dveID, cortexID string) bool {
	return dveID == testDVE && c[cortexID]
}

const testDVE = "stem-a"

func mustIdeaOnDVE(t *testing.T, n *LocatorSystem, dve, owner, desc string) *IdeaNode {
	t.Helper()
	node, err := n.CreateIdeaNode("feature", desc, nil, IdeaOwnership{OwnerCortexID: owner, Visibility: IdeaVisibilityPrivate, CapturedByDVEID: dve})
	if err != nil {
		t.Fatalf("create idea: %v", err)
	}
	return node
}

func similarPairOn(t *testing.T, n *LocatorSystem, dve, owner string) (first, second *IdeaNode) {
	t.Helper()
	first = mustIdeaOnDVE(t, n, dve, owner, "retry queue for failed uploads")
	second = mustIdeaOnDVE(t, n, dve, owner, "retry queue for failed uploads with backoff")
	return first, second
}

func similarPair(t *testing.T, n *LocatorSystem, owner string) (first, second *IdeaNode) {
	t.Helper()
	return similarPairOn(t, n, testDVE, owner)
}

// Design I4 test: a configured local provider turns idea semantic matching on.
func TestIdeaSemanticOnWithProvider(t *testing.T) {
	n := NewLocatorSystem("test-peer", nil)
	ep, calls := newCounting(t)
	if err := n.SetIdeaEmbeddingProvider(ep, IdeaEmbeddingLocal, nil); err != nil {
		t.Fatal(err)
	}
	if !n.IdeaSemanticEnabledFor(testDVE, "cortex-a") {
		t.Fatal("local provider: semantic reported off")
	}
	first, second := similarPair(t, n, "cortex-a")
	if len(second.SimilarIdeaIds) != 1 || second.SimilarIdeaIds[0] != first.Id {
		t.Fatalf("local provider: similar ideas not linked: %v", second.SimilarIdeaIds)
	}
	if calls.Load() == 0 {
		t.Fatal("local provider: never called")
	}
}

// Design I4 test: with no provider, semantic matching is off and reported off.
func TestIdeaSemanticOffWithoutProvider(t *testing.T) {
	n := NewLocatorSystem("test-peer", nil)
	if n.IdeaSemanticEnabledFor(testDVE, "cortex-a") {
		t.Fatal("no provider: semantic reported on")
	}
	_, second := similarPair(t, n, "cortex-a")
	if len(second.SimilarIdeaIds) != 0 {
		t.Fatalf("no provider: ideas linked: %v", second.SimilarIdeaIds)
	}
}

// OQ-43 B: a remote provider embeds a Cortex's idea text only with that Cortex's
// consent; the other Cortex's text is never sent and its semantic is off.
func TestRemoteIdeaEmbeddingNeedsCortexConsent(t *testing.T) {
	n := NewLocatorSystem("test-peer", nil)
	ep, calls := newCounting(t)
	if err := n.SetIdeaEmbeddingProvider(ep, IdeaEmbeddingRemote, consentFor{"cortex-a": true}); err != nil {
		t.Fatal(err)
	}
	if !n.IdeaSemanticEnabledFor(testDVE, "cortex-a") {
		t.Fatal("remote with consent: cortex-a semantic off")
	}
	if n.IdeaSemanticEnabledFor(testDVE, "cortex-b") {
		t.Fatal("remote without consent: cortex-b semantic claimed")
	}
	if n.IdeaSemanticEnabledFor(testDVE, "") {
		t.Fatal("remote provider: semantic claimed with no Cortex named")
	}
	_, second := similarPair(t, n, "cortex-b")
	if got := calls.Load(); got != 0 {
		t.Fatalf("remote without consent: cortex-b idea text sent %d times", got)
	}
	if len(second.SimilarIdeaIds) != 0 {
		t.Fatalf("remote without consent: cortex-b ideas linked: %v", second.SimilarIdeaIds)
	}
	firstA, secondA := similarPair(t, n, "cortex-a")
	if calls.Load() == 0 || len(secondA.SimilarIdeaIds) != 1 || secondA.SimilarIdeaIds[0] != firstA.Id {
		t.Fatalf("remote with consent: cortex-a not matched (calls %d, links %v)", calls.Load(), secondA.SimilarIdeaIds)
	}
}

// A remote provider without a consent source, or an unknown locality, is refused;
// the shipped consent source refuses every Cortex.
func TestRemoteIdeaEmbeddingRequiresConsentSource(t *testing.T) {
	n := NewLocatorSystem("test-peer", nil)
	ep, _ := newCounting(t)
	if err := n.SetIdeaEmbeddingProvider(ep, IdeaEmbeddingRemote, nil); !errors.Is(err, ErrIdeaEmbeddingConfig) {
		t.Fatalf("remote with no consent source: err=%v", err)
	}
	if err := n.SetIdeaEmbeddingProvider(ep, "", nil); !errors.Is(err, ErrIdeaEmbeddingConfig) {
		t.Fatalf("unknown locality: err=%v", err)
	}
	if err := n.SetIdeaEmbeddingProvider(ep, IdeaEmbeddingRemote, NoRemoteEmbeddingConsent{}); err != nil {
		t.Fatal(err)
	}
	if n.IdeaSemanticEnabledFor(testDVE, "cortex-a") {
		t.Fatal("NoRemoteEmbeddingConsent: semantic claimed")
	}
}

// A refused remote provider never falls back to another injected provider.
func TestRemoteRefusalNeverFallsBack(t *testing.T) {
	n := NewLocatorSystem("test-peer", nil)
	legacy, legacyCalls := newCounting(t)
	n.SetEmbeddingProvider(legacy)
	remote, _ := newCounting(t)
	if err := n.SetIdeaEmbeddingProvider(remote, IdeaEmbeddingRemote, NoRemoteEmbeddingConsent{}); err != nil {
		t.Fatal(err)
	}
	if n.IdeaSemanticEnabledFor(testDVE, "cortex-a") {
		t.Fatal("refused remote: fell back to the injected provider")
	}
	similarPair(t, n, "cortex-a")
	if got := legacyCalls.Load(); got != 0 {
		t.Fatalf("refused remote: idea text sent to the injected provider %d times", got)
	}
}

// The legacy SetEmbeddingProvider injection is never a source for idea text (T-350 n1).
func TestLegacyEmbeddingProviderIsNotUsedForIdeas(t *testing.T) {
	n := NewLocatorSystem("test-peer", nil)
	legacy, legacyCalls := newCounting(t)
	n.SetEmbeddingProvider(legacy)
	if n.IdeaSemanticEnabledFor(testDVE, "cortex-a") {
		t.Fatal("legacy provider without SetIdeaEmbeddingProvider: semantic claimed")
	}
	similarPair(t, n, "cortex-a")
	if got := legacyCalls.Load(); got != 0 {
		t.Fatalf("legacy provider: idea text sent %d times", got)
	}
}

// T-355: consent is per (DVE, Cortex): a Cortex's consent on one DVE is not
// used for the idea text it captures on another DVE.
func TestRemoteConsentIsPerDVE(t *testing.T) {
	n := NewLocatorSystem("test-peer", nil)
	ep, calls := newCounting(t)
	if err := n.SetIdeaEmbeddingProvider(ep, IdeaEmbeddingRemote, consentFor{"cortex-a": true}); err != nil {
		t.Fatal(err)
	}
	if n.IdeaSemanticEnabledFor("stem-b", "cortex-a") {
		t.Fatal("other DVE: semantic claimed from stem-a's consent")
	}
	similarPairOn(t, n, "stem-b", "cortex-a")
	if got := calls.Load(); got != 0 {
		t.Fatalf("other DVE: idea text sent %d times on stem-a's consent", got)
	}
	similarPairOn(t, n, "", "cortex-a")
	if got := calls.Load(); got != 0 {
		t.Fatalf("no DVE: idea text sent %d times", got)
	}
}
