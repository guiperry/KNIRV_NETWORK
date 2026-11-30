package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/config"
	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/turnserver"
	"github.com/gorilla/mux"
	"go.uber.org/zap"
)

// TestTurnMintRoutesGatedAtRouter checks the gate at route-registration level, not only
// the turnMintGated wrapper. Every TURN proof/mint route, including the public-looking
// GET /api/proof/status, must reject a request with no credentials with 401 before any
// handler runs. A zero-value turnserver.Server enables route registration; the gate
// rejects first, so no TURN state is touched.
func TestTurnMintRoutesGatedAtRouter(t *testing.T) {
	t.Setenv("KNIRV_JWT_SECRET", "turn-mint-route-secret-0001")
	cfg := &config.Config{InternalAuthToken: "turn-mint-route-internal-0001", Port: 8888}
	s := &Server{config: cfg, logger: zap.NewNop(), router: mux.NewRouter(), turnServer: &turnserver.Server{}}
	if err := s.setupRoutes(); err != nil {
		t.Fatalf("setupRoutes: %v", err)
	}
	cases := []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/proof/submit"},
		{http.MethodGet, "/api/proof/status?proof_id=x"},
		{http.MethodPost, "/api/mint/nrn"},
		{http.MethodPost, "/api/mint/reward"},
	}
	for _, c := range cases {
		req := httptest.NewRequest(c.method, c.path, strings.NewReader(`{}`))
		rec := httptest.NewRecorder()
		s.router.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s with no credentials = %d, want 401", c.method, c.path, rec.Code)
		}
	}
}
