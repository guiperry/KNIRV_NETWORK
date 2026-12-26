package installation

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gorilla/mux"
	"mcp_engine/internal/paths"
	"mcp_engine/internal/registry"
)

// C5.3: GET /jobs/{id} returns state and output for an install job.
func TestJobHandlerReturnsInstallState(t *testing.T) {
	paths.SetDataDirOverride(t.TempDir())
	svc := NewMCPInstallationService(registry.NewMCPRegistryService())
	svc.installations["job-srv"] = &MCPInstallationStatus{
		ServerID: "job-srv", Status: "installing", Progress: 40,
		Message: "npm install", LogOutput: []string{"line one"},
	}
	router := mux.NewRouter()
	svc.RegisterHandlers(router)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/mcp/jobs/job-srv", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var body struct {
		Job struct {
			ID        string   `json:"id"`
			Kind      string   `json:"kind"`
			State     string   `json:"state"`
			Progress  int      `json:"progress"`
			LogOutput []string `json:"log_output"`
		} `json:"job"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("bad json: %v", err)
	}
	if body.Job.ID != "job-srv" || body.Job.Kind != "install" || body.Job.State != "installing" ||
		body.Job.Progress != 40 || len(body.Job.LogOutput) != 1 {
		t.Fatalf("unexpected job body: %s", rec.Body.String())
	}
}

// Unknown job IDs answer 404 rather than an empty success.
func TestJobHandlerUnknownIs404(t *testing.T) {
	paths.SetDataDirOverride(t.TempDir())
	svc := NewMCPInstallationService(registry.NewMCPRegistryService())
	router := mux.NewRouter()
	svc.RegisterHandlers(router)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/mcp/jobs/nope", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
}
