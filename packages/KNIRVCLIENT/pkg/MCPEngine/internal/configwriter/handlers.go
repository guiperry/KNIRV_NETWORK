package configwriter

import (
	"encoding/json"
	"net/http"

	"github.com/gorilla/mux"
)

type registerRequest struct {
	Agents []string          `json:"agents"`
	Env    map[string]string `json:"env"`
}

func (w *ConfigWriterService) RegisterHandlers(router *mux.Router) {
	router.HandleFunc("/api/v1/agents", w.GetAgentsHandler).Methods("GET")

	mcpRouter := router.PathPrefix("/api/v1/mcp").Subrouter()
	mcpRouter.HandleFunc("/servers/{id}/register", w.RegisterServerHandler).Methods("POST")
	mcpRouter.HandleFunc("/servers/{id}/register", w.UnregisterServerHandler).Methods("DELETE")
	mcpRouter.HandleFunc("/servers/{id}/registrations", w.GetRegistrationsHandler).Methods("GET")
	mcpRouter.HandleFunc("/agents/{agent}/servers/{id}", w.UnregisterAgentServerHandler).Methods("DELETE")

	router.HandleFunc("/api/v1/agents/{agent}/rollback", w.RollbackHandler).Methods("POST")
}

func (w *ConfigWriterService) GetAgentsHandler(rw http.ResponseWriter, r *http.Request) {
	agents := w.discovery.DiscoverAll()
	rw.Header().Set("Content-Type", "application/json")
	json.NewEncoder(rw).Encode(map[string]interface{}{
		"agents": agents,
		"count":  len(agents),
	})
}

type registerServerRequest struct {
	Agents []string          `json:"agents"`
	Env    map[string]string `json:"env"`
}

func (w *ConfigWriterService) RegisterServerHandler(rw http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	serverID := vars["id"]

	var req registerServerRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		req = registerServerRequest{}
	}

	// E15: registration uses the server's stored plan, not a nil plan.
	plan, err := w.StoredPlan(serverID)
	if err != nil {
		http.Error(rw, `{"error":"no stored installation plan for server"}`, http.StatusNotFound)
		return
	}

	results, err := w.RegisterServer(r.Context(), serverID, plan, req.Env, req.Agents)
	if err != nil {
		http.Error(rw, `{"error":"`+err.Error()+`"}`, http.StatusInternalServerError)
		return
	}

	rw.Header().Set("Content-Type", "application/json")
	json.NewEncoder(rw).Encode(map[string]interface{}{
		"results": results,
		"message": "Registration completed",
	})
}

func (w *ConfigWriterService) UnregisterServerHandler(rw http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	serverID := vars["id"]

	results, err := w.UnregisterServer(r.Context(), serverID)
	if err != nil {
		http.Error(rw, `{"error":"`+err.Error()+`"}`, http.StatusInternalServerError)
		return
	}

	rw.Header().Set("Content-Type", "application/json")
	json.NewEncoder(rw).Encode(map[string]interface{}{
		"results": results,
		"message": "Unregistration completed",
	})
}

func (w *ConfigWriterService) GetRegistrationsHandler(rw http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	serverID := vars["id"]

	registrations := w.GetRegistrations(serverID)
	rw.Header().Set("Content-Type", "application/json")
	json.NewEncoder(rw).Encode(map[string]interface{}{
		"registrations": registrations,
		"count":         len(registrations),
	})
}

func (w *ConfigWriterService) RollbackHandler(rw http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	agentName := vars["agent"]

	if err := w.Rollback(agentName); err != nil {
		http.Error(rw, `{"error":"`+err.Error()+`"}`, http.StatusInternalServerError)
		return
	}

	rw.Header().Set("Content-Type", "application/json")
	json.NewEncoder(rw).Encode(map[string]interface{}{
		"message": "Rollback completed successfully",
	})
}
