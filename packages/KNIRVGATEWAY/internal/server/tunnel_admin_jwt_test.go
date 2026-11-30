package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/config"
	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/tunnel"
	"github.com/golang-jwt/jwt/v5"
	"github.com/gorilla/mux"
	"go.uber.org/zap"
)

func newTunnelAdminJWTServer(t *testing.T, secret string) *Server {
	t.Helper()
	t.Setenv("KNIRV_JWT_SECRET", secret)
	sock := startUnixUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	s := &Server{
		config: &config.Config{ChainSocketPath: sock, Port: 8888, InternalAuthToken: gate3GatewayTok},
		logger: zap.NewNop(),
		router: mux.NewRouter(),
	}
	s.tunnelHandler = tunnel.NewHandler(tunnel.NewRegistryManager(zap.NewNop()), nil, &tunnel.Config{
		ControlListenerPort: 13003,
		ServerPublicHost:    "gw.test",
	}, zap.NewNop())
	if err := s.setupRoutes(); err != nil {
		t.Fatalf("setupRoutes: %v", err)
	}
	return s
}

func signedTunnelAdminToken(t *testing.T, secret string, claims jwt.MapClaims) string {
	t.Helper()
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(secret))
	if err != nil {
		t.Fatalf("sign synthetic admin token: %v", err)
	}
	return token
}

func TestTunnelAdminRoutesAcceptRealSignedAdminJWT(t *testing.T) {
	const secret = "synthetic-gwxt2-admin-signing-key"
	s := newTunnelAdminJWTServer(t, secret)
	token := signedTunnelAdminToken(t, secret, jwt.MapClaims{
		"role": "admin",
		"sub":  "gwxt2-admin",
		"exp":  time.Now().Add(time.Hour).Unix(),
	})

	for _, path := range []string{"/api/tunnel/status", "/api/tunnel/nodes"} {
		request := httptest.NewRequest(http.MethodGet, path, nil)
		request.Header.Set("Authorization", "Bearer "+token)
		recorder := httptest.NewRecorder()
		s.router.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusOK {
			t.Errorf("GET %s with a real signed admin JWT = %d, want 200; body=%s", path, recorder.Code, recorder.Body.String())
		}
	}
}

func TestTunnelAdminRoutesRejectInvalidRealJWTs(t *testing.T) {
	const secret = "synthetic-gwxt2-admin-signing-key-2"
	s := newTunnelAdminJWTServer(t, secret)
	claims := jwt.MapClaims{"role": "admin", "sub": "gwxt2-admin", "exp": time.Now().Add(time.Hour).Unix()}
	wrongRole := jwt.MapClaims{"role": "user", "sub": "gwxt2-user", "exp": time.Now().Add(time.Hour).Unix()}
	expired := jwt.MapClaims{"role": "admin", "sub": "gwxt2-admin", "exp": time.Now().Add(-time.Hour).Unix()}

	cases := []struct {
		name   string
		header string
		want   int
	}{
		{name: "missing", header: "", want: http.StatusUnauthorized},
		{name: "wrong secret", header: "Bearer " + signedTunnelAdminToken(t, "synthetic-gwxt2-other-key", claims), want: http.StatusUnauthorized},
		{name: "wrong role", header: "Bearer " + signedTunnelAdminToken(t, secret, wrongRole), want: http.StatusUnauthorized},
		{name: "expired", header: "Bearer " + signedTunnelAdminToken(t, secret, expired), want: http.StatusUnauthorized},
	}
	for _, tc := range cases {
		for _, path := range []string{"/api/tunnel/status", "/api/tunnel/nodes"} {
			request := httptest.NewRequest(http.MethodGet, path, nil)
			if tc.header != "" {
				request.Header.Set("Authorization", tc.header)
			}
			recorder := httptest.NewRecorder()
			s.router.ServeHTTP(recorder, request)
			if recorder.Code != tc.want {
				t.Errorf("GET %s (%s) = %d, want %d; body=%s", path, tc.name, recorder.Code, tc.want, recorder.Body.String())
			}
		}
	}
}
