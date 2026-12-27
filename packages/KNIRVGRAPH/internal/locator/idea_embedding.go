package locator

import (
	"errors"
	"sync"
)

// T-244 I4: the embedding provider for idea text (design §3.1, §3.4; owner OQ-43 = B).
//
// OQ-43 = B: a remote provider may embed idea text only with the owner's consent
// per Cortex. A local provider (in process, or on this host) sends the text
// nowhere new, so it needs no consent. Every idea embedding goes through
// ideaEmbedderFor(owner): it returns a provider only when the text may go there,
// otherwise nil, and nil means semantic matching is off for that owner and says so
// (IdeaSemanticEnabledFor). Fail closed: no consent source means no remote calls.

// IdeaEmbeddingLocality says where an idea embedding provider sends the text.
type IdeaEmbeddingLocality string

const (
	// IdeaEmbeddingLocal: in process or on this host; idea text goes nowhere new.
	IdeaEmbeddingLocal IdeaEmbeddingLocality = "local"
	// IdeaEmbeddingRemote: another host; idea text leaves for the call (OQ-43 B).
	IdeaEmbeddingRemote IdeaEmbeddingLocality = "remote"
)

// RemoteEmbeddingConsent answers whether the owner of a Cortex consented to the
// idea text it captured on a Stem being embedded by the remote provider (OQ-43 B,
// per Cortex; T-355: an owner-signed record per (Stem, Cortex), embedconsent.Gate).
// It is asked on every embedding call, so a revoke applies to the next call.
type RemoteEmbeddingConsent interface {
	RemoteEmbeddingAllowed(stemID, cortexID string) bool
}

// NoRemoteEmbeddingConsent refuses every Cortex. It is the consent source until an
// owner-signed consent record exists.
type NoRemoteEmbeddingConsent struct{}

// RemoteEmbeddingAllowed always refuses.
func (NoRemoteEmbeddingConsent) RemoteEmbeddingAllowed(string, string) bool { return false }

// ErrIdeaEmbeddingConfig: a provider without a known locality, or a remote
// provider without a consent source.
var ErrIdeaEmbeddingConfig = errors.New("idea embedding: provider, locality and consent are required")

type ideaEmbedding struct {
	mu       sync.RWMutex
	provider EmbeddingProvider
	locality IdeaEmbeddingLocality
	consent  RemoteEmbeddingConsent
}

// SetIdeaEmbeddingProvider installs the provider used for idea text. A remote
// provider needs a consent source; a local one ignores it. Passing a nil provider
// turns idea semantic matching off.
func (nrv *LocatorSystem) SetIdeaEmbeddingProvider(ep EmbeddingProvider, locality IdeaEmbeddingLocality, consent RemoteEmbeddingConsent) error {
	if ep != nil {
		switch locality {
		case IdeaEmbeddingLocal:
		case IdeaEmbeddingRemote:
			if consent == nil {
				return ErrIdeaEmbeddingConfig
			}
		default:
			return ErrIdeaEmbeddingConfig
		}
	}
	nrv.ideaEmb.mu.Lock()
	defer nrv.ideaEmb.mu.Unlock()
	nrv.ideaEmb.provider, nrv.ideaEmb.locality, nrv.ideaEmb.consent = ep, locality, consent
	return nil
}

// ideaEmbedderFor returns the provider that may embed the idea text owner
// captured on stem, or nil.
// With no SetIdeaEmbeddingProvider it returns nil: semantic is off. There is no
// fallback to SetEmbeddingProvider, a general embedder that is never consent-checked
// for idea text (T-350 n1, SUP option a).
func (nrv *LocatorSystem) ideaEmbedderFor(stem, owner string) EmbeddingProvider {
	nrv.ideaEmb.mu.RLock()
	ep, locality, consent := nrv.ideaEmb.provider, nrv.ideaEmb.locality, nrv.ideaEmb.consent
	nrv.ideaEmb.mu.RUnlock()
	if ep == nil {
		return nil
	}
	if locality == IdeaEmbeddingLocal {
		return ep
	}
	if locality == IdeaEmbeddingRemote && stem != "" && owner != "" && consent != nil && consent.RemoteEmbeddingAllowed(stem, owner) {
		return ep
	}
	return nil
}

// IdeaSemanticEnabledFor reports whether idea semantic matching is on for the
// Cortex on the Stem: true only when its idea text may be embedded (§3.4: never
// claimed).
func (nrv *LocatorSystem) IdeaSemanticEnabledFor(stemID, cortexID string) bool {
	return nrv.ideaEmbedderFor(stemID, cortexID) != nil
}
