package inference

import (
	"encoding/json"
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

	if !req.Force {
		if cached, err := h.cache.Get(r.Context(), req.RepoURL); err == nil {
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]interface{}{
				"plan":    cached,
				"cached":  true,
			})
			return
		}
	}

	repoCtx, err := h.fetcher.FetchInstallationContext(r.Context(), req.RepoURL)
	if err != nil {
		http.Error(w, `{"error":"failed to fetch repository: `+err.Error()+`"}`, http.StatusInternalServerError)
		return
	}

	plan, err := h.agent.AnalyzeRepository(r.Context(), repoCtx)
	if err != nil {
		fallback := DefaultPlanForRepo(req.RepoURL)
		plan = fallback
	}

	h.cache.Set(r.Context(), req.RepoURL, plan)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"plan":   plan,
		"cached": false,
	})
}

func (h *AnalyzeHandler) RegisterHandlers(router *mux.Router) {
	mcpRouter := router.PathPrefix("/api/v1/mcp").Subrouter()
	mcpRouter.HandleFunc("/servers/analyze", h.Analyze).Methods("POST")
}
