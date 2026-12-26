package registry

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/gorilla/mux"
	"github.com/guiperry/text-embedder/pkg/embed"
)

const mcpRegistryBase = "https://registry.modelcontextprotocol.io/v0.1"

func (s *MCPRegistryService) RegisterHandlers(router *mux.Router) {
	mcpRouter := router.PathPrefix("/api/v1/mcp").Subrouter()
	mcpRouter.HandleFunc("/servers", s.GetServersHandler).Methods("GET")
	mcpRouter.HandleFunc("/servers/registry", s.GetRegistryServersHandler).Methods("GET")
	mcpRouter.HandleFunc("/servers/semantic-search", s.SemanticSearchHandler).Methods("GET")
	// Contract alias (client_integrations.md C5.3): GET /servers/search/semantic.
	mcpRouter.HandleFunc("/servers/search/semantic", s.SemanticSearchHandler).Methods("GET")
	mcpRouter.HandleFunc("/registry/status", s.RegistryStatusHandler).Methods("GET")
	mcpRouter.HandleFunc("/servers/{id}", s.GetServerHandler).Methods("GET")
	mcpRouter.HandleFunc("/servers/sync", s.SyncServersHandler).Methods("POST")
}

type RegistryServerEntry struct {
	Server struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		Version     string `json:"version"`
	} `json:"server"`
	Meta map[string]interface{} `json:"_meta"`
}

type RegistryResponse struct {
	Servers  []RegistryServerEntry `json:"servers"`
	Metadata struct {
		Count      int    `json:"count"`
		NextCursor string `json:"nextCursor"`
	} `json:"metadata"`
}

func (s *MCPRegistryService) GetRegistryServersHandler(w http.ResponseWriter, r *http.Request) {
	servers, err := s.GetRegistryServers(r.Context())
	if err != nil {
		jsonError(w, http.StatusBadGateway, fmt.Sprintf("failed to fetch registry: %v", err))
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"servers": servers,
		"count":   len(servers),
	})
}

func jsonError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{"error": message})
}

func (s *MCPRegistryService) GetServersHandler(w http.ResponseWriter, r *http.Request) {
	filter := MCPServerFilter{
		Category: r.URL.Query().Get("category"),
		Type:     r.URL.Query().Get("type"),
		Status:   r.URL.Query().Get("status"),
		Search:   r.URL.Query().Get("search"),
	}
	if tagsParam := r.URL.Query().Get("tags"); tagsParam != "" {
		filter.Tags = strings.Split(tagsParam, ",")
	}

	servers := s.GetServers(filter)
	response := map[string]interface{}{
		"servers":   servers,
		"count":     len(servers),
		"last_sync": s.GetLastSync(),
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(response)
}

func (s *MCPRegistryService) GetServerHandler(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	id := vars["id"]

	server, err := s.GetServerByID(id)
	if err != nil {
		http.Error(w, `{"error":"server not found"}`, http.StatusNotFound)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{"server": server})
}

func (s *MCPRegistryService) SemanticSearchHandler(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query().Get("q")
	if query == "" {
		jsonError(w, http.StatusBadRequest, "q parameter is required")
		return
	}

	limitStr := r.URL.Query().Get("limit")
	limit := 10
	if limitStr != "" {
		if n, err := strconv.Atoi(limitStr); err == nil && n > 0 && n <= 100 {
			limit = n
		}
	}

	if !s.embeddingIndex.Ready() {
		jsonError(w, http.StatusServiceUnavailable, "semantic index is still building")
		return
	}

	results := s.embeddingIndex.Search(query, limit)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"query":   query,
		"results": results,
		"count":   len(results),
		"model":   embed.ModelID,
	})
}

func (s *MCPRegistryService) SyncServersHandler(w http.ResponseWriter, r *http.Request) {
	if err := s.SyncWithGitHub(r.Context()); err != nil {
		http.Error(w, `{"error":"sync failed"}`, http.StatusInternalServerError)
		return
	}

	response := map[string]interface{}{
		"message":   "Sync completed successfully",
		"last_sync": s.GetLastSync(),
		"count":     len(s.GetServers(MCPServerFilter{})),
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(response)
}

// RegistryStatusHandler reports counts, last refresh and semantic index state
// for the Command Center's capability views (C5.3: GET /registry/status).
func (s *MCPRegistryService) RegistryStatusHandler(w http.ResponseWriter, r *http.Request) {
	indexState := "absent"
	indexEntries := 0
	if s.embeddingIndex != nil {
		indexEntries = s.embeddingIndex.Len()
		indexState = "building"
		if s.embeddingIndex.Ready() {
			indexState = "ready"
		}
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"server_count": len(s.GetServers(MCPServerFilter{})),
		"last_refresh": s.GetLastSync(),
		"index": map[string]interface{}{
			"state":   indexState,
			"entries": indexEntries,
		},
	})
}
