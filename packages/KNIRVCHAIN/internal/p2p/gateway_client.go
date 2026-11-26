package p2p

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"KNIRVCHAIN/config"
	"KNIRVCHAIN/internal/types"

	"github.com/libp2p/go-libp2p/core/peer"
)

// DiscoveryResourceType mirrors types.DiscoveryResourceType for convenience.
type DiscoveryResourceType = types.DiscoveryResourceType

const (
	callbackRetryInterval = 2 * time.Second
	callbackRetryWindow   = 2 * time.Minute
)

// gatewayInternalAuthTokenEnv names the env var that holds the shared internal
// token (the same one the chain's route_peer_auth.go reads). The launcher sets it
// for the chain child process.
const gatewayInternalAuthTokenEnv = "KNIRV_INTERNAL_AUTH_TOKEN"

// gatewayInternalTokenHeader carries the internal token on every chain -> gateway
// request. The token is never placed in a URL and never logged.
const gatewayInternalTokenHeader = "X-KNIRV-Internal-Token"

// readGatewayInternalToken returns the trimmed KNIRV_INTERNAL_AUTH_TOKEN value.
// Callers read it once, at construction.
func readGatewayInternalToken() string {
	return strings.TrimSpace(os.Getenv(gatewayInternalAuthTokenEnv))
}

// setInternalTokenHeader sets the internal token header when token is non-empty.
// Shared by every chain -> gateway request so the header is built one way only.
func setInternalTokenHeader(req *http.Request, token string) {
	if token != "" {
		req.Header.Set(gatewayInternalTokenHeader, token)
	}
}

// gatewayMaxResponseBytes bounds every KNIRVGATEWAY response body the chain decodes.
const gatewayMaxResponseBytes = 1 << 20

// errGatewayResponseTooLarge is returned when a body exceeds gatewayMaxResponseBytes.
// Its text carries no body bytes.
var errGatewayResponseTooLarge = fmt.Errorf("gateway response exceeds %d bytes", gatewayMaxResponseBytes)

// decodeGatewayJSON reads at most gatewayMaxResponseBytes from body and decodes it into v.
// A body over the limit is an error and v is not touched, so no partial data is returned.
func decodeGatewayJSON(body io.Reader, v any) error {
	data, err := io.ReadAll(io.LimitReader(body, gatewayMaxResponseBytes+1))
	if err != nil {
		return err
	}
	if len(data) > gatewayMaxResponseBytes {
		return errGatewayResponseTooLarge
	}
	return json.NewDecoder(bytes.NewReader(data)).Decode(v)
}

// gatewayDecodeLogInterval is the minimum time between two drop log lines for the same reader.
const gatewayDecodeLogInterval = time.Minute

// gatewayDecodeLogger writes at most one line per reader per gatewayDecodeLogInterval
// when a KNIRVGATEWAY response is dropped. The line names the reader and the drop
// class only: no body bytes, no token, no URL.
type gatewayDecodeLogger struct {
	mu   sync.Mutex
	last map[string]time.Time
	now  func() time.Time
	logf func(format string, args ...any)
}

// gatewayDecodeLog is the process-wide drop logger used by decodeGatewayJSONFor.
var gatewayDecodeLog = &gatewayDecodeLogger{now: time.Now, logf: log.Printf}

func (l *gatewayDecodeLogger) note(reader string, err error) {
	class := "unreadable or undecodable"
	if errors.Is(err, errGatewayResponseTooLarge) {
		class = "over size limit"
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if last, ok := l.last[reader]; ok && now.Sub(last) < gatewayDecodeLogInterval {
		return
	}
	if l.last == nil {
		l.last = make(map[string]time.Time)
	}
	l.last[reader] = now
	l.logf("WARN: KNIRVGATEWAY %s response dropped (%s); the chain reads it as empty", reader, class)
}

// decodeGatewayJSONFor is decodeGatewayJSON plus a rate-limited log line when the
// response is dropped. reader names the call site (for example "GetPeerID").
func decodeGatewayJSONFor(reader string, body io.Reader, v any) error {
	err := decodeGatewayJSON(body, v)
	if err != nil {
		gatewayDecodeLog.note(reader, err)
	}
	return err
}

// gatewayTokenAllowed reports whether the internal token may be sent to
// gatewayURL: https always, plain http only to a loopback host.
func gatewayTokenAllowed(gatewayURL string) bool {
	u, err := url.Parse(gatewayURL)
	if err != nil {
		return false
	}
	switch u.Scheme {
	case "https":
		return true
	case "http":
		return isLoopbackHost(u.Hostname())
	}
	return false
}

// isLoopbackHost reports whether host is localhost or a loopback IP address.
func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// GatewayClient handles DHT operations via KNIRVGATEWAY HTTP.
type GatewayClient struct {
	httpClient *http.Client
	source     string
	chainID    string
	nodeRole   string
	gatewayURL string
	// internalToken is read once at construction from KNIRV_INTERNAL_AUTH_TOKEN
	// (trimmed). Empty means no header is sent.
	internalToken string
	// tokenWithheld is set when a token is configured but the gateway URL is
	// not https or loopback http, so the token is never sent.
	tokenWithheld bool
	tokenWarnOnce sync.Once
	mu            sync.RWMutex
	stopChan      chan struct{}
	closeOnce     sync.Once
}

// NewGatewayClient creates a new GatewayClient and registers with KNIRVGATEWAY.
func NewGatewayClient(chainID string, p2pPort int, clientOnly bool, isBootnode bool, role config.Role, cfg *config.Config) (*GatewayClient, error) {
	gatewayURL := cfg.Consensus.GatewayURL
	if gatewayURL == "" {
		gatewayURL = "http://localhost:8080"
	}

	timeout := 10 * time.Second
	if cfg.Consensus.GatewayTimeout != "" {
		if d, err := time.ParseDuration(cfg.Consensus.GatewayTimeout); err == nil {
			timeout = d
		}
	}

	c := &GatewayClient{
		httpClient: &http.Client{
			Timeout: timeout,
			// Never follow redirects: Go forwards custom headers such as the
			// internal token to a redirect target on another host.
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		source:        "knirvchain",
		chainID:       chainID,
		nodeRole:      role.String(),
		gatewayURL:    gatewayURL,
		internalToken: readGatewayInternalToken(),
		stopChan:      make(chan struct{}),
	}

	if c.internalToken != "" && !gatewayTokenAllowed(gatewayURL) {
		c.internalToken = ""
		c.tokenWithheld = true
		gatewayTokenWithheldWarnOnce.Do(func() {
			log.Printf("WARN: %s withheld: KNIRVGATEWAY URL is not https or loopback http; no internal token is sent to it", gatewayInternalAuthTokenEnv)
		})
	}

	if cfg != nil && cfg.SocketPath != "" {
		if err := c.registerCallback(cfg.SocketPath); err != nil {
			// The gateway is started after the chain, so keep trying in the background.
			fmt.Printf("[%s][%s] KNIRVGATEWAY not reachable yet (%v); retrying P2P callback registration in the background\n", role.String(), chainID, err)
			go c.retryRegisterCallback(cfg.SocketPath, role.String())
		}
	}

	return c, nil
}

// retryRegisterCallback retries registerCallback until it succeeds, the client is
// closed, or callbackRetryWindow passes.
func (c *GatewayClient) retryRegisterCallback(chainSocketPath, role string) {
	deadline := time.NewTimer(callbackRetryWindow)
	defer deadline.Stop()
	tick := time.NewTicker(callbackRetryInterval)
	defer tick.Stop()
	for {
		select {
		case <-c.stopChan:
			return
		case <-deadline.C:
			fmt.Printf("[%s][%s] Warning: Could not register P2P callback with KNIRVGATEWAY within %s\n", role, c.chainID, callbackRetryWindow)
			return
		case <-tick.C:
			if err := c.registerCallback(chainSocketPath); err == nil {
				fmt.Printf("[%s][%s] Registered P2P callback with KNIRVGATEWAY\n", role, c.chainID)
				return
			}
		}
	}
}

// Process-wide WARN guards: each message is logged once per process, not once
// per GatewayClient.
var (
	gatewayTokenUnsetWarnOnce    sync.Once
	gatewayTokenWithheldWarnOnce sync.Once
)

// gatewayRequest builds a request to KNIRVGATEWAY. When an internal token is
// configured it is sent only in the X-KNIRV-Internal-Token header. When it is
// unset no header is sent, and one WARN is logged per process (the token value
// is never logged).
func (c *GatewayClient) gatewayRequest(ctx context.Context, method, rawURL string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, rawURL, body)
	if err != nil {
		return nil, err
	}
	if c.internalToken != "" {
		setInternalTokenHeader(req, c.internalToken)
	} else if !c.tokenWithheld {
		gatewayTokenUnsetWarnOnce.Do(func() {
			log.Printf("WARN: %s is unset; KNIRVCHAIN sends no internal token on KNIRVGATEWAY requests", gatewayInternalAuthTokenEnv)
		})
	}
	return req, nil
}

func (c *GatewayClient) registerCallback(chainSocketPath string) error {
	payload := map[string]string{"socket_path": chainSocketPath}
	data, _ := json.Marshal(payload)
	req, err := c.gatewayRequest(context.Background(), http.MethodPost, c.gatewayURL+"/p2p/register-callback", bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("register-callback returned %d", resp.StatusCode)
	}
	return nil
}

func (c *GatewayClient) gatewayURLWithoutScheme() string {
	if len(c.gatewayURL) > 7 && c.gatewayURL[:7] == "http://" {
		return c.gatewayURL[7:]
	}
	if len(c.gatewayURL) > 8 && c.gatewayURL[:8] == "https://" {
		return c.gatewayURL[8:]
	}
	return c.gatewayURL
}

// CacheResource sends a resource to KNIRVGATEWAY for DHT announcement.
func (c *GatewayClient) CacheResource(ctx context.Context, id, resourceType string) error {
	payload := map[string]interface{}{
		"id":     id,
		"type":   resourceType,
		"source": c.source,
	}

	data, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("failed to marshal payload: %w", err)
	}

	req, err := c.gatewayRequest(ctx, http.MethodPost, c.gatewayURL+"/dht/cache-resource", bytes.NewBuffer(data))
	if err != nil {
		return fmt.Errorf("failed to cache resource: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("failed to cache resource: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("cache resource returned status %d", resp.StatusCode)
	}

	return nil
}

// AnnounceGenericResource implements DiscoveryService (no ctx version).
func (c *GatewayClient) AnnounceGenericResource(id string, resourceType DiscoveryResourceType) error {
	return c.CacheResource(context.Background(), id, string(resourceType))
}

// AnnounceGenericResourceCtx is the context-aware version.
func (c *GatewayClient) AnnounceGenericResourceCtx(ctx context.Context, id string, resourceType DiscoveryResourceType) error {
	return c.CacheResource(ctx, id, string(resourceType))
}

// AnnounceMCPCapability caches an MCP capability for DHT announcement.
func (c *GatewayClient) AnnounceMCPCapability(ctx context.Context, id, mcpType string) error {
	return c.CacheResource(ctx, id, fmt.Sprintf("mcp:%s", mcpType))
}

// AnnounceMintedResource caches a minted resource for DHT announcement.
func (c *GatewayClient) AnnounceMintedResource(ctx context.Context, id string, resourceType DiscoveryResourceType) error {
	return c.CacheResource(ctx, id, string(resourceType))
}

// FindGenericResource implements DiscoveryService (no ctx version).
func (c *GatewayClient) FindGenericResource(id string, resourceType DiscoveryResourceType) ([]peer.AddrInfo, error) {
	return c.findResource(context.Background(), id, string(resourceType))
}

// FindResource implements DiscoveryService (ctx version).
func (c *GatewayClient) FindResource(ctx context.Context, id string, resourceType DiscoveryResourceType) ([]peer.AddrInfo, error) {
	return c.findResource(ctx, id, string(resourceType))
}

func (c *GatewayClient) findResource(ctx context.Context, id string, resourceType string) ([]peer.AddrInfo, error) {
	rawURL := fmt.Sprintf(c.gatewayURL+"/dht/find?id=%s&type=%s", id, resourceType)

	req, err := c.gatewayRequest(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("DHT find failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("dht find returned %d", resp.StatusCode)
	}

	var peers []peer.AddrInfo
	if err := decodeGatewayJSONFor("FindResource", resp.Body, &peers); err != nil {
		return nil, err
	}

	return peers, nil
}

// FindMCPCapabilityProviders finds MCP capability providers.
func (c *GatewayClient) FindMCPCapabilityProviders(ctx context.Context, id string, mcpTypeString string) ([]peer.AddrInfo, error) {
	return c.findResource(ctx, id, fmt.Sprintf("mcp:%s", mcpTypeString))
}

// GetPeerID returns KNIRVGATEWAY's peer ID (which acts as our P2P identity).
func (c *GatewayClient) GetPeerID() string {
	req, err := c.gatewayRequest(context.Background(), http.MethodGet, c.gatewayURL+"/p2p/peer-id", nil)
	if err != nil {
		return ""
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}

	var result struct {
		PeerID string `json:"peer_id"`
	}
	if err := decodeGatewayJSONFor("GetPeerID", resp.Body, &result); err != nil {
		return ""
	}
	return result.PeerID
}

// GetSelfMultiaddrs returns KNIRVGATEWAY's multiaddresses.
func (c *GatewayClient) GetSelfMultiaddrs() []string {
	req, err := c.gatewayRequest(context.Background(), http.MethodGet, c.gatewayURL+"/p2p/self-addrs", nil)
	if err != nil {
		return nil
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}

	var result struct {
		Addrs []string `json:"addrs"`
	}
	if err := decodeGatewayJSONFor("GetSelfMultiaddrs", resp.Body, &result); err != nil {
		return nil
	}
	return result.Addrs
}

// GetGatewaySocket returns the socket path if configured.
func (c *GatewayClient) GetGatewaySocket() string {
	return ""
}

// IsRecentlyRegistered returns false — peer tracking is handled by KNIRVGATEWAY.
func (c *GatewayClient) IsRecentlyRegistered(_ string) bool {
	return false
}

// ConnectToPeer is a no-op — connections are managed by KNIRVGATEWAY.
func (c *GatewayClient) ConnectToPeer(_ peer.AddrInfo, _ context.Context) error {
	return nil
}

// Run is a no-op — KNIRVGATEWAY manages the P2P lifecycle.
func (c *GatewayClient) Run(_ time.Duration) {}

// Close signals the gateway client to stop.
func (c *GatewayClient) Close() {
	c.closeOnce.Do(func() {
		close(c.stopChan)
	})
}
