package installation

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/gorilla/mux"
	"mcp_engine/internal/paths"
	"mcp_engine/internal/registry"
)

// C5.2: DELETE /servers/{id}/install removes files and the install record, 202 with job ID.
func TestUninstallRemovesFilesAndRecord(t *testing.T) {
	paths.SetDataDirOverride(t.TempDir())
	svc := NewMCPInstallationService(registry.NewMCPRegistryService())
	svc.installations["gone-srv"] = &MCPInstallationStatus{ServerID: "gone-srv", Status: "installed"}
	dir := filepath.Join(svc.installDir, "gone-srv")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	router := mux.NewRouter()
	svc.RegisterHandlers(router)

	req := httptest.NewRequest(http.MethodDelete, "/api/v1/mcp/servers/gone-srv/install", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202: %s", rec.Code, rec.Body.String())
	}
	if _, err := svc.GetInstallationStatus("gone-srv"); err == nil {
		t.Fatal("install record still present after uninstall")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("server dir still present: %v", err)
	}
}

// An unknown server answers 404; a server mid-install answers 409.
func TestUninstallUnknownAndInstallingRefused(t *testing.T) {
	paths.SetDataDirOverride(t.TempDir())
	svc := NewMCPInstallationService(registry.NewMCPRegistryService())
	svc.installations["busy-srv"] = &MCPInstallationStatus{ServerID: "busy-srv", Status: "installing"}
	router := mux.NewRouter()
	svc.RegisterHandlers(router)

	cases := map[string]int{
		"/api/v1/mcp/servers/nope/install":     http.StatusNotFound,
		"/api/v1/mcp/servers/busy-srv/install": http.StatusConflict,
	}
	for path, want := range cases {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, path, nil))
		if rec.Code != want {
			t.Fatalf("%s: status = %d, want %d", path, rec.Code, want)
		}
	}
	if _, err := svc.GetInstallationStatus("busy-srv"); err != nil {
		t.Fatal("refused uninstall must keep the record")
	}
}
