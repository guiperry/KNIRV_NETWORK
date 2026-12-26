package configwriter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/gorilla/mux"
)

// ErrUnknownAgent means the agent name matches no discovered agent config.
var ErrUnknownAgent = errors.New("unknown agent")

// UnregisterServerFromAgent removes one server from one agent's config (C5.3:
// DELETE /agents/{agent}/servers/{id}). Other agents are left untouched.
func (w *ConfigWriterService) UnregisterServerFromAgent(ctx context.Context, serverID, agentName string) ([]WriteResult, error) {
	for _, agent := range w.discovery.DiscoverAll() {
		if agent.AgentName != agentName {
			continue
		}
		if !agent.Found {
			return nil, fmt.Errorf("%w: %s has no config on this host", ErrUnknownAgent, agentName)
		}
		return []WriteResult{w.removeFromAgentConfig(agent, serverID)}, nil
	}
	return nil, fmt.Errorf("%w: %s", ErrUnknownAgent, agentName)
}

// UnregisterAgentServerHandler serves DELETE /agents/{agent}/servers/{id}.
func (w *ConfigWriterService) UnregisterAgentServerHandler(rw http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	results, err := w.UnregisterServerFromAgent(r.Context(), vars["id"], vars["agent"])
	if errors.Is(err, ErrUnknownAgent) {
		http.Error(rw, `{"error":"unknown agent"}`, http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(rw, `{"error":"unregister failed"}`, http.StatusInternalServerError)
		return
	}

	rw.Header().Set("Content-Type", "application/json")
	json.NewEncoder(rw).Encode(map[string]interface{}{
		"results": results,
		"message": "Unregistration completed",
	})
}
