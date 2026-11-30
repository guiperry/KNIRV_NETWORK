package tunnel

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/mux"
	"go.uber.org/zap"
)

type chainOwnershipAuthorizer struct {
	users map[string]string
}

func (a chainOwnershipAuthorizer) Authorize(_ context.Context, authorization string) (string, error) {
	credential, err := tunnelBearerCredential(authorization)
	if err != nil {
		return "", err
	}
	if userID, ok := a.users[credential]; ok {
		return userID, nil
	}
	return "", errors.New("invalid session")
}

func (a chainOwnershipAuthorizer) Exchange(context.Context, string) (string, time.Time, error) {
	return "", time.Time{}, errors.New("not supported")
}

func TestTunnelRegisterRejectsChainIDOwnedByAnotherDevice(t *testing.T) {
	authorizer := chainOwnershipAuthorizer{users: map[string]string{
		"victim-token":   "victim-device",
		"attacker-token": "attacker-device",
	}}
	server, registry := newTunnelAPITestServer(t, authorizer, tunnelAdminOnly)

	status, body := tunnelAPIRequest(t, http.MethodPost, server.URL+"/api/tunnel/register", "Bearer victim-token", `{"devId":"victim-device","chainId":"chain-victim","internalIP":"10.0.0.7","internalP2PPort":30303}`)
	if status != http.StatusOK {
		t.Fatalf("victim register status = %d, want 200; body=%s", status, body)
	}

	status, body = tunnelAPIRequest(t, http.MethodPost, server.URL+"/api/tunnel/register", "Bearer attacker-token", `{"devId":"attacker-device","chainId":"chain-victim","internalIP":"10.0.0.8","internalP2PPort":30303}`)
	if status != http.StatusForbidden {
		t.Fatalf("chain hijack register status = %d, want 403; body=%s", status, body)
	}

	node := registry.GetNodeByChainId("chain-victim")
	if node == nil || node.DevID != "victim-device" {
		t.Fatalf("chain mapping after hijack = %+v, want victim-device", node)
	}
	if attacker := registry.GetNodeByPeerId("attacker-device"); attacker != nil {
		t.Fatalf("refused claim still registered attacker node: %+v", attacker)
	}
}

func TestTunnelRegisterAllowsSameDeviceChainIDReRegister(t *testing.T) {
	authorizer := &stubTunnelSessionAuthorizer{userID: "dev-1", token: "session-token", rotatedToken: "rotated-token"}
	server, registry := newTunnelAPITestServer(t, authorizer, tunnelAdminOnly)

	for _, ip := range []string{"10.0.0.7", "10.0.0.8"} {
		status, body := tunnelAPIRequest(t, http.MethodPost, server.URL+"/api/tunnel/register", "Bearer session-token", `{"devId":"dev-1","chainId":"chain-shared","internalIP":"`+ip+`","internalP2PPort":30303}`)
		if status != http.StatusOK {
			t.Fatalf("re-register %s status = %d, want 200; body=%s", ip, status, body)
		}
	}
	if node := registry.GetNodeByChainId("chain-shared"); node == nil || node.DevID != "dev-1" {
		t.Fatalf("chain mapping after re-register = %+v, want dev-1", node)
	}
	if node := registry.GetNodeByPeerId("dev-1"); node == nil || node.InternalIP != "10.0.0.8" {
		t.Fatalf("re-registered node = %+v, want updated internalIP", node)
	}
}

func TestTunnelRegisterAllowsDevicesWithoutChainID(t *testing.T) {
	authorizer := chainOwnershipAuthorizer{users: map[string]string{
		"first-token":  "first-device",
		"second-token": "second-device",
	}}
	server, registry := newTunnelAPITestServer(t, authorizer, tunnelAdminOnly)

	for _, tc := range []struct{ token, devID string }{
		{token: "first-token", devID: "first-device"},
		{token: "second-token", devID: "second-device"},
	} {
		status, body := tunnelAPIRequest(t, http.MethodPost, server.URL+"/api/tunnel/register", "Bearer "+tc.token, `{"devId":"`+tc.devID+`","internalIP":"10.0.0.9","internalP2PPort":30303}`)
		if status != http.StatusOK {
			t.Fatalf("register %s status = %d, want 200; body=%s", tc.devID, status, body)
		}
	}
	if registry.GetNodeByPeerId("first-device") == nil || registry.GetNodeByPeerId("second-device") == nil {
		t.Fatal("both chainless devices should be registered")
	}
}

type rawControlAuthTransport struct{}

func (rawControlAuthTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	owner := strings.TrimPrefix(request.Header.Get("Authorization"), "Bearer ")
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(`{"user_id":"` + owner + `"}`)),
		Request:    request,
	}, nil
}

type rawControlFixture struct {
	listener net.Listener
	clients  []net.Conn
	done     chan struct{}
}

func newRawControlFixture(t *testing.T) (*rawControlFixture, *RegistryManager, *TunnelManager) {
	t.Helper()
	logger := zap.NewNop()
	registry := NewRegistryManager(logger)
	tunnelManager := NewTunnelManager(logger)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("loopback control listen: %v", err)
	}
	cl := NewControlListener(0, registry, tunnelManager, &Config{
		HTTPAPIPort:         13000,
		ControlListenerPort: 13003,
		PublicRelayPort:     13004,
		ServerPublicHost:    "gw.test",
	}, logger)
	cl.httpClient = &http.Client{Transport: rawControlAuthTransport{}}
	fixture := &rawControlFixture{listener: listener, done: make(chan struct{})}
	go func() {
		defer close(fixture.done)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go cl.handleConnection(conn)
		}
	}()
	t.Cleanup(func() {
		for _, client := range fixture.clients {
			_ = client.Close()
		}
		_ = listener.Close()
		select {
		case <-fixture.done:
		case <-time.After(2 * time.Second):
			t.Error("control accept loop did not stop")
		}
	})
	return fixture, registry, tunnelManager
}

func (f *rawControlFixture) dial(t *testing.T) net.Conn {
	t.Helper()
	conn, err := net.Dial("tcp", f.listener.Addr().String())
	if err != nil {
		t.Fatalf("dial loopback control: %v", err)
	}
	f.clients = append(f.clients, conn)
	return conn
}

func rawIdentifyOnce(conn net.Conn, message ControlMessage) (ControlMessage, bool, error) {
	payload, err := json.Marshal(message)
	if err != nil {
		return ControlMessage{}, false, err
	}
	if _, err := conn.Write(append(payload, '\n')); err != nil {
		return ControlMessage{}, false, err
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	defer conn.SetReadDeadline(time.Time{})
	reader := bufio.NewReader(conn)
	line, err := reader.ReadString('\n')
	if err != nil {
		return ControlMessage{}, false, err
	}
	var response ControlMessage
	if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &response); err != nil {
		return ControlMessage{}, false, err
	}
	if response.Action == "SUCCESS" {
		return response, false, nil
	}
	_, err = reader.ReadByte()
	return response, err != nil, nil
}

func rawControlIDENTIFY(devID, chainID, ip string, port int) ControlMessage {
	return ControlMessage{
		Action:          "IDENTIFY",
		DevID:           devID,
		ChainID:         chainID,
		InternalIP:      ip,
		InternalP2PPort: port,
		Type:            "dev",
		Token:           "Bearer " + devID,
	}
}

func mustRawIDENTIFY(t *testing.T, conn net.Conn, message ControlMessage) ControlMessage {
	t.Helper()
	response, _, err := rawIdentifyOnce(conn, message)
	if err != nil {
		t.Fatalf("IDENTIFY response: %v", err)
	}
	return response
}

func TestTunnelRawControlIdentifyRejectsChainIDOwnedByAnotherDevice(t *testing.T) {
	fixture, registry, tunnelManager := newRawControlFixture(t)

	victim := fixture.dial(t)
	if response := mustRawIDENTIFY(t, victim, rawControlIDENTIFY("victim-device", "chain-raw", "10.0.0.7", 30303)); response.Action != "SUCCESS" {
		t.Fatalf("victim IDENTIFY = %+v, want SUCCESS", response)
	}

	attacker := fixture.dial(t)
	response, closed, err := rawIdentifyOnce(attacker, rawControlIDENTIFY("attacker-device", "chain-raw", "10.0.0.8", 30303))
	if err != nil {
		t.Fatalf("attacker IDENTIFY response: %v", err)
	}
	if response.Action != "ERROR" || !strings.Contains(response.Message, "chainId already registered to another device") {
		t.Fatalf("attacker IDENTIFY = %+v, want ERROR with chain ownership message", response)
	}
	if !closed {
		t.Fatal("refused control connection was left open, want existing ERROR+close behaviour")
	}

	if node := registry.GetNodeByChainId("chain-raw"); node == nil || node.DevID != "victim-device" {
		t.Fatalf("chain mapping after refused IDENTIFY = %+v, want victim-device", node)
	}
	if node := registry.GetNodeByPeerId("attacker-device"); node != nil {
		t.Fatalf("refused IDENTIFY registered attacker node: %+v", node)
	}
	if socket := tunnelManager.GetControlSocket("attacker-device"); socket != nil {
		t.Fatal("refused IDENTIFY registered an attacker control socket")
	}
	if socket := tunnelManager.GetControlSocket("victim-device"); socket == nil {
		t.Fatal("refused IDENTIFY removed the victim control socket")
	}
}

func TestTunnelRawControlIdentifyAllowsSameDeviceChainIDReIdentify(t *testing.T) {
	fixture, registry, _ := newRawControlFixture(t)

	for _, ip := range []string{"10.0.0.7", "10.0.0.8"} {
		conn := fixture.dial(t)
		response := mustRawIDENTIFY(t, conn, rawControlIDENTIFY("dev-1", "chain-own", ip, 30303))
		if response.Action != "SUCCESS" {
			t.Fatalf("re-identify %s = %+v, want SUCCESS", ip, response)
		}
	}
	if node := registry.GetNodeByChainId("chain-own"); node == nil || node.DevID != "dev-1" {
		t.Fatalf("chain mapping after re-identify = %+v, want dev-1", node)
	}
	if node := registry.GetNodeByPeerId("dev-1"); node == nil || node.InternalIP != "10.0.0.8" {
		t.Fatalf("re-identified node = %+v, want updated internalIP", node)
	}
}

func TestTunnelRawControlIdentifyAllowsDevicesWithoutChainID(t *testing.T) {
	fixture, registry, _ := newRawControlFixture(t)

	for _, devID := range []string{"first-device", "second-device"} {
		conn := fixture.dial(t)
		response := mustRawIDENTIFY(t, conn, rawControlIDENTIFY(devID, "", "127.0.0.1", 30303))
		if response.Action != "SUCCESS" {
			t.Fatalf("chainless %s IDENTIFY = %+v, want SUCCESS", devID, response)
		}
	}
	if registry.GetNodeByPeerId("first-device") == nil || registry.GetNodeByPeerId("second-device") == nil {
		t.Fatal("both chainless devices should be registered")
	}
}

func TestTunnelRawControlIdentifyConcurrentChainClaimsAreAtomic(t *testing.T) {
	fixture, registry, _ := newRawControlFixture(t)

	const claimants = 8
	type claimResult struct {
		devID    string
		response ControlMessage
		closed   bool
		err      error
	}
	results := make(chan claimResult, claimants)
	for i := 0; i < claimants; i++ {
		devID := fmt.Sprintf("race-device-%d", i)
		conn := fixture.dial(t)
		go func(devID string, conn net.Conn) {
			response, closed, err := rawIdentifyOnce(conn, rawControlIDENTIFY(devID, "chain-race", "127.0.0.1", 30303))
			results <- claimResult{devID: devID, response: response, closed: closed, err: err}
		}(devID, conn)
	}

	owner := ""
	successes := 0
	for i := 0; i < claimants; i++ {
		result := <-results
		if result.err != nil {
			t.Fatalf("%s IDENTIFY response: %v", result.devID, result.err)
		}
		switch result.response.Action {
		case "SUCCESS":
			successes++
			owner = result.devID
		case "ERROR":
			if !result.closed || !strings.Contains(result.response.Message, "chainId already registered") {
				t.Fatalf("%s refusal = %+v closed=%v, want ERROR+close", result.devID, result.response, result.closed)
			}
		default:
			t.Fatalf("%s IDENTIFY action = %q, want SUCCESS or ERROR", result.devID, result.response.Action)
		}
	}
	if successes != 1 {
		t.Fatalf("successful chain claims = %d, want 1", successes)
	}
	if node := registry.GetNodeByChainId("chain-race"); node == nil || node.DevID != owner {
		t.Fatalf("chain mapping = %+v, want winner %s", node, owner)
	}
	for i := 0; i < claimants; i++ {
		devID := fmt.Sprintf("race-device-%d", i)
		if devID != owner && registry.GetNodeByPeerId(devID) != nil {
			t.Errorf("losing claimant %s was registered", devID)
		}
	}
}

func newLegacyRegistryTestServer(t *testing.T) (*httptest.Server, *RegistryManager) {
	t.Helper()
	logger := zap.NewNop()
	registry := NewRegistryManager(logger)
	handler := NewHandler(registry, nil, &Config{
		HTTPAPIPort:         13000,
		ControlListenerPort: 13003,
		PublicRelayPort:     13004,
		STUNPort:            13005,
		ServerPublicHost:    "gw.test",
	}, logger)
	router := mux.NewRouter()
	handler.RegisterRoutes(router)
	handler.RegisterAPIRoutes(router, APIDeps{
		SessionAuthorizer: chainOwnershipAuthorizer{users: map[string]string{
			"victim-session":   "victim-device",
			"attacker-session": "attacker-device",
			"other-session":    "other-device",
		}},
		IsAdmin: func(*http.Request) bool { return false },
		Now:     func() time.Time { return time.Unix(1700000000, 0) },
	})
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)
	return server, registry
}

func TestLegacyRegistryRouteRefusesChainIDOwnedByAnotherDevice(t *testing.T) {
	server, registry := newLegacyRegistryTestServer(t)

	status, body := tunnelAPIRequest(t, http.MethodPost, server.URL+"/api/tunnel/register", "Bearer victim-session", `{"devId":"victim-device","chainId":"chain-legacy","internalIP":"10.0.0.7","internalP2PPort":30303}`)
	if status != http.StatusOK {
		t.Fatalf("victim tunnel register status = %d, want 200; body=%s", status, body)
	}

	status, body = tunnelAPIRequest(t, http.MethodPost, server.URL+"/api/registry/register", "Bearer attacker-session", `{"devId":"attacker-device","chainId":"chain-legacy","publicIp":"203.0.113.9","publicP2pPort":30303}`)
	if status != http.StatusForbidden {
		t.Fatalf("legacy chain hijack status = %d, want 403; body=%s", status, body)
	}
	if !strings.Contains(string(body), "chainId already registered to another device") {
		t.Fatalf("legacy refusal body = %q, want chain ownership message", body)
	}
	if node := registry.GetNodeByChainId("chain-legacy"); node == nil || node.DevID != "victim-device" {
		t.Fatalf("chain mapping after legacy hijack = %+v, want victim-device", node)
	}
	if node := registry.GetNodeByPeerId("attacker-device"); node != nil {
		t.Fatalf("refused legacy register wrote attacker node: %+v", node)
	}
}

func TestLegacyRegistryRouteAllowsSameDeviceAndChainlessRegistrations(t *testing.T) {
	server, registry := newLegacyRegistryTestServer(t)

	for _, tc := range []struct{ devID, chainID, token string }{
		{devID: "victim-device", chainID: "chain-legacy-own", token: "victim-session"},
		{devID: "victim-device", chainID: "chain-legacy-own", token: "victim-session"},
		{devID: "other-device", chainID: "", token: "other-session"},
	} {
		request := fmt.Sprintf(`{"devId":%q,"chainId":%q,"publicIp":"203.0.113.9","publicP2pPort":30303}`, tc.devID, tc.chainID)
		status, body := tunnelAPIRequest(t, http.MethodPost, server.URL+"/api/registry/register", "Bearer "+tc.token, request)
		if status != http.StatusOK {
			t.Fatalf("legacy register %s/%q status = %d, want 200; body=%s", tc.devID, tc.chainID, status, body)
		}
	}
	if node := registry.GetNodeByChainId("chain-legacy-own"); node == nil || node.DevID != "victim-device" {
		t.Fatalf("chain mapping after same-device re-register = %+v, want victim-device", node)
	}
	if registry.GetNodeByPeerId("other-device") == nil {
		t.Fatal("chainless legacy registration was refused")
	}
}

func TestRegisterBootnodeRefusesChainIDOwnedByAnotherDevice(t *testing.T) {
	registry := NewRegistryManager(zap.NewNop())
	if _, claimed := registry.RegisterNodeViaAPI("victim-device", "chain-boot", "203.0.113.7", 30303, "dev"); !claimed {
		t.Fatal("victim API register refused")
	}
	err := registry.RegisterBootnode("bootnode-attacker", "chain-boot", "203.0.113.8", 30304)
	if err == nil || !strings.Contains(err.Error(), "already registered to another device") {
		t.Fatalf("bootnode hijack error = %v, want chain ownership refusal", err)
	}
	if node := registry.GetNodeByChainId("chain-boot"); node == nil || node.DevID != "victim-device" {
		t.Fatalf("chain mapping after bootnode hijack = %+v, want victim-device", node)
	}
	if node := registry.GetNodeByPeerId("bootnode-attacker"); node != nil {
		t.Fatalf("refused bootnode wrote node: %+v", node)
	}
}

func TestRegisterBootnodeAllowsSameDeviceChainID(t *testing.T) {
	registry := NewRegistryManager(zap.NewNop())
	for _, ip := range []string{"203.0.113.7", "203.0.113.8"} {
		if err := registry.RegisterBootnode("bootnode-1", "chain-boot-own", ip, 30304); err != nil {
			t.Fatalf("bootnode register %s: %v", ip, err)
		}
	}
	node, err := registry.GetBootnodeByChainID("chain-boot-own")
	if err != nil || node == nil || node.DevID != "bootnode-1" || node.PublicIP != "203.0.113.8" {
		t.Fatalf("bootnode after re-register = %+v, err=%v, want bootnode-1 at 203.0.113.8", node, err)
	}
}

func TestDeregisterControlSocketKeepsAnotherOwnerMapping(t *testing.T) {
	registry := NewRegistryManager(zap.NewNop())
	if _, claimed := registry.RegisterNodeViaControlSocket("victim-device", "chain-dereg", "10.0.0.7", 30303, "dev", "socket-old", "gw.test", 13004); !claimed {
		t.Fatal("victim control register refused")
	}
	registry.mu.Lock()
	registry.chainIdToPeerId["chain-dereg"] = "new-owner"
	registry.mu.Unlock()

	registry.DeregisterNodeByControlSocket("socket-old")
	if got := registry.chainIdToPeerId["chain-dereg"]; got != "new-owner" {
		t.Fatalf("chain mapping after stale socket deregistration = %q, want new-owner", got)
	}
}

func newAuthServerControlListener(t *testing.T, handler http.HandlerFunc) *ControlListener {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	target, err := url.Parse(server.URL)
	if err != nil {
		t.Fatalf("parse auth server URL: %v", err)
	}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", target.Host)
		},
	}
	return &ControlListener{httpClient: &http.Client{Transport: transport, Timeout: 5 * time.Second}}
}

func TestValidateControlTokenUsesNormalAuthResponseBody(t *testing.T) {
	authHeader := make(chan string, 1)
	cl := newAuthServerControlListener(t, func(w http.ResponseWriter, r *http.Request) {
		authHeader <- r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"user_id":"dev-7","username":"dev-7","role":"dev"}`)
	})

	userID, err := cl.validateControlToken(context.Background(), "Bearer dev-7")
	if err != nil {
		t.Fatalf("validateControlToken with a normal body: %v", err)
	}
	if userID != "dev-7" {
		t.Fatalf("authenticated user = %q, want dev-7", userID)
	}
	select {
	case got := <-authHeader:
		if got != "Bearer dev-7" {
			t.Fatalf("forwarded Authorization = %q, want Bearer dev-7", got)
		}
	case <-time.After(time.Second):
		t.Fatal("auth server did not observe the request")
	}
}

func TestValidateControlTokenRejectsBadAuthResponses(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		body    string
		wantErr string
	}{
		{name: "empty body", status: http.StatusOK, body: "", wantErr: "failed to parse auth response"},
		{name: "malformed JSON", status: http.StatusOK, body: `{`, wantErr: "failed to parse auth response"},
		{name: "empty user id", status: http.StatusOK, body: `{"user_id":""}`, wantErr: "empty user id"},
		{name: "unauthorized", status: http.StatusUnauthorized, body: `{"user_id":"dev-7"}`, wantErr: "invalid or expired session token"},
		{name: "server error", status: http.StatusInternalServerError, body: `oops`, wantErr: "authorization service returned 500"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cl := newAuthServerControlListener(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				if tc.body != "" {
					_, _ = io.WriteString(w, tc.body)
				}
			})
			_, err := cl.validateControlToken(context.Background(), "Bearer dev-7")
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %v, want substring %q", err, tc.wantErr)
			}
		})
	}
}
