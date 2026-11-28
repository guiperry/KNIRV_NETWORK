package server

import (
	"net/http"
	"testing"
)

// N1: read-mode entries in chainTokenCheckingRoutes are ungated GET passthroughs. The
// gateway must not inject the internal token for them, for anyone, and must not change
// their routing. The chain answers 401 for anon and admin on its own; the gateway only
// has to keep client credentials and client internal-token headers away from it.
func TestGateFixes_ReadTokenRouteIsPassThrough(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	ts, stub := newV1Server(t, gate3GatewayTok)

	n := 0
	for _, rt := range chainTokenCheckingRoutes {
		if rt.mode != "read" {
			continue
		}
		n++
		for name, auth := range map[string]string{
			"anon":  "",
			"admin": chainGateToken(t, secret, "admin"),
		} {
			stub.reset()
			v1Request(t, ts, http.MethodGet, rt.gatewayPath, auth)
			hits := stub.snapshot()
			if len(hits) != 1 {
				t.Fatalf("%s (%s): chain hits=%d, want 1 (passthrough) (%s)", rt.gatewayPath, name, len(hits), rt.chainRef)
			}
			h := hits[0]
			if h.internal != "" {
				t.Errorf("%s (%s): chain received internal token %q, want none", rt.gatewayPath, name, h.internal)
			}
			if h.has["Cookie"] || h.has["Proxy-Authorization"] {
				t.Errorf("%s (%s): client cookie or proxy credential reached the chain", rt.gatewayPath, name)
			}
		}
	}
	if n != 1 {
		t.Fatalf("read-mode entries in the drift list = %d, want 1", n)
	}
}
