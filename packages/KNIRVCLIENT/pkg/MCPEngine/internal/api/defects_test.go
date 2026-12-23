package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mcp_engine/internal/config"
	"mcp_engine/internal/configwriter"
	"mcp_engine/internal/installation"
	"mcp_engine/internal/lifecycle"
	"mcp_engine/internal/monitoring"
	"mcp_engine/internal/paths"
	"mcp_engine/internal/registry"
)

func newTestServer(t *testing.T) *Server {
	t.Helper()
	paths.SetDataDirOverride(t.TempDir())
	reg := registry.NewMCPRegistryService()
	inst := installation.NewMCPInstallationService(reg)
	lc := lifecycle.NewMCPLifecycleService(reg, inst)
	mon := monitoring.NewMCPMonitoringService(reg, lc)
	cfg := config.NewMCPConfigService(reg)
	cw := configwriter.NewConfigWriterService(configwriter.NewAgentDiscoveryService(), t.TempDir())
	s := NewServer(reg, inst, lc, mon, cfg, cw, "", "0")
	s.Configure("tok", "127.0.0.1", false)
	return s
}

// E14: GET /servers/running reaches the lifecycle handler, not /servers/{id}.
func TestRunningRouteNotShadowed(t *testing.T) {
	s := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/mcp/servers/running", nil)
	req.Header.Set("Authorization", "Bearer tok")
	rr := httptest.NewRecorder()
	s.Router.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"count"`) {
		t.Fatalf("status %d body %s; /servers/running was shadowed", rr.Code, rr.Body.String())
	}
}

// E1 still holds on the API routes.
func TestRunningRouteNeedsToken(t *testing.T) {
	s := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/mcp/servers/running", nil)
	rr := httptest.NewRecorder()
	s.Router.ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("status %d, want 401", rr.Code)
	}
}

// E20: client mode serves no GUI, even when a gui/dist build sits in the working directory.
func TestNoGUIServed(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "gui", "dist"), 0755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "gui", "dist", "index.html"), []byte("<html>gui</html>"), 0644)
	old, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(old)

	s := newTestServer(t)
	for _, p := range []string{"/", "/index.html", "/assets/x.js"} {
		req := httptest.NewRequest(http.MethodGet, p, nil)
		req.Header.Set("Authorization", "Bearer tok")
		rr := httptest.NewRecorder()
		s.Router.ServeHTTP(rr, req)
		if rr.Code != http.StatusNotFound {
			t.Fatalf("GET %s served %d; GUI must not be served", p, rr.Code)
		}
	}
}
