package p2p

import (
	"bytes"
	"context"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"KNIRVCHAIN/config"
)

// gwTestToken is a fixed, obviously fake internal token used only by these tests.
const gwTestToken = "gw-test-internal-token-7f3a9c"

// gwSeen is one request as the fake gateway saw it.
type gwSeen struct {
	Path      string
	RawQuery  string
	Token     string
	HasHeader bool
}

// recordingGateway is an httptest gateway that records every request it receives.
type recordingGateway struct {
	mu   sync.Mutex
	seen []gwSeen
	srv  *httptest.Server
}

func newRecordingGateway(t *testing.T) *recordingGateway {
	t.Helper()
	g := &recordingGateway{}
	g.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		vals := r.Header.Values(gatewayInternalTokenHeader)
		tok := ""
		if len(vals) > 0 {
			tok = vals[0]
		}
		g.mu.Lock()
		g.seen = append(g.seen, gwSeen{Path: r.URL.Path, RawQuery: r.URL.RawQuery, Token: tok, HasHeader: len(vals) > 0})
		g.mu.Unlock()
		switch r.URL.Path {
		case "/p2p/peer-id":
			io.WriteString(w, `{"peer_id":"12D3KooWTestPeer"}`)
		case "/p2p/self-addrs":
			io.WriteString(w, `{"addrs":["/ip4/10.0.0.1/tcp/4001"]}`)
		case "/dht/find":
			io.WriteString(w, `[]`)
		case "/p2p/peers":
			io.WriteString(w, `{"peers":["peer-a","peer-b"]}`)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	t.Cleanup(g.srv.Close)
	return g
}

func (g *recordingGateway) snapshot() []gwSeen {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]gwSeen, len(g.seen))
	copy(out, g.seen)
	return out
}

// newGatewayTestClient builds a GatewayClient through NewGatewayClient, so the
// token is read the same way production reads it. No socket path is set, so no
// background callback registration starts.
func newGatewayTestClient(t *testing.T, gatewayURL string) *GatewayClient {
	t.Helper()
	cfg := &config.Config{}
	cfg.Consensus.GatewayURL = gatewayURL
	c, err := NewGatewayClient("test-chain", 4001, false, false, config.Root, cfg)
	if err != nil {
		t.Fatalf("NewGatewayClient: %v", err)
	}
	t.Cleanup(c.Close)
	return c
}

// exerciseGatewayCalls makes one call to each chain -> gateway request kind:
// register-callback, dht/cache-resource, dht/find, p2p/peer-id, p2p/self-addrs.
func exerciseGatewayCalls(t *testing.T, c *GatewayClient) {
	t.Helper()
	ctx := context.Background()
	if err := c.registerCallback("/tmp/chain-test.sock"); err != nil {
		t.Fatalf("registerCallback: %v", err)
	}
	if err := c.CacheResource(ctx, "res-1", "agent"); err != nil {
		t.Fatalf("CacheResource: %v", err)
	}
	if _, err := c.FindResource(ctx, "res-1", "agent"); err != nil {
		t.Fatalf("FindResource: %v", err)
	}
	if got := c.GetPeerID(); got != "12D3KooWTestPeer" {
		t.Fatalf("GetPeerID = %q, want 12D3KooWTestPeer", got)
	}
	if got := c.GetSelfMultiaddrs(); len(got) != 1 {
		t.Fatalf("GetSelfMultiaddrs = %v, want one addr", got)
	}
}

var gwWantPaths = []string{
	"/p2p/register-callback",
	"/dht/cache-resource",
	"/dht/find",
	"/p2p/peer-id",
	"/p2p/self-addrs",
}

func TestGatewayClientSendsInternalTokenOnEveryGatewayCall(t *testing.T) {
	t.Setenv(gatewayInternalAuthTokenEnv, gwTestToken)
	gw := newRecordingGateway(t)
	c := newGatewayTestClient(t, gw.srv.URL)

	exerciseGatewayCalls(t, c)

	seen := gw.snapshot()
	byPath := map[string]gwSeen{}
	for _, s := range seen {
		byPath[s.Path] = s
	}
	for _, p := range gwWantPaths {
		s, ok := byPath[p]
		if !ok {
			t.Fatalf("gateway never received %s (saw %d requests)", p, len(seen))
		}
		if !s.HasHeader || s.Token != gwTestToken {
			t.Errorf("%s: X-KNIRV-Internal-Token header = %q (present=%v), want the configured token", p, s.Token, s.HasHeader)
		}
		if strings.Contains(s.RawQuery, gwTestToken) {
			t.Errorf("%s: token appears in the query string", p)
		}
	}
}

func TestGatewayClientOmitsInternalTokenWhenUnset(t *testing.T) {
	// Whitespace-only counts as unset (the value is trimmed, as in the blockchain helper).
	t.Setenv(gatewayInternalAuthTokenEnv, "   ")
	var logs bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(prev) })
	gatewayTokenUnsetWarnOnce = sync.Once{} // the WARN is per process; start this test from a clean state

	gw := newRecordingGateway(t)
	c := newGatewayTestClient(t, gw.srv.URL)

	// Two rounds: the unset WARN must still appear only once.
	exerciseGatewayCalls(t, c)
	exerciseGatewayCalls(t, c)

	seen := gw.snapshot()
	if len(seen) == 0 {
		t.Fatal("gateway received no requests")
	}
	for _, s := range seen {
		if s.HasHeader {
			t.Errorf("%s: header sent while token unset (value %q)", s.Path, s.Token)
		}
	}
	warnings := strings.Count(logs.String(), gatewayInternalAuthTokenEnv+" is unset")
	if warnings != 1 {
		t.Errorf("unset WARN logged %d times over two rounds, want exactly 1; log=%q", warnings, logs.String())
	}
}

func TestGatewayClientInternalTokenNotInURLOrLogs(t *testing.T) {
	t.Setenv(gatewayInternalAuthTokenEnv, gwTestToken)
	var logs bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(prev) })

	gw := newRecordingGateway(t)
	c := newGatewayTestClient(t, gw.srv.URL)
	exerciseGatewayCalls(t, c)

	// A 500 from the gateway: the error string must not carry the token.
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(bad.Close)
	errC := newGatewayTestClient(t, bad.URL)
	if err := errC.CacheResource(context.Background(), "res-2", "agent"); err == nil {
		t.Fatal("CacheResource against a 500 gateway returned no error")
	} else if strings.Contains(err.Error(), gwTestToken) {
		t.Errorf("error string contains the token: %q", err.Error())
	}

	// A closed gateway: the transport error includes the URL, which must not carry the token.
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	deadURL := dead.URL
	dead.Close()
	deadC := newGatewayTestClient(t, deadURL)
	if err := deadC.CacheResource(context.Background(), "res-3", "agent"); err == nil {
		t.Fatal("CacheResource against a closed gateway returned no error")
	} else if strings.Contains(err.Error(), gwTestToken) {
		t.Errorf("transport error contains the token: %q", err.Error())
	}

	for _, s := range gw.snapshot() {
		if strings.Contains(s.RawQuery, gwTestToken) || strings.Contains(s.Path, gwTestToken) {
			t.Errorf("%s: token present in the request URL", s.Path)
		}
	}
	if strings.Contains(logs.String(), gwTestToken) {
		t.Errorf("token written to the log: %q", logs.String())
	}
}

// Scratch fix (validator, ported): the token is read once at construction; a later env change must not affect requests.
func TestGatewayClientReadsInternalTokenOnce(t *testing.T) {
	t.Setenv(gatewayInternalAuthTokenEnv, gwTestToken)
	gw := newRecordingGateway(t)
	c := newGatewayTestClient(t, gw.srv.URL)
	t.Setenv(gatewayInternalAuthTokenEnv, "rotated-after-construction")
	exerciseGatewayCalls(t, c)
	for _, s := range gw.snapshot() {
		if s.Token != gwTestToken {
			t.Errorf("%s: sent %q, want the token read at construction", s.Path, s.Token)
		}
	}
}

// A redirect to another host must not be followed: the custom token header
// would otherwise be forwarded to the redirect target.
func TestGatewayClientDoesNotFollowRedirectToOtherHost(t *testing.T) {
	t.Setenv(gatewayInternalAuthTokenEnv, gwTestToken)

	var mu sync.Mutex
	var targetTokens []string
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		targetTokens = append(targetTokens, r.Header.Get(gatewayInternalTokenHeader))
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(target.Close)
	_, port, err := net.SplitHostPort(target.Listener.Addr().String())
	if err != nil {
		t.Fatalf("SplitHostPort: %v", err)
	}
	// "localhost" is a different host name from the gateway's 127.0.0.1.
	targetURL := "http://localhost:" + port

	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, targetURL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(gw.Close)

	c := newGatewayTestClient(t, gw.URL)
	if err := c.CacheResource(context.Background(), "res-redirect", "agent"); err == nil {
		t.Fatal("CacheResource through a redirect returned no error; the redirect must not be followed")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(targetTokens) != 0 {
		t.Fatalf("redirect target received %d request(s) (tokens %q); redirects must not be followed", len(targetTokens), targetTokens)
	}
}

// https gateways receive the token; the test trusts the httptest TLS certificate only.
func TestGatewayClientSendsTokenOverHTTPS(t *testing.T) {
	t.Setenv(gatewayInternalAuthTokenEnv, gwTestToken)
	var mu sync.Mutex
	var tokens []string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		tokens = append(tokens, r.Header.Get(gatewayInternalTokenHeader))
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	c := newGatewayTestClient(t, srv.URL)
	c.httpClient.Transport = srv.Client().Transport
	if err := c.CacheResource(context.Background(), "res-tls", "agent"); err != nil {
		t.Fatalf("CacheResource over https: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(tokens) != 1 || tokens[0] != gwTestToken {
		t.Fatalf("https gateway saw tokens %q, want exactly the configured token", tokens)
	}
}

func TestGatewayTokenAllowedPolicy(t *testing.T) {
	cases := []struct {
		url  string
		want bool
	}{
		{"https://gateway.example.com", true},
		{"https://10.0.0.5:8443", true},
		{"http://localhost:8080", true},
		{"http://LOCALHOST:8080", true},
		{"http://127.0.0.1:8080", true},
		{"http://127.0.0.2:8080", true},
		{"http://[::1]:8080", true},
		{"http://gateway.example.com:8080", false},
		{"http://10.0.0.5:8080", false},
		{"ftp://localhost:8080", false},
		{"://bad", false},
	}
	for _, tc := range cases {
		if got := gatewayTokenAllowed(tc.url); got != tc.want {
			t.Errorf("gatewayTokenAllowed(%q) = %v, want %v", tc.url, got, tc.want)
		}
	}
}

// Plain http to a non-loopback host: the token is withheld, one WARN is logged, and no request carries the header.
func TestGatewayClientWithholdsTokenOverPlainHTTPToNonLoopback(t *testing.T) {
	t.Setenv(gatewayInternalAuthTokenEnv, gwTestToken)
	var logs bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(prev) })

	gatewayTokenWithheldWarnOnce = sync.Once{} // this test checks the per-process WARN from a clean state

	const gwURL = "http://gateway.example.invalid:8080"
	c := newGatewayTestClient(t, gwURL)
	if c.internalToken != "" || !c.tokenWithheld {
		t.Fatalf("internalToken=%q tokenWithheld=%v; want token withheld", c.internalToken, c.tokenWithheld)
	}
	for i := 0; i < 2; i++ {
		req, err := c.gatewayRequest(context.Background(), http.MethodGet, gwURL+"/p2p/peer-id", nil)
		if err != nil {
			t.Fatalf("gatewayRequest: %v", err)
		}
		if got := req.Header.Get(gatewayInternalTokenHeader); got != "" {
			t.Fatalf("header sent to a plain-http non-loopback gateway: %q", got)
		}
	}
	if n := strings.Count(logs.String(), "withheld"); n != 1 {
		t.Errorf("withheld WARN logged %d times, want exactly 1; log=%q", n, logs.String())
	}
	if strings.Contains(logs.String(), gwTestToken) {
		t.Errorf("token written to the log: %q", logs.String())
	}
}

// Shared, in-process p2p_consensus paths: a client that dials the recording gateway over tcp.
func tcpClientTo(addr string) *http.Client {
	return &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
			},
		},
	}
}

// The two p2p_consensus gateway paths (publishToGateway, GetPeerCount) must send the token.
func TestP2PConsensusGatewayPathsSendInternalToken(t *testing.T) {
	gw := newRecordingGateway(t)
	pcm := &P2PConsensusManager{
		gatewayClient: tcpClientTo(gw.srv.Listener.Addr().String()),
		internalToken: gwTestToken,
	}
	if err := pcm.publishToGateway("/p2p/publish-block", []byte(`{"chain_id":"c"}`)); err != nil {
		t.Fatalf("publish-block: %v", err)
	}
	if err := pcm.publishToGateway("/p2p/publish-tx", []byte(`{"chain_id":"c"}`)); err != nil {
		t.Fatalf("publish-tx: %v", err)
	}
	if n := pcm.GetPeerCount(); n != 2 {
		t.Fatalf("GetPeerCount = %d, want 2", n)
	}
	byPath := map[string]gwSeen{}
	for _, s := range gw.snapshot() {
		byPath[s.Path] = s
	}
	for _, p := range []string{"/p2p/publish-block", "/p2p/publish-tx", "/p2p/peers"} {
		s, ok := byPath[p]
		if !ok {
			t.Fatalf("gateway never received %s", p)
		}
		if !s.HasHeader || s.Token != gwTestToken {
			t.Errorf("%s: header = %q (present=%v), want the configured token", p, s.Token, s.HasHeader)
		}
	}
}

// The consensus manager takes the token from the GatewayClient constructor value: one env read.
func TestP2PConsensusReadsTokenFromGatewayClientConstructor(t *testing.T) {
	t.Setenv(gatewayInternalAuthTokenEnv, gwTestToken)
	gc := newGatewayTestClient(t, "http://localhost:8080")
	t.Setenv(gatewayInternalAuthTokenEnv, "rotated-after-construction")
	pcm, err := NewP2PConsensusManager(nil, gc, config.Root)
	if err != nil {
		t.Fatalf("NewP2PConsensusManager: %v", err)
	}
	t.Cleanup(pcm.cancel)
	if pcm.internalToken != gwTestToken {
		t.Errorf("pcm.internalToken = %q, want the token read by the GatewayClient constructor", pcm.internalToken)
	}
}

// Readers must check the HTTP status before decoding: a 3xx/4xx/5xx JSON body is
// not peer data. The 302 points at a second server, which must see no request.
func TestGatewayReadersRejectNon200Responses(t *testing.T) {
	t.Setenv(gatewayInternalAuthTokenEnv, gwTestToken)
	const forged = `{"peer_id":"forged-peer","addrs":["/ip4/6.6.6.6/tcp/1"]}`
	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		io.WriteString(w, forged)
	}))
	t.Cleanup(target.Close)

	for _, status := range []int{http.StatusFound, http.StatusBadRequest, http.StatusInternalServerError} {
		status := status
		gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", target.URL+r.URL.Path)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			io.WriteString(w, forged)
		}))
		t.Cleanup(gw.Close)
		c := newGatewayTestClient(t, gw.URL)

		if got := c.GetPeerID(); got != "" {
			t.Errorf("status %d: GetPeerID = %q, want empty", status, got)
		}
		if got := c.GetSelfMultiaddrs(); len(got) != 0 {
			t.Errorf("status %d: GetSelfMultiaddrs = %v, want none", status, got)
		}
		peers, err := c.FindGenericResource("res-1", "agent")
		if err == nil || len(peers) != 0 {
			t.Errorf("status %d: FindGenericResource = %v, %v; want an error and no peers", status, peers, err)
		}
		if err != nil && (strings.Contains(err.Error(), "forged") || strings.Contains(err.Error(), "6.6.6.6")) {
			t.Errorf("status %d: error text leaks the body: %q", status, err.Error())
		}
	}
	if n := targetHits.Load(); n != 0 {
		t.Errorf("redirect target received %d requests, want 0", n)
	}
}

// Lookalike hosts must not get the token (survivors of DIRECT_V_ChainP2PToken2).
func TestGatewayTokenPolicyRejectsLoopbackLookalikes(t *testing.T) {
	for _, u := range []string{
		"http://127.0.0.1.evil.com:8080",
		"http://127.0.0.2.evil.net",
		"http://localhost.evil.com:8080",
		"http://localhost.evil.com",
		"http://127.0.0.1@evil.com",
		"http://localhost@evil.com",
	} {
		if gatewayTokenAllowed(u) {
			t.Errorf("gatewayTokenAllowed(%q) = true, want false (lookalike host)", u)
		}
	}
}

// Fail-closed policy decisions, pinned as explicit cases: a zone-scoped loopback
// literal, a trailing-dot localhost and a short-form 127.1 are all withheld.
func TestGatewayTokenPolicyFailClosedCases(t *testing.T) {
	for _, u := range []string{
		"http://[::1%25lo]:8080",
		"http://localhost.:8080",
		"http://127.1:8080",
	} {
		if gatewayTokenAllowed(u) {
			t.Errorf("gatewayTokenAllowed(%q) = true, want false (fail-closed)", u)
		}
	}
}

// Survivor: with a discovery service that is not a *GatewayClient (nil here),
// the consensus manager must read the token from the environment.
func TestP2PConsensusNonGatewayDiscoveryReadsTokenFromEnv(t *testing.T) {
	t.Setenv(gatewayInternalAuthTokenEnv, gwTestToken)
	pcm, err := NewP2PConsensusManager(nil, nil, config.Root)
	if err != nil {
		t.Fatalf("NewP2PConsensusManager: %v", err)
	}
	t.Cleanup(pcm.cancel)
	if pcm.internalToken != gwTestToken {
		t.Errorf("pcm.internalToken = %q, want the token from the environment", pcm.internalToken)
	}
}

// Survivor: a nil gateway client must return an error from publish and 0 peers, never panic.
func TestP2PPublishToNilClientReturnsErrorNoPanic(t *testing.T) {
	pcm := &P2PConsensusManager{internalToken: gwTestToken}
	if err := pcm.publishToGateway("/p2p/publish-block", []byte(`{}`)); err == nil {
		t.Fatal("publishToGateway with nil client: want error, got nil")
	}
	if n := pcm.GetPeerCount(); n != 0 {
		t.Errorf("GetPeerCount with nil client = %d, want 0", n)
	}
}

// The withheld WARN is process-wide: two withheld clients log it once.
func TestGatewayWithheldWarnLoggedOncePerProcess(t *testing.T) {
	t.Setenv(gatewayInternalAuthTokenEnv, gwTestToken)
	var logs bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(prev) })
	gatewayTokenWithheldWarnOnce = sync.Once{}

	newGatewayTestClient(t, "http://gateway.example.invalid:8080")
	newGatewayTestClient(t, "http://gateway.example.invalid:9090")
	if n := strings.Count(logs.String(), "withheld"); n != 1 {
		t.Errorf("withheld WARN logged %d times across two clients, want 1", n)
	}
}
