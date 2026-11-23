package server

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"go.uber.org/zap"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/config"
	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/proxy"
)

// TestControllerProxySanitizesInboundHeaders checks that client-supplied
// identity and forwarding headers never reach the controller upstream, while
// Authorization and normal headers still pass.
func TestControllerProxySanitizesInboundHeaders(t *testing.T) {
	got := make(chan http.Header, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got <- r.Header.Clone()
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	s := testServer(&config.Config{Port: 8888})
	s.proxyHandler = proxy.NewHandler(zap.NewNop())
	front := httptest.NewServer(s.controllerProxyFor(func(*http.Request) (string, error) {
		return upstream.URL, nil
	}))
	defer front.Close()

	req, err := http.NewRequest(http.MethodGet, front.URL+"/controller/status", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer test-token")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-KNIRV-Internal-Token", "forged-internal")
	req.Header.Set("X-KNIRV-Gateway-Forwarded", "1")
	req.Header.Set("X-KNIRV-User-Id", "forged-user")
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	req.Header.Set("X-Forwarded-Host", "evil.example")
	req.Header.Set("X-Real-IP", "203.0.113.9")
	req.Header.Set("Forwarded", "for=203.0.113.9")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /controller/status: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d, want 200", resp.StatusCode)
	}

	h := <-got
	for _, k := range []string{"X-Knirv-Internal-Token", "X-Knirv-Gateway-Forwarded", "X-Knirv-User-Id", "Forwarded"} {
		if v := h.Values(k); len(v) != 0 {
			t.Errorf("upstream received client %s = %v, want none", k, v)
		}
	}
	if xff := h.Values("X-Forwarded-For"); len(xff) != 1 || xff[0] != "127.0.0.1" {
		t.Errorf("upstream X-Forwarded-For = %v, want [127.0.0.1] (peer only)", xff)
	}
	if rip := h.Get("X-Real-IP"); rip != "127.0.0.1" {
		t.Errorf("upstream X-Real-IP = %q, want 127.0.0.1", rip)
	}
	if fh := h.Get("X-Forwarded-Host"); fh == "evil.example" {
		t.Errorf("upstream X-Forwarded-Host = client value %q", fh)
	}
	if auth := h.Get("Authorization"); auth != "Bearer test-token" {
		t.Errorf("upstream Authorization = %q, want client value", auth)
	}
	if acc := h.Get("Accept"); acc != "application/json" {
		t.Errorf("upstream Accept = %q, want application/json", acc)
	}
}
