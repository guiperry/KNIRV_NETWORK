package installation

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/gorilla/mux"
)

// UninstallServer removes a server's files and its install record (C5.2/C5.3:
// DELETE /servers/{id}/install). A server that is still installing is refused.
// Removal is synchronous; the job ID is the server ID, like install jobs.
func (s *MCPInstallationService) UninstallServer(serverID string) error {
	if serverID == "" || strings.ContainsAny(serverID, `/\`) || serverID == "." || serverID == ".." {
		return fmt.Errorf("invalid server id: %q", serverID)
	}

	s.mutex.Lock()
	status, exists := s.installations[serverID]
	if exists && (status.Status == "installing" || status.Status == "pending") {
		s.mutex.Unlock()
		return fmt.Errorf("server is still being installed")
	}
	if !exists {
		s.mutex.Unlock()
		return fmt.Errorf("no installation found for server: %s", serverID)
	}
	delete(s.installations, serverID)
	s.clearPersistedLocked(serverID)
	s.mutex.Unlock()

	if err := os.RemoveAll(filepath.Join(s.installDir, serverID)); err != nil {
		return fmt.Errorf("remove server files: %w", err)
	}
	return nil
}

// clearPersistedLocked drops the stored install record. The state store has no
// delete, so an empty value is written as a tombstone; SetStateStore skips it.
// Callers hold s.mutex.
func (s *MCPInstallationService) clearPersistedLocked(serverID string) {
	if s.store == nil {
		return
	}
	s.store.SetState(installKeyPrefix+serverID, "")
}

// UninstallServerHandler answers DELETE /servers/{id}/install with 202 and a job ID.
func (s *MCPInstallationService) UninstallServerHandler(w http.ResponseWriter, r *http.Request) {
	serverID := mux.Vars(r)["id"]

	if err := s.UninstallServer(serverID); err != nil {
		code := http.StatusConflict
		if strings.HasPrefix(err.Error(), "no installation") {
			code = http.StatusNotFound
		} else if strings.HasPrefix(err.Error(), "invalid") {
			code = http.StatusBadRequest
		}
		body, _ := json.Marshal(map[string]string{"error": err.Error()})
		http.Error(w, string(body), code)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	json.NewEncoder(w).Encode(map[string]interface{}{"message": "Uninstalled", "job_id": serverID})
}
