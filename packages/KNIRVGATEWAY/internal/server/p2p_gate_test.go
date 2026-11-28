package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/config"
	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/dht"
	"github.com/golang-jwt/jwt/v5"
	"github.com/libp2p/go-libp2p"
)

// chainInternalTokenHeader is the header KNIRVCHAIN's GatewayClient sends
// (KNIRVCHAIN internal/p2p/gateway_client.go, gatewayInternalTokenHeader).
const chainInternalTokenHeader = "X-KNIRV-Internal-Token"

type p2pGateRoute struct {
	path    string
	handler func(*Server, http.ResponseWriter, *http.Request)
}

var p2pGateRoutes = []p2pGateRoute{
	{path: "/p2p/peer-id", handler: (*Server).handleP2PPeerID},
	{path: "/p2p/self-addrs", handler: (*Server).handleP2PSelfAddrs},
}

const p2pUnauthorizedBody = `{"error":"unauthorized"}`

// newP2PTestDHTManager returns a DHTManager backed by a libp2p host that has no
// listen addresses (no sockets). NewDHTManager would bind 0.0.0.0, so the host is
// injected into the unexported field instead. Returns the manager and the host's
// peer ID.
func newP2PTestDHTManager(t *testing.T) (*dht.DHTManager, string) {
	t.Helper()
	h, err := libp2p.New(libp2p.NoListenAddrs)
	if err != nil {
		t.Fatalf("libp2p host (no listen addrs): %v", err)
	}
	t.Cleanup(func() { _ = h.Close() })
	dm := &dht.DHTManager{}
	f := reflect.ValueOf(dm).Elem().FieldByName("host")
	reflect.NewAt(f.Type(), unsafe.Pointer(f.UnsafeAddr())).Elem().Set(reflect.ValueOf(h))
	return dm, h.ID().String()
}

func callP2PRoute(t *testing.T, s *Server, route p2pGateRoute, target string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	route.handler(s, rec, req)
	return rec
}

// Unauthenticated callers get 401 with the exact error body before any DHT lookup.
// dhtManager is nil, so a lookup would answer 503 and append "DHT not enabled";
// the exact-body check also catches a gate that writes 401 but does not return.
func TestP2PGateUnauthenticatedIsUnauthorizedBeforeLookup(t *testing.T) {
	for _, route := range p2pGateRoutes {
		t.Run(route.path, func(t *testing.T) {
			rec := callP2PRoute(t, healthTestServer(), route, route.path, nil)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("unauthenticated %s = %d, want 401", route.path, rec.Code)
			}
			if got := strings.TrimSpace(rec.Body.String()); got != p2pUnauthorizedBody {
				t.Fatalf("unauthenticated %s body = %q, want exactly %s", route.path, got, p2pUnauthorizedBody)
			}
		})
	}
}

// A real DHT manager must not be consulted for an unauthenticated caller: the
// peer ID must not appear in the 401 body.
func TestP2PGateUnauthenticatedDoesNotLeakPeerData(t *testing.T) {
	dm, peerID := newP2PTestDHTManager(t)
	s := healthTestServer()
	s.dhtManager = dm
	for _, route := range p2pGateRoutes {
		t.Run(route.path, func(t *testing.T) {
			rec := callP2PRoute(t, s, route, route.path, nil)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("unauthenticated %s = %d, want 401", route.path, rec.Code)
			}
			if strings.Contains(rec.Body.String(), peerID) {
				t.Fatalf("unauthenticated %s body leaks the peer ID", route.path)
			}
		})
	}
}

func TestP2PGateWrongTokenIsUnauthorized(t *testing.T) {
	for _, route := range p2pGateRoutes {
		t.Run(route.path, func(t *testing.T) {
			rec := callP2PRoute(t, healthTestServer(), route, route.path,
				map[string]string{chainInternalTokenHeader: "not-the-token"})
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("wrong-token %s = %d, want 401", route.path, rec.Code)
			}
		})
	}
}

// A truncated token (a prefix of the configured one) must not match.
func TestP2PGateTruncatedTokenIsUnauthorized(t *testing.T) {
	truncated := healthTestInternalToken[:len(healthTestInternalToken)-1]
	for _, route := range p2pGateRoutes {
		t.Run(route.path, func(t *testing.T) {
			rec := callP2PRoute(t, healthTestServer(), route, route.path,
				map[string]string{chainInternalTokenHeader: truncated})
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("truncated-token %s = %d, want 401", route.path, rec.Code)
			}
		})
	}
}

// With no internal token configured and no header sent, the caller is unauthorized:
// an empty configured token must never match an empty header.
func TestP2PGateUnsetTokenNoHeaderIsUnauthorized(t *testing.T) {
	for _, route := range p2pGateRoutes {
		t.Run(route.path, func(t *testing.T) {
			empty := &Server{config: &config.Config{}}
			if rec := callP2PRoute(t, empty, route, route.path, nil); rec.Code != http.StatusUnauthorized {
				t.Fatalf("unset-token no-header %s = %d, want 401", route.path, rec.Code)
			}
			if rec := callP2PRoute(t, empty, route, route.path,
				map[string]string{chainInternalTokenHeader: ""}); rec.Code != http.StatusUnauthorized {
				t.Fatalf("unset-token empty-header %s = %d, want 401", route.path, rec.Code)
			}
		})
	}
}

// The token is read only from the header, never the query string.
func TestP2PGateQueryStringTokenIsUnauthorized(t *testing.T) {
	for _, route := range p2pGateRoutes {
		for _, param := range []string{"X-KNIRV-Internal-Token", "token"} {
			target := route.path + "?" + param + "=" + healthTestInternalToken
			t.Run(target, func(t *testing.T) {
				rec := callP2PRoute(t, healthTestServer(), route, target, nil)
				if rec.Code != http.StatusUnauthorized {
					t.Fatalf("query-token %s = %d, want 401", target, rec.Code)
				}
			})
		}
	}
}

// An admin JWT passes the gate. dhtManager is nil, so 503 proves the gate passed.
func TestP2PGateAdminJWTPassesGate(t *testing.T) {
	secret := "p2p-gate-jwt-secret-" + healthTestInternalToken
	t.Setenv("KNIRV_JWT_SECRET", secret)
	tok := signAdminToken(t, jwt.SigningMethodHS256, secret, jwt.MapClaims{
		"role": "admin", "sub": "test-admin",
		"exp":  time.Now().Add(time.Hour).Unix(),
	})
	for _, route := range p2pGateRoutes {
		t.Run(route.path, func(t *testing.T) {
			rec := callP2PRoute(t, healthTestServer(), route, route.path,
				map[string]string{"Authorization": "Bearer " + tok})
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("admin-JWT %s with nil DHT = %d, want 503 (gate passed)", route.path, rec.Code)
			}
		})
	}
}

// The internal token passes the gate. dhtManager is nil, so 503 proves the gate passed.
func TestP2PGateInternalTokenPassesGate(t *testing.T) {
	for _, route := range p2pGateRoutes {
		t.Run(route.path, func(t *testing.T) {
			rec := callP2PRoute(t, healthTestServer(), route, route.path,
				map[string]string{chainInternalTokenHeader: healthTestInternalToken})
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("internal-token %s with nil DHT = %d, want 503 (gate passed)", route.path, rec.Code)
			}
		})
	}
}

// Playing the KNIRVCHAIN GatewayClient request (header X-KNIRV-Internal-Token, GET,
// no query string) against a real DHT manager returns 200 with the body unchanged.
func TestP2PGateChainClientRequestGetsUnchangedBody(t *testing.T) {
	dm, peerID := newP2PTestDHTManager(t)
	s := healthTestServer()
	s.dhtManager = dm

	rec := callP2PRoute(t, s, p2pGateRoutes[0], "/p2p/peer-id",
		map[string]string{chainInternalTokenHeader: healthTestInternalToken})
	if rec.Code != http.StatusOK {
		t.Fatalf("chain /p2p/peer-id = %d, want 200", rec.Code)
	}
	var body map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode /p2p/peer-id: %v", err)
	}
	if len(body) != 1 || body["peer_id"] != peerID {
		t.Fatalf("/p2p/peer-id body = %v, want exactly {\"peer_id\":%q}", body, peerID)
	}

	rec = callP2PRoute(t, s, p2pGateRoutes[1], "/p2p/self-addrs",
		map[string]string{chainInternalTokenHeader: healthTestInternalToken})
	if rec.Code != http.StatusOK {
		t.Fatalf("chain /p2p/self-addrs = %d, want 200", rec.Code)
	}
	body = nil
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode /p2p/self-addrs: %v", err)
	}
	if addrs, ok := body["addrs"].([]interface{}); !ok || len(body) != 1 || len(addrs) != 0 {
		t.Fatalf("/p2p/self-addrs body = %v, want exactly {\"addrs\":[]} (no listen addrs)", body)
	}
}

// Privileged callers with a real DHT manager get the unchanged body (no gate-side edits).
func TestP2PGatePrivilegedRealDHTBodyUnchanged(t *testing.T) {
	dm, peerID := newP2PTestDHTManager(t)
	s := healthTestServer()
	s.dhtManager = dm
	rec := callP2PRoute(t, s, p2pGateRoutes[0], "/p2p/peer-id",
		map[string]string{chainInternalTokenHeader: healthTestInternalToken})
	if !strings.Contains(rec.Body.String(), peerID) {
		t.Fatalf("privileged /p2p/peer-id body %q does not carry the peer ID", rec.Body.String())
	}
}

// Survivor tests (exact-match and trim behaviour of the internal token).
func TestP2PGateTokenPlusSuffixIsUnauthorized(t *testing.T) {
	for _, route := range p2pGateRoutes {
		rec := callP2PRoute(t, healthTestServer(), route, route.path,
			map[string]string{chainInternalTokenHeader: healthTestInternalToken + "x"})
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("token+suffix %s = %d, want 401", route.path, rec.Code)
		}
	}
}

func TestP2PGatePaddedHeaderTrimmedAsChainDoes(t *testing.T) {
	for _, route := range p2pGateRoutes {
		rec := callP2PRoute(t, healthTestServer(), route, route.path,
			map[string]string{chainInternalTokenHeader: "  " + healthTestInternalToken + " "})
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("padded header %s = %d, want 503 (gate passed after trim)", route.path, rec.Code)
		}
	}
}
