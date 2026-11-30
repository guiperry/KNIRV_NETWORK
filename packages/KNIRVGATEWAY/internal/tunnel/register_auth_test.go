package tunnel

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/mux"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

type unavailableSessionAuthorizer struct{}

func (unavailableSessionAuthorizer) Authorize(context.Context, string) (string, error) {
	return "", errors.New("authorization service unavailable")
}

func (unavailableSessionAuthorizer) Exchange(context.Context, string) (string, time.Time, error) {
	return "", time.Time{}, errors.New("authorization service unavailable")
}

func newLegacyRegisterContractServer(t *testing.T, authorizer TunnelSessionAuthorizer, now func() time.Time) (*httptest.Server, *RegistryManager, *observer.ObservedLogs) {
	t.Helper()
	core, logs := observer.New(zap.DebugLevel)
	logger := zap.New(core)
	registry := NewRegistryManager(logger)
	handler := NewHandler(registry, nil, &Config{
		HTTPAPIPort:         13000,
		ControlListenerPort: 13003,
		PublicRelayPort:     13004,
		STUNPort:            13005,
		ServerPublicHost:    "gw.test",
		RelayServerPeerID:   "relay-peer",
	}, logger)
	router := mux.NewRouter()
	handler.RegisterRoutes(router)
	handler.RegisterAPIRoutes(router, APIDeps{
		SessionAuthorizer: authorizer,
		IsAdmin:           tunnelAdminOnly,
		Now:               now,
	})
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)
	return server, registry, logs
}

func assertNoTokenInLogs(t *testing.T, logs *observer.ObservedLogs, tokens ...string) {
	t.Helper()
	for _, entry := range logs.All() {
		text := entry.Message
		for _, field := range entry.Context {
			text += " " + fmt.Sprint(field.Interface)
		}
		for _, token := range tokens {
			if strings.Contains(text, token) {
				t.Fatalf("log entry leaked token %q: %s", token, text)
			}
		}
	}
}

func fixedNow() func() time.Time {
	return func() time.Time { return time.Unix(1700000000, 0) }
}

func TestLegacyRegisterRequiresSessionAndFailsClosed(t *testing.T) {
	authorizer := chainOwnershipAuthorizer{users: map[string]string{"victim-session": "victim-device"}}
	server, registry, logs := newLegacyRegisterContractServer(t, authorizer, fixedNow())
	body := `{"devId":"victim-device","chainId":"chain-auth","publicIp":"203.0.113.7","publicP2pPort":30303}`

	for _, tc := range []struct {
		name          string
		authorization string
	}{
		{name: "missing", authorization: ""},
		{name: "wrong scheme", authorization: "Basic victim-session"},
		{name: "bad token", authorization: "Bearer not-a-session"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, response := tunnelAPIRequest(t, http.MethodPost, server.URL+"/api/registry/register", tc.authorization, body)
			if status != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401; body=%s", status, response)
			}
			if strings.Contains(string(response), "victim-session") || strings.Contains(string(response), "not-a-session") {
				t.Fatalf("response echoed a credential: %s", response)
			}
		})
	}

	unavailable, _, unavailableLogs := newLegacyRegisterContractServer(t, unavailableSessionAuthorizer{}, fixedNow())
	status, response := tunnelAPIRequest(t, http.MethodPost, unavailable.URL+"/api/registry/register", "Bearer victim-session", body)
	if status != http.StatusUnauthorized {
		t.Fatalf("backend-unavailable status = %d, want 401; body=%s", status, response)
	}

	if node := registry.GetNodeByPeerId("victim-device"); node != nil {
		t.Fatalf("refused register wrote a node: %+v", node)
	}
	if node := registry.GetNodeByChainId("chain-auth"); node != nil {
		t.Fatalf("refused register wrote a chain mapping: %+v", node)
	}
	assertNoTokenInLogs(t, logs, "victim-session", "not-a-session")
	assertNoTokenInLogs(t, unavailableLogs, "victim-session")
}

func TestLegacyRegisterRefusesImpersonationAndKeepsStoredNode(t *testing.T) {
	authorizer := chainOwnershipAuthorizer{users: map[string]string{
		"victim-session":   "victim-device",
		"attacker-session": "attacker-device",
	}}
	server, registry, logs := newLegacyRegisterContractServer(t, authorizer, fixedNow())
	registerURL := server.URL + "/api/registry/register"

	status, response := tunnelAPIRequest(t, http.MethodPost, registerURL, "Bearer victim-session", `{"devId":"victim-device","chainId":"chain-imp","publicIp":"203.0.113.7","publicP2pPort":30303,"type":"dev"}`)
	if status != http.StatusOK {
		t.Fatalf("victim register status = %d, want 200; body=%s", status, response)
	}

	for _, tc := range []struct {
		name          string
		authorization string
		body          string
		wantStatus    int
	}{
		{
			name:          "other subject with no token",
			authorization: "",
			body:          `{"devId":"victim-device","chainId":"chain-imp","publicIp":"203.0.113.99","publicP2pPort":30303}`,
			wantStatus:    http.StatusUnauthorized,
		},
		{
			name:          "other subject with its own token",
			authorization: "Bearer attacker-session",
			body:          `{"devId":"victim-device","chainId":"chain-imp","publicIp":"203.0.113.99","publicP2pPort":30303}`,
			wantStatus:    http.StatusForbidden,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, response := tunnelAPIRequest(t, http.MethodPost, registerURL, tc.authorization, tc.body)
			if status != tc.wantStatus {
				t.Fatalf("status = %d, want %d; body=%s", status, tc.wantStatus, response)
			}
			if strings.Contains(string(response), "attacker-session") {
				t.Fatalf("response echoed a credential: %s", response)
			}
		})
	}

	victim := registry.GetNodeByPeerId("victim-device")
	if victim == nil || victim.PublicIP != "203.0.113.7" || victim.PublicP2PPort != 30303 {
		t.Fatalf("victim node after impersonation = %+v, want original 203.0.113.7:30303", victim)
	}
	if node := registry.GetNodeByChainId("chain-imp"); node == nil || node.DevID != "victim-device" {
		t.Fatalf("chain mapping after impersonation = %+v, want victim-device", node)
	}
	if node := registry.GetNodeByPeerId("attacker-device"); node != nil {
		t.Fatalf("impersonation wrote attacker node: %+v", node)
	}

	status, response = tunnelAPIRequest(t, http.MethodGet, server.URL+"/api/registry/node/dev/victim-device", "", "")
	if status != http.StatusOK || !strings.Contains(string(response), "203.0.113.7") || strings.Contains(string(response), "203.0.113.99") {
		t.Fatalf("public lookup status = %d body=%s, want victim IP only", status, response)
	}
	assertNoTokenInLogs(t, logs, "victim-session", "attacker-session")
}

func TestLegacyRegisterSharesPerSubjectRateLimit(t *testing.T) {
	authorizer := chainOwnershipAuthorizer{users: map[string]string{
		"dev-session":   "dev-device",
		"other-session": "other-device",
	}}
	now := fixedNow()
	server, registry, _ := newLegacyRegisterContractServer(t, authorizer, now)
	registerURL := server.URL + "/api/registry/register"

	for i := 0; i < tunnelAPIRegisterLimitPerMinute; i++ {
		status, response := tunnelAPIRequest(t, http.MethodPost, registerURL, "Bearer dev-session", `{"devId":"dev-device","publicIp":"203.0.113.7","publicP2pPort":30303}`)
		if status != http.StatusOK {
			t.Fatalf("request %d status = %d, want 200; body=%s", i, status, response)
		}
	}

	status, response := tunnelAPIRequest(t, http.MethodPost, registerURL, "Bearer dev-session", `{"devId":"dev-device","publicIp":"203.0.113.7","publicP2pPort":30303}`)
	if status != http.StatusTooManyRequests {
		t.Fatalf("sixth legacy register status = %d, want 429; body=%s", status, response)
	}
	status, response = tunnelAPIRequest(t, http.MethodPost, server.URL+"/api/tunnel/register", "Bearer dev-session", `{"devId":"dev-device","internalIP":"10.0.0.7","internalP2PPort":30303}`)
	if status != http.StatusTooManyRequests {
		t.Fatalf("shared tunnel register status = %d, want 429; body=%s", status, response)
	}

	status, response = tunnelAPIRequest(t, http.MethodPost, registerURL, "Bearer other-session", `{"devId":"other-device","publicIp":"203.0.113.8","publicP2pPort":30303}`)
	if status != http.StatusOK {
		t.Fatalf("other subject status = %d, want 200; body=%s", status, response)
	}
	if node := registry.GetNodeByPeerId("other-device"); node == nil {
		t.Fatal("other subject was refused by a different subject's rate limit")
	}

	limiter := newTunnelAPIRateLimiter(now)
	for i := 0; i < tunnelAPIRateMaxTrackedKeys+5; i++ {
		limiter.allow(fmt.Sprintf("session|%d", i), 1)
	}
	if len(limiter.windows) > tunnelAPIRateMaxTrackedKeys {
		t.Fatalf("tracked rate-limit keys = %d, want <= %d", len(limiter.windows), tunnelAPIRateMaxTrackedKeys)
	}
}

func TestLegacyRegisterLeavesReadAndURIRoutesPublic(t *testing.T) {
	authorizer := chainOwnershipAuthorizer{users: map[string]string{"victim-session": "victim-device"}}
	server, _, _ := newLegacyRegisterContractServer(t, authorizer, fixedNow())
	status, response := tunnelAPIRequest(t, http.MethodPost, server.URL+"/api/registry/register", "Bearer victim-session", `{"devId":"victim-device","chainId":"chain-public","publicIp":"203.0.113.7","publicP2pPort":30303}`)
	if status != http.StatusOK {
		t.Fatalf("register status = %d, want 200; body=%s", status, response)
	}

	for _, path := range []string{
		"/api/registry/nodes",
		"/api/registry/node/dev/victim-device",
		"/api/registry/node/chain/chain-public",
		"/api/uri/generate",
		"/api/uri/resolve?uri=knirv%3A%2F%2Fgw.test%2Fvictim-device.dev",
		"/status",
	} {
		method := http.MethodGet
		body := ""
		if path == "/api/uri/generate" {
			method = http.MethodPost
			body = `{"devId":"victim-device","resourceType":"dev"}`
		}
		status, response = tunnelAPIRequest(t, method, server.URL+path, "", body)
		if status != http.StatusOK {
			t.Fatalf("public %s %s status = %d, want 200; body=%s", method, path, status, response)
		}
	}
}
