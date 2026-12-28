package network

import (
	"net/http"
	"strings"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/locator"

	"github.com/gorilla/mux"
)

// T-349 I3 (design §3.2, §3.3): owner-scoped repo match and linked-idea reads.
// Both need the internal token, X-KNIRV-Cortex-ID and X-KNIRV-DVE-ID (callerCortex,
// callerDVE). X-KNIRV-Cross-DVE widens a read to the owner's other DVEs only when its
// value is exactly "1" (OQ-41 = C, set by KNIRVSERVER from the verified grant only).

const (
	maxMatchSymbols   = 64
	maxMatchSymbolLen = 256
	maxMatchRepoIDLen = 512
)

// callerCrossDVE reports the per-request cross-DVE flag. Only the exact value "1" is on;
// no trimming, so "1 ", "true" and "" all read the own DVE only.
func callerCrossDVE(r *http.Request) bool {
	// X-KNIRV-Cross-Stem is the pre-rename spelling, still accepted on read.
	return r.Header.Get("X-KNIRV-Cross-DVE") == "1" || r.Header.Get("X-KNIRV-Cross-Stem") == "1"
}

// parseMatchSymbols splits a comma-separated symbols parameter. It returns an error text
// when the list is over 64 entries or an entry is over 256 bytes.
func parseMatchSymbols(raw string) ([]string, string) {
	var out []string
	for _, s := range strings.Split(raw, ",") {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if len(s) > maxMatchSymbolLen {
			return nil, "each symbol must be at most 256 bytes"
		}
		out = append(out, s)
	}
	if len(out) > maxMatchSymbols {
		return nil, "at most 64 symbols are allowed"
	}
	return out, ""
}

// ideaMatchWire is one owner-scoped match with its readable linked ideas.
type ideaMatchWire struct {
	Idea                   *locator.IdeaWire   `json:"idea"`
	SymbolHits             []string            `json:"symbol_hits,omitempty"`
	LinkedIdeas            []*locator.IdeaWire `json:"linked_ideas"`
	NeedsOwnerConfirmation bool                `json:"needs_owner_confirmation"`
}

func ideaWires(nodes []*locator.IdeaNode) []*locator.IdeaWire {
	out := make([]*locator.IdeaWire, 0, len(nodes))
	for _, n := range nodes {
		out = append(out, locator.IdeaWireFromProto(n))
	}
	return out
}

// matchIdeas serves GET /graph/ideas/match?repo=&repo_id=&symbols=.
func (rpc *RPCServer) matchIdeas(w http.ResponseWriter, r *http.Request) {
	cortex, ok := callerCortex(w, r)
	if !ok {
		return
	}
	dve, ok := callerDVE(w, r)
	if !ok || !rpc.requireNRV(w) {
		return
	}
	q := r.URL.Query()
	repo := strings.TrimSpace(q.Get("repo"))
	if repo == "" {
		writeJSONError(w, http.StatusBadRequest, "repo query parameter is required")
		return
	}
	repoID := strings.TrimSpace(q.Get("repo_id"))
	if len(repoID) > maxMatchRepoIDLen || strings.ContainsAny(repoID, "\x00\n") {
		writeJSONError(w, http.StatusBadRequest, "repo_id is invalid")
		return
	}
	symbols, msg := parseMatchSymbols(q.Get("symbols"))
	if msg != "" {
		writeJSONError(w, http.StatusBadRequest, msg)
		return
	}
	crossDVE := callerCrossDVE(r)
	matches, err := rpc.nrvSystem.MatchIdeasForReader(cortex, dve, crossDVE, repo, repoID, symbols)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	out := make([]ideaMatchWire, 0, len(matches))
	for _, m := range matches {
		linked := rpc.nrvSystem.ResolveLinkedIdeas(cortex, dve, crossDVE, m.Idea)
		out = append(out, ideaMatchWire{
			Idea:                   locator.IdeaWireFromProto(m.Idea),
			SymbolHits:             m.SymbolHits,
			LinkedIdeas:            ideaWires(linked),
			NeedsOwnerConfirmation: m.NeedsOwnerConfirmation,
		})
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"matches":  out,
		"semantic": rpc.nrvSystem.IdeaSemanticEnabledFor(dve, cortex),
	})
}

// getIdeaLinked serves GET /graph/ideas/{id}/linked: the idea's readable linked ideas.
func (rpc *RPCServer) getIdeaLinked(w http.ResponseWriter, r *http.Request) {
	cortex, ok := callerCortex(w, r)
	if !ok {
		return
	}
	dve, ok := callerDVE(w, r)
	if !ok || !rpc.requireNRV(w) {
		return
	}
	crossDVE := callerCrossDVE(r)
	node, ok := rpc.nrvSystem.GetIdeaNodeForReader(cortex, dve, mux.Vars(r)["id"], crossDVE)
	if !ok {
		writeJSONError(w, http.StatusNotFound, "idea node not found")
		return
	}
	linked := rpc.nrvSystem.ResolveLinkedIdeas(cortex, dve, crossDVE, node)
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"id":           node.GetId(),
		"linked_ideas": ideaWires(linked),
		"semantic":     rpc.nrvSystem.IdeaSemanticEnabledFor(dve, cortex),
	})
}
