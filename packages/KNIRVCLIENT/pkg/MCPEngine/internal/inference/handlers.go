package inference

import (
	"context"
	"encoding/json"
	"io"
	"net/http"

	"github.com/gorilla/mux"
)

type AnalyzeHandler struct {
	fetcher    *GitHubFetcher
	agent      *LLMAgent
	cache      *PlanCache
}

func NewAnalyzeHandler(fetcher *GitHubFetcher, agent *LLMAgent, cache *PlanCache) *AnalyzeHandler {
	return &AnalyzeHandler{
		fetcher: fetcher,
		agent:   agent,
		cache:   cache,
	}
}

type analyzeRequest struct {
	RepoURL string `json:"repo_url"`
	Force   bool   `json:"force"`
}

// planFor returns the installation plan for repoURL, from the cache unless force
// is set. The error is the raw fetch failure; callers format the response.
func (h *AnalyzeHandler) planFor(ctx context.Context, repoURL string, force bool) (*InstallationPlan, bool, error) {
	if !force {
		if cached, err := h.cache.Get(ctx, repoURL); err == nil {
			return cached, true, nil
		}
	}

	repoCtx, err := h.fetcher.FetchInstallationContext(ctx, repoURL)
	if err != nil {
		return nil, false, err
	}

	plan, err := h.agent.AnalyzeRepository(ctx, repoCtx)
	if err != nil {
		plan = DefaultPlanForRepo(repoURL)
	}

	h.cache.Set(ctx, repoURL, plan)
	return plan, false, nil
}

func (h *AnalyzeHandler) Analyze(w http.ResponseWriter, r *http.Request) {
	var req analyzeRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"invalid request body"}`, http.StatusBadRequest)
		return
	}

	if req.RepoURL == "" {
		http.Error(w, `{"error":"repo_url is required"}`, http.StatusBadRequest)
		return
	}

	plan, cached, err := h.planFor(r.Context(), req.RepoURL, req.Force)
	if err != nil {
		http.Error(w, `{"error":"failed to fetch repository: `+err.Error()+`"}`, http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"plan":   plan,
		"cached": cached,
	})
}

// RepoLookup maps a registry server id to its repository URL. found is false
// for an unknown server.
type RepoLookup func(serverID string) (repoURL string, found bool)

// RegisterPlanHandler mounts POST /servers/{id}/plan: the install plan of the
// server's repository, from the same pipeline and cache as /servers/analyze.
// The optional body {"force": true} bypasses the cache.
func (h *AnalyzeHandler) RegisterPlanHandler(router *mux.Router, lookup RepoLookup) {
	mcpRouter := router.PathPrefix("/api/v1/mcp").Subrouter()
	mcpRouter.HandleFunc("/servers/{id}/plan", func(w http.ResponseWriter, r *http.Request) {
		repoURL, found := lookup(mux.Vars(r)["id"])
		if !found {
			http.Error(w, `{"error":"server not found"}`, http.StatusNotFound)
			return
		}
		if repoURL == "" {
			http.Error(w, `{"error":"server has no repository to plan from"}`, http.StatusUnprocessableEntity)
			return
		}

		var body struct {
			Force bool `json:"force"`
		}
		if r.Body != nil {
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil && err != io.EOF {
				http.Error(w, `{"error":"invalid request body"}`, http.StatusBadRequest)
				return
			}
		}

		plan, cached, err := h.planFor(r.Context(), repoURL, body.Force)
		if err != nil {
			http.Error(w, `{"error":"failed to fetch repository: `+err.Error()+`"}`, http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"plan":   plan,
			"cached": cached,
		})
	}).Methods("POST")
}

func (h *AnalyzeHandler) RegisterHandlers(router *mux.Router) {
	mcpRouter := router.PathPrefix("/api/v1/mcp").Subrouter()
	mcpRouter.HandleFunc("/servers/analyze", h.Analyze).Methods("POST")
}
