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

// TestTurnMintRoutesRejectAdminJWTWithoutInternalToken checks the router-level gate with a
// valid admin JWT but no internal token. GET /api/proof/status is the route that the
// first gate test only covers with no credentials at all. An admin JWT alone must not
// pass the route: the internal token is required too, so the request gets 401 and no
// handler runs.
func TestTurnMintRoutesRejectAdminJWTWithoutInternalToken(t *testing.T) {
	const internalToken = "turn-mint-route-internal-0002"
	secret := "turn-mint-route-secret-0002"
	t.Setenv("KNIRV_JWT_SECRET", secret)
	cfg := &config.Config{InternalAuthToken: internalToken, Port: 8888}
	s := &Server{config: cfg, logger: zap.NewNop(), router: mux.NewRouter(), turnServer: &turnserver.Server{}}
	if err := s.setupRoutes(); err != nil {
		t.Fatalf("setupRoutes: %v", err)
	}
	tok := turnMintAdminBearer(t, secret, "admin")
	cases := []struct {
		method  string
		path    string
		headers map[string]string
	}{
		{http.MethodGet, "/api/proof/status?proof_id=x", map[string]string{"Authorization": "Bearer " + tok}},
		{http.MethodGet, "/api/proof/status?proof_id=x", map[string]string{
			"Authorization":             "Bearer " + tok,
			turnMintInternalTokenHeader: "not-the-token",
		}},
		{http.MethodPost, "/api/mint/nrn", map[string]string{"Authorization": "Bearer " + tok}},
	}
	for _, c := range cases {
		req := httptest.NewRequest(c.method, c.path, strings.NewReader(`{}`))
		for k, v := range c.headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		s.router.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s with admin JWT and no valid internal token = %d, want 401", c.method, c.path, rec.Code)
		}
	}
}
