package config

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"

	"github.com/joho/godotenv"
)

type Config struct {
	// Gateway configuration
	Port       int
	SocketPath string
	ChainID    string
	PublicHost string

	// CORSAllowedOrigins is the exact-match browser origin allowlist for the
	// gateway. Empty means no cross-origin credentialed access.
	CORSAllowedOrigins []string `mapstructure:"cors_allowed_origins"`

	// DHT/P2P configuration
	DisableDHT       bool
	DHTPort          int
	BootstrapPeers   []string
	InternalAPIKey   string
	RenderGatewayAPI string

	// Node.js Services configuration
	NodeJSServicesEnabled   bool
	NodeJSServicesAutoStart bool

	// Payment Gateway
	PaymentGatewayEnabled bool
	PaymentGatewayPort    int
	// DemoEnabled permits explicitly non-production catalogs, faucets, and
	// in-memory economics. Production accounting is owned by KNIRVORACLE.
	DemoEnabled bool

	// Tunnel Registry
	TunnelRegistryEnabled     bool
	TunnelRegistryHTTPPort    int
	TunnelRegistryControlPort int
	TunnelRegistryRelayPort   int
	TunnelRegistrySTUNPort    int

	// GatewayLeaseAdmission switches relay lease admission on (T-232 W4,
	// KNIRV_GATEWAY_LEASE_ADMISSION). Default false: a relay message carrying a
	// leaseId is refused. Set it true only once the Oracle lease check (O-L1) is
	// live. The prefix, action and live-check URL are optional; the live check
	// authenticates with InternalAuthToken (KNIRV_INTERNAL_AUTH_TOKEN).
	GatewayLeaseAdmission      bool
	GatewayLeaseResourcePrefix string
	GatewayLeaseAction         string
	GatewayLeaseCheckURL       string

	// CloudflaredTokenFile is the absolute path to a file that holds the
	// cloudflared tunnel token (TUNNEL_TOKEN_FILE). Empty = unset.
	CloudflaredTokenFile string

	// Operator Registry
	OperatorRegistryEnabled bool
	OperatorRegistryPort    int

	// Explorer UI
	WebGUIEnabled bool
	WebGUIPort    int

	// Session configuration
	SessionSecret string

	// Browser auto-open configuration
	AutoOpenBrowser bool

	// KNIRV-ORACLE configuration — all oracle traffic flows through the gateway
	// via a Unix socket.  The independent TCP port (historically 1317) is removed;
	// the oracle is only reachable through the gateway's reverse-proxy layer.
	OracleSocketPath string // Unix socket path for KNIRVORACLE (required)

	// EnrollSocketPath is the Unix socket of the DEC-2 boot-node enrollment server
	// (KNIRVSERVER). When set, the gateway proxies POST /enroll/{step} to it; the
	// enrollment protocol authenticates every step itself (signed challenge and root
	// approval). When empty, no enrollment route is registered.
	EnrollSocketPath string

	// KnirvProofSocketPath is the Unix socket of KNIRVSERVER's native proof API
	// (/api/v1/knirv/*). The gateway is the only public door to it. When empty,
	// those paths are answered 404 and never reach the backend.
	KnirvProofSocketPath string

	// CortexSocketPath is the Unix socket of the Cortex service (release feed).
	// Only the exact release-feed paths are proxied there. When empty, those
	// paths are answered 404 and never reach the proof socket.
	CortexSocketPath string

	// GitSocketPath is the Unix socket of KNIRVSERVER's proof ledger (/git/*).
	// The gateway does not proxy /git/* publicly (it is internal only), so this
	// path is carried for the launcher's wiring but never routed by the gateway.
	GitSocketPath string

	// KnirvServerAppSocketPath is KNIRVSERVER's internal Unix socket for its full
	// HTTP router (the web app, /api/v1/system/*, /api/dve/, /tunnel, /ws, ...).
	// The gateway forwards those public paths here. When empty, they are not routed
	// through the gateway (/api/dve/ and the system routes fall back to
	// KNIRV_SERVER_BASE_URL).
	KnirvServerAppSocketPath string

	// OracleGatewayURL overrides the default oracle gateway URL derived
	// from NetworkMode. When set (e.g. ORACLE_GATEWAY_URL), it takes
	// precedence over the production/testnet hardcoded defaults so
	// operators can point at a staging mainnet gateway before
	// gateway.knirv.com DNS exists.
	OracleGatewayURL string

	// TURN Server configuration
	TurnServerEnabled      bool
	TurnServerUDPPort      int
	TurnServerTCPPort      int
	TurnServerAuthSecret   string
	TurnServerRealm        string
	TurnServerMinerAddress string
	// TurnPublicHost is the hostname (no scheme, port or path) that TURN
	// credential responses put in their urls. Empty falls back to the caller's
	// Host header.
	TurnPublicHost string

	// Chain P2P proxy configuration (KNIRVGATEWAY manages P2P on behalf of KNIRVCHAIN)
	ChainNodeRole         string // e.g. "Client", "Root", "Bootnode"
	ChainP2PPort          int    // libp2p listening port
	ChainClientOnly       bool   // skip self-announce / mDNS
	ChainIsBootnode       bool
	ChainBootnodeRegistry string // e.g. "https://registry.knirv.com"
	ChainCallbackSocket   string // unix socket path for KNIRVCHAIN P2P callbacks

	// Socket paths for internal service reverse proxies
	BackendSocketPath string // /var/lib/knirvserver/sockets/backend.sock
	MonitorSocketPath string // /var/lib/knirvserver/sockets/monitor.sock
	ServerBaseURL     string // wrapper-owned native APIs, normally http://127.0.0.1:8090
	ChainSocketPath   string // /var/lib/knirvserver/sockets/chain.sock
	GraphSocketPath   string // /var/lib/knirvserver/sockets/graph.sock
	XionRPCURL        string // local xiond CometBFT RPC
	XionRESTURL       string // local xiond Cosmos REST API
	IPFSAPIURL        string // local Kubo RPC API
	IPFSGatewayURL    string // local Kubo content gateway

	// InternalAuthToken is the shared service-to-service token KNIRVCHAIN
	// expects on X-KNIRV-Internal-Token for its internal-only mint endpoints
	// (chain_refactor.md §3.2/§4 Phase 2). The gateway attaches it on the
	// caller's behalf for the event-bundle mint proxy so CLI clients never
	// need to hold this secret themselves.
	InternalAuthToken string

	// Shell daemon socket path
	ShellSocketPath string // /var/lib/knirvserver/sockets/shell.sock

	// Agent per-DVE socket directory and concurrency limit
	AgentSocketDir     string // /var/lib/knirvserver/sockets/ (agent-{dveId}.sock lives here)
	AgentMaxConcurrent int    // max concurrent agent processes (default 32)

	// ModelsSocketPath for headless CLI mode
	ModelsSocketPath string // /var/run/knirvmodels.sock

	// AgentControlSocketPath is the Unix socket for the AgentControlServer.
	// All traffic routes through the gateway, never directly to this socket.
	AgentControlSocketPath string // /var/lib/knirvserver/sockets/agent-control.sock

	// KNIRVARENA socket path (in-process static bundle server)
	ArenaSocketPath string // /var/lib/knirvserver/sockets/arena.sock

	// KNIRVBASE callback support
	BaseCallbackSocket string `envconfig:"BASE_CALLBACK_SOCKET"`
	BaseNetworkID      string `envconfig:"BASE_NETWORK_ID"`
	BaseNetworkSecret  string `envconfig:"BASE_NETWORK_SECRET"`

	// Cloudflare tunnel node identity
	// NetworkMode is one of production, testnet, development, or enterprise.
	// Derived from KNIRV_NETWORK_MODE env var; falls back to KNIRV_TESTNET detection.
	NetworkMode string // KNIRV_NETWORK_MODE / KNIRV_TESTNET
	// PublicURL is the authoritative external HTTPS origin selected by the
	// KNIRVSERVER wrapper and shared with cloudflared.
	PublicURL string // KNIRV_PUBLIC_URL
	// EnterpriseMode and UserIDTag select the Enterprise subscription hostname.
	EnterpriseMode bool   // KNIRV_ENTERPRISE
	UserIDTag      string // KNIRV_USER_ID_TAG
	// NodeRegistrationID is this bootnode's registration ID (from D1 or env).
	// It remains part of node/DHT identity; public DNS now uses deployment class.
	NodeRegistrationID string // KNIRV_NODE_REGISTRATION_ID
	// CloudflareD1DatabaseID enables auto-lookup of NodeRegistrationID from D1
	// when KNIRV_NODE_REGISTRATION_ID is not set explicitly.
	CloudflareD1DatabaseID string // CLOUDFLARE_D1_DATABASE_ID

	// CLIProxyAPIBaseURL is the private upstream for CLI model-proxy traffic.
	// CLIProxyAPI holds the real upstream OAuth account pool; the gateway
	// enforces per-DVECreation policy before forwarding. Leave empty to
	// disable the model-proxy gate.
	CLIProxyAPIBaseURL string // e.g. http://localhost:4000

	// Omnichannel messaging bridge (Phase 4 — product_packaging_alignment.md).
	// Additive infra owned by KNIRVGATEWAY: a hand-rolled Matrix appservice
	// (mautrix-go + whatsmeow) fronting a self-hosted, non-federating Tuwunel
	// homeserver subprocess. Disabled by default — new, optional
	// infrastructure, not a dependency of the rest of the gateway.
	BridgeEnabled              bool   // BRIDGE_ENABLED
	BridgeDataDir              string // BRIDGE_DATA_DIR
	BridgeHomeserverBinaryPath string // BRIDGE_HOMESERVER_BINARY_PATH — overrides the embedded Tuwunel binary
	BridgeHomeserverDomain     string // BRIDGE_HOMESERVER_DOMAIN — Matrix server_name; defaults to the resolved public host
}

func Load() (*Config, error) {
	// Try to load .env files (don't error if they don't exist)
	_ = godotenv.Load(".env.production")
	_ = godotenv.Load(".env.testnet")
	_ = godotenv.Load(".env")

	networkMode := resolveNetworkMode()
	defaultChainID := defaultChainIDForMode(networkMode)
	cfg := &Config{
		Port:                       getEnvInt("PORT", 8080),
		SocketPath:                 getEnv("SOCKET_PATH", ""),
		ChainID:                    CanonicalChainID(getEnv("KNIRV_CHAIN_ID", defaultChainID)),
		PublicHost:                 getEnv("PUBLIC_HOST", "localhost"),
		DisableDHT:                 getEnvBool("DISABLE_DHT", false),
		DHTPort:                    getEnvInt("DHT_PORT", 0), // 0 means auto-select
		BootstrapPeers:             getEnvArray("KNIRV_BOOTSTRAP_PEERS", []string{}),
		InternalAPIKey:             getEnv("INTERNAL_API_KEY", ""),
		RenderGatewayAPI:           getEnv("RENDER_GATEWAY_INTERNAL_API", ""),
		NodeJSServicesEnabled:      getEnvBool("NODEJS_SERVICES_ENABLED", true),
		NodeJSServicesAutoStart:    getEnvBool("NODEJS_SERVICES_AUTOSTART", true),
		PaymentGatewayEnabled:      getEnvBool("PAYMENT_GATEWAY_ENABLED", true),
		PaymentGatewayPort:         getEnvInt("PAYMENT_GATEWAY_PORT", 3001),
		DemoEnabled:                getEnvBool("KNIRV_ENABLE_DEMO", false),
		TunnelRegistryEnabled:      getEnvBool("TUNNEL_REGISTRY_ENABLED", true),
		TunnelRegistryHTTPPort:     getEnvInt("TUNNEL_REGISTRY_HTTP_PORT", 3002),
		TunnelRegistryControlPort:  getEnvInt("TUNNEL_REGISTRY_CONTROL_PORT", 13003),
		TunnelRegistryRelayPort:    getEnvInt("TUNNEL_REGISTRY_PUBLIC_RELAY_PORT", 13004),
		TunnelRegistrySTUNPort:     getEnvInt("TUNNEL_REGISTRY_STUN_PORT", 13005),
		GatewayLeaseAdmission:      getEnvBool("KNIRV_GATEWAY_LEASE_ADMISSION", false),
		GatewayLeaseResourcePrefix: getEnv("KNIRV_GATEWAY_LEASE_RESOURCE_PREFIX", ""),
		GatewayLeaseAction:         getEnv("KNIRV_GATEWAY_LEASE_ACTION", ""),
		GatewayLeaseCheckURL:       getEnv("KNIRV_GATEWAY_LEASE_CHECK_URL", ""),
		CloudflaredTokenFile:       getEnv("TUNNEL_TOKEN_FILE", ""),
		OperatorRegistryEnabled:    getEnvBool("OPERATOR_REGISTRY_ENABLED", false), // Disabled by default
		OperatorRegistryPort:       getEnvInt("OPERATOR_REGISTRY_PORT", 3006),
		WebGUIEnabled:              getEnvBool("WEBGUI_ENABLED", true),
		WebGUIPort:                 getEnvInt("WEBGUI_PORT", 3007),
		SessionSecret:              getEnv("SESSION_SECRET", ""),
		AutoOpenBrowser:            getEnvBool("AUTO_OPEN_BROWSER", true),
		OracleSocketPath:           getEnv("ORACLE_SOCKET_PATH", ""),
		EnrollSocketPath:           getEnv("ENROLL_SOCKET_PATH", ""),
		KnirvProofSocketPath:       getEnv("KNIRVPROOF_SOCKET_PATH", ""),
		CortexSocketPath:           getEnv("KNIRVCORTEX_SOCKET_PATH", ""),
		GitSocketPath:              getEnv("GIT_SOCKET_PATH", ""),
		KnirvServerAppSocketPath:   getEnv("KNIRVSERVER_APP_SOCKET_PATH", ""),
		OracleGatewayURL:           getEnv("ORACLE_GATEWAY_URL", ""),
		CORSAllowedOrigins:         getEnvArray("KNIRV_GATEWAY_CORS_ORIGINS", []string{}),
		TurnServerEnabled:          getEnvBool("TURN_SERVER_ENABLED", true),
		TurnServerUDPPort:          getEnvInt("TURN_SERVER_UDP_PORT", 3478),
		TurnServerTCPPort:          getEnvInt("TURN_SERVER_TCP_PORT", 3479),
		TurnServerAuthSecret:       getEnv("TURN_SERVER_AUTH_SECRET", ""),
		TurnServerRealm:            getEnv("TURN_SERVER_REALM", "knirvgateway.local"),
		TurnServerMinerAddress:     getEnv("TURN_SERVER_MINER_ADDRESS", "GATEWAY_MINER"),
		TurnPublicHost:             strings.TrimSpace(getEnv("TURN_PUBLIC_HOST", "")),
		// CHAIN_NODE_ROLE is rendered by the node role resolver
		// (noderole.ChildEnv from noderole.Resolve); this is the compatibility
		// reader, not a role decision site.
		ChainNodeRole:              getEnv("CHAIN_NODE_ROLE", "Client"),
		ChainP2PPort:               getEnvInt("CHAIN_P2P_PORT", 4001),
		ChainClientOnly:            getEnvBool("CHAIN_CLIENT_ONLY", true),
		ChainIsBootnode:            getEnvBool("CHAIN_IS_BOOTNODE", false),
		ChainBootnodeRegistry:      getEnv("CHAIN_BOOTNODE_REGISTRY", "https://registry.knirv.com"),
		ChainCallbackSocket:        getEnv("CHAIN_CALLBACK_SOCKET", ""),
		BackendSocketPath:          getEnv("BACKEND_SOCKET_PATH", ""),
		MonitorSocketPath:          getEnv("MONITOR_SOCKET_PATH", ""),
		ServerBaseURL:              getEnv("KNIRV_SERVER_BASE_URL", "http://127.0.0.1:8090"),
		ChainSocketPath:            getEnv("CHAIN_SOCKET_PATH", ""),
		InternalAuthToken:          strings.TrimSpace(getEnv("KNIRV_INTERNAL_AUTH_TOKEN", "")),
		GraphSocketPath:            getEnv("GRAPH_SOCKET_PATH", ""),
		XionRPCURL:                 getEnv("XION_RPC_URL", "http://127.0.0.1:26657"),
		XionRESTURL:                getEnv("XION_REST_URL", "http://127.0.0.1:1317"),
		IPFSAPIURL:                 getEnv("IPFS_API_URL", "http://127.0.0.1:5001"),
		IPFSGatewayURL:             getEnv("IPFS_GATEWAY_URL", "http://127.0.0.1:8081"),
		ShellSocketPath:            getEnv("SHELL_SOCKET_PATH", ""),
		AgentSocketDir:             getEnv("AGENT_SOCKET_DIR", ""),
		AgentMaxConcurrent:         getEnvInt("AGENT_MAX_CONCURRENT", 32),
		ModelsSocketPath:           getEnv("KNIRV_MODELS_SOCKET_PATH", "/var/run/knirvmodels.sock"),
		AgentControlSocketPath:     getEnv("AGENT_CONTROL_SOCKET_PATH", ""),
		ArenaSocketPath:            getEnv("ARENA_SOCKET_PATH", ""),
		BaseCallbackSocket:         getEnv("BASE_CALLBACK_SOCKET", ""),
		BaseNetworkID:              getEnv("BASE_NETWORK_ID", ""),
		BaseNetworkSecret:          getEnv("BASE_NETWORK_SECRET", ""),
		NetworkMode:                networkMode,
		PublicURL:                  getEnv("KNIRV_PUBLIC_URL", ""),
		EnterpriseMode:             getEnvBool("KNIRV_ENTERPRISE", false),
		UserIDTag:                  getEnv("KNIRV_USER_ID_TAG", ""),
		NodeRegistrationID:         getEnv("KNIRV_NODE_REGISTRATION_ID", ""),
		CloudflareD1DatabaseID:     getEnv("CLOUDFLARE_D1_DATABASE_ID", ""),
		CLIProxyAPIBaseURL:         getEnv("CLIPROXY_API_BASE_URL", ""),
		BridgeEnabled:              getEnvBool("BRIDGE_ENABLED", false),
		BridgeDataDir:              getEnv("BRIDGE_DATA_DIR", "/var/lib/knirvserver/knirvgateway/bridge"),
		BridgeHomeserverBinaryPath: getEnv("BRIDGE_HOMESERVER_BINARY_PATH", ""),
		BridgeHomeserverDomain:     getEnv("BRIDGE_HOMESERVER_DOMAIN", ""),
	}

	if err := applyChainRoleClientOnly(cfg); err != nil {
		return nil, err
	}

	production := strings.EqualFold(networkMode, "production") || strings.EqualFold(networkMode, "prod") || strings.EqualFold(networkMode, "mainnet")
	if cfg.SessionSecret == "" {
		if production {
			return nil, fmt.Errorf("SESSION_SECRET is required in production")
		}
		cfg.SessionSecret = generateSessionSecret()
	}
	if cfg.TurnServerEnabled && cfg.TurnServerAuthSecret == "" {
		if production {
			return nil, fmt.Errorf("TURN_SERVER_AUTH_SECRET is required when TURN is enabled in production")
		}
		cfg.TurnServerAuthSecret = generateSessionSecret()
	}
	if err := validateTurnPublicHost(cfg.TurnPublicHost); err != nil {
		return nil, err
	}
	return cfg, nil
}

// validateTurnPublicHost accepts an empty value or a bare hostname or IPv4
// address made only of ASCII letters, digits, '.' and '-'. Anything else is
// refused (an allowlist, not a denylist), because the credential route writes
// the value into turn: urls and a stray ',', '/', ':' or space would corrupt them.
func validateTurnPublicHost(host string) error {
	if host == "" {
		return nil
	}
	for i := 0; i < len(host); i++ {
		c := host[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '.', c == '-':
		default:
			return fmt.Errorf("TURN_PUBLIC_HOST must be a bare hostname or IPv4 address using only letters, digits, '.' and '-' (got %q at byte %d)", c, i)
		}
	}
	return nil
}

func getEnv(key, defaultValue string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return defaultValue
}

func getEnvInt(key string, defaultValue int) int {
	if value := os.Getenv(key); value != "" {
		if intValue, err := strconv.Atoi(value); err == nil {
			return intValue
		}
	}
	return defaultValue
}

func getEnvBool(key string, defaultValue bool) bool {
	if value := os.Getenv(key); value != "" {
		return value == "true" || value == "1" || value == "yes"
	}
	return defaultValue
}

// resolveNetworkMode returns the explicit deployment class, or a legacy
// production/testnet fallback when KNIRV_NETWORK_MODE is absent.
// Explicit KNIRV_NETWORK_MODE takes priority; otherwise KNIRV_TESTNET=true
// (propagated from KNIRVSERVER's --testnet flag) maps to "testnet".
// Default is "production" so misconfigured nodes do not accidentally create
// testnet tunnels.
func resolveNetworkMode() string {
	if mode := os.Getenv("KNIRV_NETWORK_MODE"); mode != "" {
		return foldKnownNetworkMode(mode)
	}
	if getEnvBool("KNIRV_TESTNET", false) {
		return "testnet"
	}
	return "production"
}

// foldKnownNetworkMode lower-cases and trims an explicit KNIRV_NETWORK_MODE
// that names one of the four deployment classes, matching KNIRVORACLE's mode
// rule. Any other value is returned verbatim, as before.
func foldKnownNetworkMode(raw string) string {
	folded := strings.ToLower(strings.TrimSpace(raw))
	switch folded {
	case "production", "testnet", "development", "enterprise":
		return folded
	}
	return raw
}

// Canonical chain IDs. ChainIDMainnet is the production default; ChainIDTestnet
// is the canonical testnet ID shared with KNIRVCHAIN, KNIRVSERVER and the SDK.
const (
	ChainIDMainnet = "knirv-mainnet"
	ChainIDTestnet = "knirv-testnet-1"
	// chainIDLegacyDefault is the pre-InitOps7b production default. It is kept
	// only so non-production, non-testnet modes keep their existing value.
	chainIDLegacyDefault = "knirv-1"
)

// chainIDAliases records alternate spellings of the testnet chain ID. They
// are recorded, never deleted: an explicit KNIRV_CHAIN_ID equal to an alias is
// rewritten to the canonical ID by CanonicalChainID.
var chainIDAliases = map[string]string{
	"knirv-server-testnet": ChainIDTestnet,
	"testnet":              ChainIDTestnet,
}

// CanonicalChainID maps a recorded alias to its canonical chain ID. Any other
// value (including the production IDs) is returned unchanged.
func CanonicalChainID(id string) string {
	if canonical, ok := chainIDAliases[strings.TrimSpace(id)]; ok {
		return canonical
	}
	return id
}

// defaultChainIDForMode returns the chain ID used when KNIRV_CHAIN_ID is unset.
// Testnet gets the testnet ID; production (the resolved default when no mode
// is set) gets the production ID. Other explicit modes keep the legacy value.
func defaultChainIDForMode(networkMode string) string {
	switch {
	case strings.EqualFold(networkMode, "testnet"):
		return ChainIDTestnet
	case strings.EqualFold(networkMode, "production"),
		strings.EqualFold(networkMode, "prod"),
		strings.EqualFold(networkMode, "mainnet"):
		return ChainIDMainnet
	default:
		return chainIDLegacyDefault
	}
}

// applyChainRoleClientOnly enforces that a Root node is never ClientOnly.
//
//   - CHAIN_CLIENT_ONLY unset: the default follows the role (Root => false,
//     every other role => true).
//   - CHAIN_CLIENT_ONLY explicitly true with CHAIN_NODE_ROLE=Root: refused at
//     load. A Root that skips self-announce and mDNS is a contradictory config,
//     so the gateway fails loudly instead of silently overriding it.
//   - CHAIN_CLIENT_ONLY explicitly false with Root: accepted.
func applyChainRoleClientOnly(cfg *Config) error {
	isRoot := strings.EqualFold(strings.TrimSpace(cfg.ChainNodeRole), "root")
	raw := os.Getenv("CHAIN_CLIENT_ONLY")
	if raw == "" {
		cfg.ChainClientOnly = !isRoot
		return nil
	}
	clientOnly, err := parseChainClientOnly(raw)
	if err != nil {
		return err
	}
	if isRoot && clientOnly {
		return fmt.Errorf("CHAIN_NODE_ROLE=Root cannot be combined with CHAIN_CLIENT_ONLY=true: unset CHAIN_CLIENT_ONLY or set it to false")
	}
	cfg.ChainClientOnly = clientOnly
	return nil
}

// parseChainClientOnly parses CHAIN_CLIENT_ONLY case-insensitively and ignores
// surrounding spaces. Any other value is refused at load, so a spelling such
// as TRUE or True cannot slip past the Root refusal as false. Other boolean
// env vars keep the strict getEnvBool parsing.
func parseChainClientOnly(raw string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "true", "1", "yes", "on":
		return true, nil
	case "false", "0", "no", "off":
		return false, nil
	}
	return false, fmt.Errorf("CHAIN_CLIENT_ONLY=%q is not a recognised boolean: use true/false, 1/0, yes/no or on/off", raw)
}

func getEnvArray(key string, defaultValue []string) []string {
	if value := os.Getenv(key); value != "" {
		parts := strings.Split(value, ",")
		result := make([]string, 0, len(parts))
		for _, part := range parts {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				result = append(result, trimmed)
			}
		}
		return result
	}
	return defaultValue
}

func generateSessionSecret() string {
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		panic(fmt.Sprintf("generate runtime secret: %v", err))
	}
	return base64.RawURLEncoding.EncodeToString(secret)
}

// OpenBrowser opens the specified URL in the default browser
func OpenBrowser(url string) error {
	var cmd *exec.Cmd

	switch runtime.GOOS {
	case "linux":
		if os.Getenv("DISPLAY") != "" {
			// Try xdg-open first (most common)
			if _, err := exec.LookPath("xdg-open"); err == nil {
				cmd = exec.Command("xdg-open", url)
			} else if _, err := exec.LookPath("sensible-browser"); err == nil {
				cmd = exec.Command("sensible-browser", url)
			} else if _, err := exec.LookPath("gnome-open"); err == nil {
				cmd = exec.Command("gnome-open", url)
			} else if _, err := exec.LookPath("kde-open"); err == nil {
				cmd = exec.Command("kde-open", url)
			} else {
				return fmt.Errorf("could not find a browser to open URL")
			}
		} else {
			return fmt.Errorf("no display detected for opening browser")
		}
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	case "darwin":
		cmd = exec.Command("open", url)
	default:
		return fmt.Errorf("unsupported platform for opening browser")
	}

	return cmd.Start()
}
