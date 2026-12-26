package capabilities

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/gorilla/mux"
)

// ErrServerNotFound is returned by a Resolver for an unknown server id.
var ErrServerNotFound = errors.New("server not found")

// Target is what the probe needs to start one server.
type Target struct {
	Command string
	Args    []string
	Env     []string
}

// Resolver maps a registry server id to its probe target.
type Resolver func(serverID string) (Target, error)

// Handler serves GET /api/v1/mcp/servers/{id}/capabilities.
type Handler struct {
	resolve Resolver
}

// NewHandler returns a Handler that uses resolve to find each server's target.
func NewHandler(resolve Resolver) *Handler {
	return &Handler{resolve: resolve}
}

// ServeCapabilities probes the server and writes the Result as JSON.
// 404 unknown server, 422 no run command, 502 probe failed or timed out.
func (h *Handler) ServeCapabilities(w http.ResponseWriter, r *http.Request) {
	id := mux.Vars(r)["id"]
	target, err := h.resolve(id)
	switch {
	case errors.Is(err, ErrServerNotFound):
		http.Error(w, `{"error":"server not found"}`, http.StatusNotFound)
		return
	case errors.Is(err, ErrNoCommand):
		http.Error(w, `{"error":"server has no run command"}`, http.StatusUnprocessableEntity)
		return
	case err != nil:
		http.Error(w, `{"error":"server lookup failed"}`, http.StatusInternalServerError)
		return
	}

	res, err := Probe(r.Context(), id, target.Command, target.Args, target.Env)
	if err != nil {
		body, _ := json.Marshal(map[string]string{"error": "probe failed: " + err.Error()})
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadGateway)
		w.Write(body)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(res)
}

// RegisterHandlers mounts the capabilities route on the MCP API router.
func (h *Handler) RegisterHandlers(router *mux.Router) {
	mcpRouter := router.PathPrefix("/api/v1/mcp").Subrouter()
	mcpRouter.HandleFunc("/servers/{id}/capabilities", h.ServeCapabilities).Methods("GET")
}
