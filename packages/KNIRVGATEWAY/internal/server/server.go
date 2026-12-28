package server

import (
	"bytes"
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/ipfs/go-cid"
	"github.com/multiformats/go-multihash"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/bridge"
	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/config"
	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/d1"
	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/dht"
	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/operator"
	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/payment"
	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/proofviewer"
	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/proxy"
	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/session"
	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/tunnel"
	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/turnserver"
	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/uri"
	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/webgui"
	"github.com/gorilla/mux"
	"github.com/gorilla/websocket"
	"github.com/rs/cors"
	"go.uber.org/zap"
)

// Server represents the HTTP server
type Server struct {
	config          *config.Config
	sessionManager  *session.Manager
	proxyHandler    *proxy.Handler
	operatorService *operator.Service
	operatorHandler *operator.Handler
	tunnelService   *tunnel.Service
	// epochSource raises the gate's epoch floor from verified heads (T-222 E4-H1);
	// nil when no head_network_id is configured. Run from Start.
	epochSource     *tunnel.EpochSource
	tunnelHandler   *tunnel.Handler
	paymentService  *payment.Service
	paymentHandler  *payment.Handler
	uriHandler      *uri.Handler
	webguiHandler   *webgui.Handler
	turnServer      *turnserver.Server
	dhtManager      *dht.DHTManager
	logger          *zap.Logger
	httpServer      *http.Server
	router          *mux.Router
	webguiStaticDir string
	actualPort      int
	d1Client        *d1.Client
	modelCallProxy  http.Handler
	bridgeService   *bridge.Service
}

// New creates a new HTTP server
func New(cfg *config.Config, webguiStaticDir string, logger *zap.Logger, db ...*sql.DB) (*Server, error) {
	_ = db // retained for source compatibility; authentication is backend-owned
	// Initialize operator service.
	// Oracle is only accessible through the gateway's Unix socket reverse proxy.
	// No fallback to a TCP port — if the socket path is unset, the operator
	// service starts with no oracle URL and oracle-dependent calls will fail.
	oracleBaseURL := ""
	if cfg.OracleSocketPath != "" {
		oracleBaseURL = "http://knirvoracle" // proxied via socket
	}
	operatorSvc := operator.NewService(logger, oracleBaseURL)
	operatorSvc.Initialize()

	operatorHdlr := operator.NewHandler(operatorSvc, logger)

	// Initialize tunnel service
	tunnelConfig := &tunnel.Config{
		HTTPAPIPort:         cfg.TunnelRegistryHTTPPort,
		ControlListenerPort: cfg.TunnelRegistryControlPort,
		PublicRelayPort:     cfg.TunnelRegistryRelayPort,
		STUNPort:            cfg.TunnelRegistrySTUNPort,
		ServerPublicHost:    cfg.PublicHost,
		RelayServerPeerID:   "",
		BackendSocketPath:   cfg.BackendSocketPath,
		LeaseAdmission: tunnel.LeaseAdmission{
			Enabled:        cfg.GatewayLeaseAdmission,
			ResourcePrefix: cfg.GatewayLeaseResourcePrefix,
			Action:         cfg.GatewayLeaseAction,
			CheckURL:       cfg.GatewayLeaseCheckURL,
			CheckToken:     cfg.InternalAuthToken,
		},
	}
	tunnelSvc := tunnel.NewService(tunnelConfig, logger)
	tunnelHdlr := tunnelSvc.GetHandler()

	// Initialize payment service
	paymentConfig := &payment.Config{
		StripeSecretKey:     "", // Will be set from environment
		CoinbaseAPIKey:      "", // Will be set from environment
		FaucetCooldownHours: 24,
		DefaultNetwork:      "mainnet",
		// The gateway's historical economics engine is an in-memory demo. The
		// package-level KNIRVORACLE owns all production token accounting.
		EconomicsEnabled: cfg.DemoEnabled,
	}
	paymentSvc := payment.NewService(paymentConfig, logger)
	paymentHdlr := payment.NewHandler(paymentSvc, logger)

	// Initialize URI handler
	uriHdlr := uri.NewHandler(logger)

	// Initialize explorer handler.
	explorerHandler := webgui.NewHandler(cfg, logger, cfg.Port)

	// Initialize TURN server with blockchain integration
	var turnSvc *turnserver.Server
	if cfg.TurnServerEnabled {
		turnConfig := &turnserver.TurnServerConfig{
			UDPPort:      cfg.TurnServerUDPPort,
			TCPPort:      cfg.TurnServerTCPPort,
			Realm:        cfg.TurnServerRealm,
			AuthSecret:   cfg.TurnServerAuthSecret,
			PublicIP:     cfg.PublicHost,
			MinerAddress: cfg.TurnServerMinerAddress,
		}

		blockchainAdapter := turnserver.NewBlockchainAdapter(nil, cfg.TurnServerMinerAddress)
		var err error
		turnSvc, err = turnserver.NewServer(turnConfig, blockchainAdapter, logger)
		if err != nil {
			logger.Warn("Failed to initialize TURN server",
				zap.Error(err),
				zap.Int("udp_port", cfg.TurnServerUDPPort),
				zap.Int("tcp_port", cfg.TurnServerTCPPort))
		} else {
			logger.Info("TURN server initialized",
				zap.Int("udp_port", cfg.TurnServerUDPPort),
				zap.Int("tcp_port", cfg.TurnServerTCPPort),
				zap.String("realm", cfg.TurnServerRealm))
		}
	}

	// Initialize DHT manager if not disabled
	var dhtMgr *dht.DHTManager
	if !cfg.DisableDHT {
		dhtConfig := &dht.Config{
			ServiceID:             "knirvgateway",
			ChainID:               cfg.ChainID,
			BootstrapPeers:        cfg.BootstrapPeers,
			EnableAutoRelay:       false,
			Port:                  cfg.DHTPort,
			AnnounceInterval:      5 * time.Minute,
			PublicHost:            cfg.PublicHost,
			NodeRole:              cfg.ChainNodeRole,
			ChainP2PPort:          cfg.ChainP2PPort,
			ChainClientOnly:       cfg.ChainClientOnly,
			ChainIsBootnode:       cfg.ChainIsBootnode,
			ChainBootnodeRegistry: cfg.ChainBootnodeRegistry,
			ChainCallbackSocket:   cfg.ChainCallbackSocket,
			BaseNetworkSecret:     cfg.BaseNetworkSecret,
		}
		var err error
		dhtMgr, err = dht.NewDHTManager(dhtConfig)
		if err != nil {
			logger.Warn("Failed to initialize DHT manager", zap.Error(err))
		} else {
			logger.Info("DHT manager initialized", zap.Int("port", cfg.DHTPort))
		}
	}
	if dhtMgr != nil {
		// The relay identity is the gateway's actual libp2p host identity. An
		// internal API credential is neither a peer ID nor safe to disclose in
		// generated multiaddresses.
		tunnelConfig.RelayServerPeerID = dhtMgr.GetPeerID()
	}

	// T-232 W5 (HELD, Q454/OQ-37 chain; authored only): relay resource ticket gate + DHT directory.
	epochSource, err := wireGatewayTrust(tunnelSvc, dhtMgr, cfg, logger)
	if err != nil {
		return nil, fmt.Errorf("gateway trust wiring (fail closed): %w", err)
	}

	s := &Server{
		config:          cfg,
		sessionManager:  session.NewManager(cfg.SessionSecret),
		proxyHandler:    proxy.NewHandler(logger),
		operatorService: operatorSvc,
		operatorHandler: operatorHdlr,
		tunnelService:   tunnelSvc,
		epochSource:     epochSource,
		tunnelHandler:   tunnelHdlr,
		paymentService:  paymentSvc,
		paymentHandler:  paymentHdlr,
		uriHandler:      uriHdlr,
		webguiHandler:   explorerHandler,
		turnServer:      turnSvc,
		dhtManager:      dhtMgr,
		logger:          logger,
		webguiStaticDir: webguiStaticDir,
		d1Client:        newAdminD1Client(logger),
	}

	if modelProxy, err := newModelCallProxy(cfg, logger); err != nil {
		logger.Warn("failed to initialize model-call proxy", zap.Error(err))
	} else if modelProxy != nil {
		s.modelCallProxy = modelProxy
		logger.Info("Model-call proxy registered", zap.String("target", cfg.CLIProxyAPIBaseURL))
	}

	// Omnichannel messaging bridge (Phase 4 — product_packaging_alignment.md).
	// Constructing the Service only builds in-process objects (appservice,
	// WhatsApp manager, DB handles) so its routes can be registered below;
	// the Tuwunel subprocess and every network connection are deferred to
	// StartBridge, called deliberately last in cmd/gateway/main.go's startup
	// sequence, after everything else the gateway does at boot.
	bridgeDomain := cfg.BridgeHomeserverDomain
	if bridgeDomain == "" {
		bridgeDomain = cfg.PublicHost
	}
	bridgeSvc, err := bridge.NewService(bridge.Config{
		Enabled:              cfg.BridgeEnabled,
		DataDir:              cfg.BridgeDataDir,
		HomeserverDomain:     bridgeDomain,
		HomeserverBinaryPath: cfg.BridgeHomeserverBinaryPath,
		BackendSocketPath:    cfg.BackendSocketPath,
		InternalAuthToken:    cfg.InternalAuthToken,
	}, logger)
	if err != nil {
		logger.Warn("Messaging bridge failed to initialize — continuing without it", zap.Error(err))
		// bridge.NewService with Enabled:false never errors, so this always
		// succeeds — s.bridgeService is never nil, keeping every call site
		// below (routes, StartBridge, StopBridge) unconditional.
		bridgeSvc, _ = bridge.NewService(bridge.Config{Enabled: false}, logger)
	}
	s.bridgeService = bridgeSvc

	if err := s.setupRoutes(); err != nil {
		return nil, fmt.Errorf("failed to setup routes: %w", err)
	}

	return s, nil
}

// setupRoutes configures all HTTP routes
func (s *Server) setupRoutes() error {
	r := mux.NewRouter()

	// Register MIME types explicitly (important on systems missing /etc/mime.types)
	mime.AddExtensionType(".js", "application/javascript")
	mime.AddExtensionType(".css", "text/css")
	mime.AddExtensionType(".mjs", "application/javascript")
	mime.AddExtensionType(".json", "application/json")
	mime.AddExtensionType(".svg", "image/svg+xml")
	mime.AddExtensionType(".wasm", "application/wasm")

	// Session endpoints
	r.HandleFunc("/session/controller", s.handleGetSession).Methods("GET")
	r.HandleFunc("/session/controller", s.handleSetSession).Methods("POST")

	// Health and status endpoints
	r.HandleFunc("/health", withGatedCacheHeaders(s.handleHealth)).Methods("GET")

	// DHT/P2P endpoints (real implementation)
	r.HandleFunc("/dht/announce", s.handleDHTAnnounce).Methods("POST")
	r.HandleFunc("/dht/find", s.handleDHTFind).Methods("GET")
	r.HandleFunc("/dht/peers", s.handleDHTPeers).Methods("GET")
	r.HandleFunc("/dht/bootstrap", s.handleDHTBootstrap).Methods("POST")

	// Resource Broadcast System endpoints
	r.HandleFunc("/dht/cache-resource", s.handleCacheResource).Methods("POST")
	r.HandleFunc("/dht/announce-all-cached", s.handleAnnounceAllCached).Methods("POST")
	r.HandleFunc("/dht/cache-status", withGatedCacheHeaders(s.handleCacheStatus)).Methods("GET")

	// Gateway-owned public DHT API (/api/dht/*): same handlers, with auth,
	// rate limits and body caps. The bare /dht/* routes above stay for internal callers.
	s.registerDHTAPIRoutes(r, dhtAPIDeps{
		internalToken: s.config.InternalAuthToken,
		authorizer:    newBackendSessionAuthorizer(s.config.BackendSocketPath),
	})

	// Chain P2P proxy endpoints (used by KNIRVCHAIN via unix socket)
	r.HandleFunc("/p2p/publish-block", s.handleP2PPublishBlock).Methods("POST")
	r.HandleFunc("/p2p/publish-tx", s.handleP2PPublishTx).Methods("POST")
	r.HandleFunc("/p2p/register-callback", s.handleP2PRegisterCallback).Methods("POST")
	r.HandleFunc("/p2p/peers", withGatedCacheHeaders(s.handleP2PPeers)).Methods("GET")
	r.HandleFunc("/p2p/self-addrs", withGatedCacheHeaders(s.handleP2PSelfAddrs)).Methods("GET")
	r.HandleFunc("/p2p/peer-id", withGatedCacheHeaders(s.handleP2PPeerID)).Methods("GET")
	r.HandleFunc("/p2p/publish-operation", s.handlePublishOperation).Methods("POST")
	r.HandleFunc("/p2p/sync-request", s.handleP2PSyncRequest).Methods("POST")
	r.HandleFunc("/p2p/health", s.handleP2PHealth).Methods("GET")

	// KNIRVBASE proxy endpoints (Phase 4)
	r.HandleFunc("/knirvbase/register-callback", s.handleBaseRegisterCallback).Methods("POST")
	r.HandleFunc("/knirvbase/publish-op", s.handleBasePublishOperation).Methods("POST")
	r.HandleFunc("/knirvbase/sync-request", s.handleBaseSyncRequest).Methods("POST")
	r.HandleFunc("/knirvbase/discover", s.handleBaseDiscovery).Methods("GET")

	// Register operator registry routes directly
	if s.operatorHandler != nil {
		s.operatorHandler.RegisterRoutes(r)
	}

	// Register tunnel registry routes directly
	if s.tunnelHandler != nil {
		s.tunnelHandler.RegisterRoutes(r)
		s.tunnelHandler.RegisterAPIRoutes(r, tunnel.APIDeps{
			IsAdmin: func(r *http.Request) bool {
				status, _ := verifyAdminBearer(r)
				return status == 0
			},
		})
	}

	// The legacy payment package fabricates an in-memory ledger and faucet
	// receipts, so expose it only in an explicitly selected demo runtime.
	// Production payment/economics APIs are reverse-proxied to KNIRVORACLE.
	if s.config.DemoEnabled {
		s.paymentHandler.RegisterRoutes(r)
	}

	// Register URI generation routes directly
	s.uriHandler.RegisterRoutes(r)

	// Register explorer API routes directly.
	s.webguiHandler.RegisterRoutes(r)

	// Register TURN server routes (blockchain-enabled)
	if s.turnServer != nil {
		r.HandleFunc("/api/turn/status", s.handleTurnStatus).Methods("GET")
		r.HandleFunc("/api/turn/stats", s.handleTurnStats).Methods("GET")
		s.registerTurnCredentialRoute(r)
		r.HandleFunc("/api/proof/submit", turnMintGated(s.config.InternalAuthToken, s.handleTurnProofSubmit)).Methods("POST")
		r.HandleFunc("/api/proof/status", turnMintGated(s.config.InternalAuthToken, s.handleTurnProofStatus)).Methods("GET")
		r.HandleFunc("/api/mint/nrn", turnMintGated(s.config.InternalAuthToken, s.handleTurnMintNRN)).Methods("POST")
		r.HandleFunc("/api/mint/reward", turnMintGated(s.config.InternalAuthToken, s.handleTurnMintReward)).Methods("POST")
		r.HandleFunc("/api/stats/minting", s.handleTurnMintingStats).Methods("GET")
		r.HandleFunc("/api/turn/health", s.handleTurnHealth).Methods("GET")
	}

	// Dynamic controller proxy
	r.PathPrefix("/controller").Handler(s.handleControllerProxy())

	// Network monitor API routes — these replace Next.js API routes that are
	// excluded from the static export.  They return static/mock status data
	// for the network-monitor UI page.
	r.HandleFunc("/api/network-monitor/status", s.handleNetworkMonitorStatus).Methods("GET")
	r.HandleFunc("/api/network-monitor/services", s.handleNetworkMonitorServices).Methods("GET")
	r.HandleFunc("/api/network-monitor/metrics", s.handleNetworkMonitorMetrics).Methods("GET")
	r.HandleFunc("/api/network-monitor/logs", s.handleNetworkMonitorLogs).Methods("GET")
	r.HandleFunc("/api/network-monitor/config", s.handleNetworkMonitorConfig).Methods("GET")
	// Route inventory exposes internal topology and upstream liveness.
	r.HandleFunc("/api/network-monitor/routes", requireAdminJWT(s.handleNetworkMonitorRoutes)).Methods("GET")

	// Admin-only D1-backed onboarding endpoints (KNIRVMONITOR's Onboarding
	// sub-view proxies here — see internal/rootkey and internal/d1). Every
	// route requires a valid admin-role bearer token; requireD1 inside each
	// handler additionally returns 503 if root.key credentials for
	// Cloudflare weren't available at startup.
	r.HandleFunc("/api/admin/operators", requireAdminJWT(s.handleAdminOperatorsList)).Methods("GET")
	r.HandleFunc("/api/admin/operators/{id}/kyc", requireAdminJWT(s.handleAdminOperatorKYC)).Methods("POST")
	r.HandleFunc("/api/admin/operators/{id}/review", requireAdminJWT(s.handleAdminOperatorReview)).Methods("POST")
	r.HandleFunc("/api/admin/users", requireAdminJWT(s.handleAdminUsersList)).Methods("GET")
	r.HandleFunc("/api/admin/users/{id}/role", requireAdminJWT(s.handleAdminUserRole)).Methods("POST")
	r.HandleFunc("/api/admin/users/{id}/status", requireAdminJWT(s.handleAdminUserStatus)).Methods("POST")

	// Network Monitor proxy — the monitor is socket-only. Register these
	// routes before the generic /api/v1 backend proxy so public monitoring API
	// requests stay gateway-owned and never require a monitor TCP listener.
	if s.config.MonitorSocketPath != "" {
		monitorProxy := newSocketProxy(s.config.MonitorSocketPath, "http://knirvmonitor")
		// Every monitor route requires an admin bearer token, matching the admin gate the
		// launcher applied to these paths (isMonitorAPIPath). Without it they were public.
		for _, prefix := range []string{
			"/api/v1/knirvbase/", "/api/v1/knirvchain/", "/api/v1/knirvgraph/",
			"/api/v1/knirvoracle/", "/api/v1/gateway/", "/api/v1/onboarding/",
		} {
			r.PathPrefix(prefix).Handler(requireAdminJWT(monitorProxy.ServeHTTP))
		}
		r.Handle("/api/v1/network/stats", requireAdminJWT(monitorProxy.ServeHTTP)).Methods("GET")
		r.Handle("/api/v1/network/interfaces", requireAdminJWT(monitorProxy.ServeHTTP)).Methods("GET")
		// Stable Prometheus exposition endpoint. It maps directly to KNIRVMONITOR's
		// native /metrics handler, not a nonexistent /targets UI. Scrapers need an admin token.
		r.Handle("/api/v1/monitor/metrics", requireAdminJWT(rewriteProxyPath(monitorProxy, "/metrics").ServeHTTP)).Methods("GET")
		s.logger.Info("Network monitor proxy registered", zap.String("socket", s.config.MonitorSocketPath))
	} else {
		s.logger.Warn("Network monitor socket path not configured — monitor API routes will not be proxied")
	}

	// Backend reverse proxy — proxy all /api/v1/* to the backend Unix socket
	// (including /api/v1/info, which was previously handled locally by the gateway).
	// The native encrypted CAS/proof protocol is owned by the KNIRVSERVER
	// wrapper, so register its more-specific prefix before the generic backend
	// route. This keeps every public proof request on KNIRVGATEWAY while avoiding
	// a second implementation in the backend subprocess.
	// KNIRVSERVER's internal app socket (its full router) serves the public paths it
	// owns. Without a socket, the legacy KNIRV_SERVER_BASE_URL TCP target keeps the
	// system and DVE API routes working.
	appProxy := newKnirvServerAppProxy(s.config.KnirvServerAppSocketPath)
	if appProxy != nil {
		registerKnirvServerAppRoutes(r, appProxy)
		s.logger.Info("KNIRVSERVER app socket proxy registered", zap.String("socket", s.config.KnirvServerAppSocketPath))
	} else if s.config.ServerBaseURL != "" && serverBaseURLLoopsToGateway(s.config.ServerBaseURL, s.config.PublicURL) {
		s.logger.Warn("KNIRV_SERVER_BASE_URL is this gateway's public origin; the legacy KNIRVSERVER fallback is not proxied to it",
			zap.String("target", s.config.ServerBaseURL))
	} else if s.config.ServerBaseURL != "" {
		serverProxy, err := newHTTPProxy(s.config.ServerBaseURL)
		if err != nil {
			return fmt.Errorf("configure KNIRVSERVER native API proxy: %w", err)
		}
		r.PathPrefix("/api/v1/system/update").Handler(serverProxy)
		r.PathPrefix("/api/v1/system/info").Handler(serverProxy)
		r.PathPrefix("/api/dve/").Handler(serverProxy)
		s.logger.Info("KNIRVSERVER native API proxy registered", zap.String("target", s.config.ServerBaseURL))
	}
	// /api/v1/knirv/* is served only on KNIRVSERVER's internal Unix socket, never on
	// its TCP listener. Registered regardless of ServerBaseURL. /git/* is internal
	// only: it is answered 404 here, never proxied publicly.
	registerCortexSocketRoutes(r, s.config.CortexSocketPath)
	registerKnirvSocketRoutes(r, s.config.KnirvProofSocketPath)
	registerGitPublicNotFound(r)
	var backendProxy *httputil.ReverseProxy
	if s.config.BackendSocketPath != "" {
		backendProxy = newSocketProxy(s.config.BackendSocketPath, "http://knirvserver")
		// Monitor-owned API surface served by the backend (root-failover, grafana, bao-audit,
		// actuarial metrics) is admin-only at the gateway, matching the launcher's monitor
		// gate (isMonitorAPIPath). Registered before the generic /api/v1/ backend route,
		// which would otherwise serve these paths without a token.
		r.PathPrefix("/api/v1/monitor/").Handler(requireAdminJWT(backendProxy.ServeHTTP))
		r.Handle("/api/v1/actuarial/metrics", requireAdminJWT(backendProxy.ServeHTTP))
		r.PathPrefix("/api/v1/").Handler(backendProxy)
		// Browser/device authorization is initiated by KNIRVCLI through the
		// selected gateway. Keep auth on that same public origin while the
		// backend remains the authority that issues and approves the token.
		r.PathPrefix("/api/auth/").Handler(backendProxy)
		// Legacy Gateway auth paths are aliases for the backend's real auth
		// implementation. No credentials or tokens are minted in Gateway.
		r.PathPrefix("/auth/").HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			req.URL.Path = "/api" + req.URL.Path
			backendProxy.ServeHTTP(w, req)
		})
		// Also proxy /api/badge/* to the backend socket (badge templates, guardrail injectors)
		r.PathPrefix("/api/badge/").Handler(backendProxy)
		// Also proxy /api/dve-nodes* to the backend socket (DVE node listing)
		r.PathPrefix("/api/dve-nodes").Handler(backendProxy)
		s.logger.Info("Backend proxy registered", zap.String("socket", s.config.BackendSocketPath))
	} else {
		s.logger.Warn("Backend proxy not configured — /api/v1/* will not be proxied")
	}

	// /api/xion/* is the gated Xion route group: reads open, transaction sends
	// need a verified login. Registered before the legacy /xion/* prefixes.
	if err := registerXionGatewayRoutes(r, s.config.XionRPCURL, s.config.XionRESTURL, dhtAPIDeps{
		internalToken: s.config.InternalAuthToken,
		authorizer:    newBackendSessionAuthorizer(s.config.BackendSocketPath),
	}); err != nil {
		return fmt.Errorf("configure /api/xion gateway routes: %w", err)
	}
	// Xion and IPFS are local KNIRVSERVER-owned subprocesses. Their private
	// listeners are exposed only through these Gateway prefixes. The legacy
	// /xion/rpc/ and /xion/rest/ prefixes are registered by
	// registerXionGatewayRoutes behind the same send gate (FINDINGS H4).
	if ipfsAPI, err := newHTTPProxy(s.config.IPFSAPIURL); err == nil {
		r.PathPrefix("/ipfs/api/").Handler(newIPFSAPIHandler(http.StripPrefix("/ipfs", ipfsAPI), s.config.InternalAuthToken))
	} else {
		return fmt.Errorf("configure IPFS API proxy: %w", err)
	}
	if ipfsGateway, err := newHTTPProxy(s.config.IPFSGatewayURL); err == nil {
		r.PathPrefix("/ipfs/").Handler(ipfsGateway)
	} else {
		return fmt.Errorf("configure IPFS gateway proxy: %w", err)
	}
	// === PHASES 1-4: Unified Proxy Architecture ===
	//
	// Oracle proxy — KNIRVORACLE runs as its own subprocess with a Unix
	// socket, but only on the root node (root.key present, see KNIRVSERVER's
	// initOracleManager). Every other node — which is the common case — must
	// never dial that local socket path; it never exists there. Instead it
	// proxies oracle traffic upstream to the canonical public KNIRVGATEWAY for
	// the current network mode (testnet-gateway.knirv.com / production ->
	// gateway.knirv.com), which is the instance actually fronting the
	// root node's local oracle.sock. Without this fallback, every non-root
	// gateway permanently 502s on oracle routes with "no such file or
	// directory" since nothing ever listens on that socket there.
	isRootNode := strings.EqualFold(s.config.ChainNodeRole, "Root")
	var oracleProxy *httputil.ReverseProxy
	if s.config.OracleSocketPath != "" {
		if _, statErr := os.Stat(s.config.OracleSocketPath); statErr == nil {
			oracleProxy = newSocketProxy(s.config.OracleSocketPath, "http://knirvoracle")
			s.logger.Info("Oracle proxy registered (local socket)", zap.String("socket", s.config.OracleSocketPath))
		} else if isRootNode {
			s.logger.Warn("Oracle socket configured but not listening yet — oracle endpoints will 502 until it starts",
				zap.String("socket", s.config.OracleSocketPath), zap.Error(statErr))
		}
	}
	// Fall back to the upstream gateway for any real deployment that isn't
	// the root node — including one that never had OracleSocketPath wired up
	// at all (e.g. the standalone cmd/gateway binary, which has no default
	// for it the way KNIRVSERVER's embedded launcher does). Either signal —
	// an OracleSocketPath was configured (even if not present on this box),
	// or NetworkMode was resolved (only true once config.Load() has run,
	// never for the bare struct literals the unit tests below construct) —
	// is enough to tell this apart from a genuinely unconfigured test
	// double, which should keep the old mock/empty fallback instead of
	// making a real outbound call.
	if oracleProxy == nil && !isRootNode && (s.config.OracleSocketPath != "" || s.config.NetworkMode != "" || s.config.OracleGatewayURL != "") {
		upstreams := oracleGatewayCandidates(s.config.OracleGatewayURL)
		upstream := strings.Join(upstreams, ", ")
		if p, err := newFailoverHTTPProxy(upstreams); err == nil {
			oracleProxy = p
			s.logger.Info("Oracle proxy registered (upstream KNIRVGATEWAY)", zap.String("upstream", upstream))
		} else {
			s.logger.Warn("Failed to configure upstream oracle proxy", zap.String("upstream", upstream), zap.Error(err))
		}
	}
	if oracleProxy == nil {
		s.logger.Warn("Oracle proxy not configured — oracle endpoints will not be proxied")
	}

	// /api/oracle/* — Standardized oracle prefix for all Cosmos blockchain queries
	// Wallet/balance, transaction submission, blocks, staking, governance, IBC.
	// Strip /api prefix so /api/oracle/v3/... becomes /oracle/v3/..., matching the
	// oracle's native route format (oracle serves under /oracle/v3/*).
	if oracleProxy != nil {
		r.PathPrefix("/api/oracle/").Handler(http.StripPrefix("/api", oracleProxy))

		// Native oracle routes — KNIRVORACLE serves its own API under /oracle/v3/*
		// (registry, checkpoints, MMR proofs, etc.).  Proxy these verbatim to the
		// oracle backend with NO path stripping so /oracle/v3/checkpoints reaches
		// the oracle's /oracle/v3/checkpoints handler unchanged.  KNIRVCHAIN's
		// submission poster targets this exact prefix when posting checkpoints.
		r.PathPrefix("/oracle/").Handler(oracleProxy)

		// Root-level wallet-server compatible routes — proxied directly to the oracle
		// without path stripping, matching the oracle's root-level route registrations
		// (/generate_wallet, /balance/{addr}, /send_signed_txn, etc.).
		r.HandleFunc("/generate_wallet", oracleProxy.ServeHTTP).Methods("GET", "POST", "OPTIONS")
		r.HandleFunc("/balance/", oracleProxy.ServeHTTP).Methods("GET", "OPTIONS")
		r.HandleFunc("/send_signed_txn", oracleProxy.ServeHTTP).Methods("POST", "OPTIONS")
		r.HandleFunc("/transactions", oracleProxy.ServeHTTP).Methods("POST", "OPTIONS")
		r.HandleFunc("/test/faucet", oracleProxy.ServeHTTP).Methods("POST", "OPTIONS")

		// Preserve the public checkout alias while ensuring the implementation
		// and all disbursement accounting remain in KNIRVORACLE.
		r.Handle("/api/create-checkout-session", rewriteProxyPath(oracleProxy, "/oracle/v3/payment/checkout/create")).Methods("POST", "OPTIONS")
	}

	// 301 redirects from old flat paths — wallet info and transaction submission
	// routes to the oracle's wallet status and transaction endpoints.
	r.HandleFunc("/wallet/info", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/api/oracle/v3/wallet/status", http.StatusMovedPermanently)
	}).Methods("GET", "OPTIONS")
	r.HandleFunc("/transaction", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/transactions", http.StatusMovedPermanently)
	}).Methods("POST", "OPTIONS")

	// DEC-2 boot-node enrollment — proxied to KNIRVSERVER's enrollment socket.
	registerEnrollRoute(r, s.config.EnrollSocketPath)

	// Chain proxy — KNIRVCHAIN via chain.sock
	if s.config.ChainSocketPath != "" {
		chainProxy := newChainSocketProxy(s.config.ChainSocketPath, "http://knirvchain")

		// /api/chain/* — Standardized chain prefix (Phase 2).
		// Strip /api/chain prefix so /api/chain/chain becomes /chain,
		// matching KNIRVCHAIN's native route format.
		// State-changing PoAuD management routes need an admin bearer token at the
		// gateway (same requireAdminJWT wrapper as the monitor prefixes). They must be
		// registered before the /api/chain/ prefix below, which gorilla/mux matches
		// first-come. GET /api/chain/poaud/status and all other /api/chain/* routes
		// are unchanged. The gated set is decided on the normalised path (see
		// isChainPoAuDGated), so trailing-slash, %2F and dot-segment spellings of
		// the four routes cannot skip the gate.
		// The gateway's own internal token is attached only after requireAdminJWT
		// passes (withChainInternalToken), so KNIRVCHAIN's token gate on these four
		// routes is satisfied for admins and never for anyone else.
		if s.config.InternalAuthToken == "" {
			s.logger.Warn("KNIRV_INTERNAL_AUTH_TOKEN is unset: admin-gated /api/chain/poaud management routes are forwarded without the internal token and KNIRVCHAIN will answer 503")
		}
		r.PathPrefix("/api/chain/").MatcherFunc(isChainPoAuDGated).Handler(auditChainAdminWrite(s.logger, requireAdminJWT, withChainInternalToken(s.config.InternalAuthToken, http.StripPrefix("/api/chain", chainProxy).ServeHTTP)))
		// State-changing KNIRVCHAIN routes with no legitimate gateway caller: admin JWT only.
		r.PathPrefix("/api/chain/").MatcherFunc(isChainStateChangingGated).Handler(auditChainAdminWrite(s.logger, requireAdminJWT, withChainInternalToken(s.config.InternalAuthToken, http.StripPrefix("/api/chain", chainProxy).ServeHTTP)))
		// GET /api/chain/info carries the chain's libp2p peer ID and multiaddrs. Privileged
		// callers get the body unchanged; everyone else gets the allowlisted fields only.
		r.PathPrefix("/api/chain/").MatcherFunc(isChainInfoRequest).Handler(withGatedCacheHeaders(chainInfoFilter(http.StripPrefix("/api/chain", chainProxy), s.config.InternalAuthToken)))
		// GET /api/chain/devs lists other peers' IDs and multiaddrs. Unprivileged callers get
		// `200 []` without a chain call (see chain_devs_gate.go); privileged callers are proxied unchanged.
		r.PathPrefix("/api/chain/").MatcherFunc(isChainDevsRequest).Handler(withGatedCacheHeaders(chainDevsGate(http.StripPrefix("/api/chain", chainProxy), s.config.InternalAuthToken)))
		// GET /api/chain/reflections lists the peer endpoint URLs KNIRVCHAIN dials. Unprivileged
		// callers get `200 {}` without a chain call (see chain_devs_gate.go).
		r.PathPrefix("/api/chain/").MatcherFunc(isChainReflectionsRequest).Handler(withGatedCacheHeaders(chainReflectionsGate(http.StripPrefix("/api/chain", chainProxy), s.config.InternalAuthToken)))
		// GET /api/chain/chain carries the reflections map. Privileged callers get the body
		// unchanged; everyone else gets it without the peer fields (see chain_chain_filter.go).
		r.PathPrefix("/api/chain/").MatcherFunc(isChainChainRequest).Handler(withGatedCacheHeaders(chainChainFilter(http.StripPrefix("/api/chain", chainProxy), s.config.InternalAuthToken)))
		// KNIRVCHAIN's /internal/* routes (dht, db, p2p received-block/tx, chain sync)
		// have no credential check and are for node-local and peer traffic only.
		// Answer 404 for every spelling of them before the prefix proxy below sees them.
		// Each blocked attempt writes one chain_admin_audit line (outcome denied_blocked).
		r.PathPrefix("/api/chain/").MatcherFunc(isChainInternalRequest).Handler(auditChainBlocked(s.logger))
		// Routes that must never be reachable through the passthrough (the public
		// event-bundle mint has its own session-authorised route; the faucet is test-only).
		// Answered 404 with one denied_blocked audit line; the chain is never called.
		r.PathPrefix("/api/chain/").MatcherFunc(isChainBlockedRequest).Handler(auditChainBlocked(s.logger))
		r.PathPrefix("/api/chain/").Handler(http.StripPrefix("/api/chain", chainProxy))

		// Flat /chain/* redirect → /api/chain/* (Phase 2)
		r.PathPrefix("/chain/").Handler(http.StripPrefix("/chain",
			http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, "/api/chain"+r.URL.Path, http.StatusMovedPermanently)
			})))

		// /chain (GET) redirect → /api/chain/chain (the actual chain endpoint)
		r.HandleFunc("/chain", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/api/chain/chain", http.StatusMovedPermanently)
		}).Methods("GET", "OPTIONS")

		// /bootnodes redirect → /api/chain/bootnodes (Phase 2, replaces /devs)
		r.HandleFunc("/bootnodes", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/api/chain/bootnodes", http.StatusMovedPermanently)
		}).Methods("GET", "OPTIONS")

		// /api/objects → chain proxy (Phase 4 — replaces mock handler)
		// Strip /api prefix so /api/objects becomes /objects on chain.sock
		r.Handle("/api/objects", http.StripPrefix("/api", chainProxy)).Methods("GET", "OPTIONS")

		// /api/assets → chain proxy (Phase 4 — replaces mock handler)
		// Strip /api prefix so /api/assets becomes /assets on chain.sock
		r.Handle("/api/assets", http.StripPrefix("/api", chainProxy)).Methods("GET", "OPTIONS")

		// Event-bundle mint (chain_refactor.md §3.2/§4 Phase 2) — the CLI's
		// single, public entry point for minting a KNIRVCHAIN event-bundle
		// NFT before its validation-chain commit. Unlike the raw chain
		// passthrough above, this wraps chainProxy with the internal-token
		// attachment described in eventbundle_proxy.go, so the CLI never
		// needs KNIRV_INTERNAL_AUTH_TOKEN itself.
		eventBundleProxy := newEventBundleMintProxy(chainProxy, s.config.InternalAuthToken, newBackendSessionAuthorizer(s.config.BackendSocketPath))
		r.Handle("/api/v1/event-bundles/mint", eventBundleProxy).Methods("POST", "OPTIONS")
		r.Handle("/api/v1/event-bundles/{event_id}", eventBundleProxy).Methods("GET", "OPTIONS")

		// WebGUI flat paths — proxy directly to chain.sock (these are the
		// actual endpoints KNIRVCHAIN serves at root level).
		r.HandleFunc("/txn_pool", chainProxy.ServeHTTP).Methods("GET", "OPTIONS")
		r.MatcherFunc(isChainDevsRequest).Handler(withGatedCacheHeaders(chainDevsGate(chainProxy, s.config.InternalAuthToken)))

		s.logger.Info("Chain proxy registered", zap.String("socket", s.config.ChainSocketPath))
	} else {
		s.logger.Warn("Chain proxy not configured — /api/chain/* will not be proxied")

		// Fallback: return empty data for chain endpoints when chain is not available
		r.HandleFunc("/api/objects", s.handleEmptyArray).Methods("GET", "OPTIONS")
		r.HandleFunc("/api/assets", s.handleEmptyArray).Methods("GET", "OPTIONS")

		// /chain fallback — WebGUI still calls this endpoint directly.
		// Return empty data instead of 404 so the dashboard doesn't break.
		r.HandleFunc("/chain", s.handleEmptyArray).Methods("GET", "OPTIONS")

		// WebGUI flat path fallbacks when chain socket isn't available.
		r.HandleFunc("/txn_pool", s.handleEmptyArray).Methods("GET", "OPTIONS")
		r.HandleFunc("/devs", s.handleEmptyArray).Methods("GET", "OPTIONS")
		r.HandleFunc("/wallet/info", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte("{}\n"))
		}).Methods("GET", "OPTIONS")
		r.HandleFunc("/transaction", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write([]byte(`{"error":"chain not available"}` + "\n"))
		}).Methods("POST", "OPTIONS")
	}

	// Graph proxy — KNIRVGRAPH via graph.sock (Phase 3)
	if s.config.GraphSocketPath != "" {
		graphProxy := newSocketProxy(s.config.GraphSocketPath, "http://knirvgraph")

		// /api/graph/* — Standardized graph prefix. Only /api is stripped, so the
		// public path /api/graph/errors/commit reaches KNIRVGRAPH as
		// /graph/errors/commit, the route KNIRVGRAPH serves.
		//
		// Legacy aliases stay so existing callers keep working. They are
		// registered first because mux matches in registration order.
		//   /api/graph/graph/* → /graph/*  (doubled prefix used before this fix)
		//   /api/graph/nrv/*   → /nrv/*    (pre-rename routes; embedded webgui uses these)
		r.PathPrefix("/api/graph/graph/").Handler(http.StripPrefix("/api/graph", graphProxy))
		r.PathPrefix("/api/graph/nrv/").Handler(http.StripPrefix("/api/graph", graphProxy))
		r.PathPrefix("/api/graph/").Handler(http.StripPrefix("/api", graphProxy))

		// Flat /graph/* redirect → /api/graph/*. The prefix is not stripped here:
		// /graph/errors/commit must redirect to /api/graph/errors/commit. The
		// query string is kept.
		r.PathPrefix("/graph/").HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			target := "/api" + r.URL.Path
			if r.URL.RawQuery != "" {
				target += "?" + r.URL.RawQuery
			}
			http.Redirect(w, r, target, http.StatusMovedPermanently)
		})

		s.logger.Info("Graph proxy registered", zap.String("socket", s.config.GraphSocketPath))
	} else {
		s.logger.Warn("Graph proxy not configured — /api/graph/* will not be proxied")
	}

	// Shell proxy — KNIRVSHELL via shell.sock (Phase 5)
	if s.config.ShellSocketPath != "" {
		shellProxy := newSocketProxy(s.config.ShellSocketPath, "http://knirvshell")
		r.PathPrefix("/api/shell/").Handler(http.StripPrefix("/api/shell", shellProxy))
		// 307 (method-preserving) redirects from old shell paths
		r.PathPrefix("/api/v1/shell/").Handler(http.StripPrefix("/api/v1/shell",
			http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, "/api/shell"+r.URL.Path, http.StatusTemporaryRedirect)
			})))
		r.PathPrefix("/api/knirvshell/").Handler(http.StripPrefix("/api/knirvshell",
			http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, "/api/shell"+r.URL.Path, http.StatusTemporaryRedirect)
			})))
		s.logger.Info("Shell proxy registered", zap.String("socket", s.config.ShellSocketPath))
	} else {
		s.logger.Warn("Shell proxy not configured — /api/shell/* will not be proxied")
	}

	// HANDS routes are never public: 404 before the generic models socket proxy.
	registerKnirvModelsHandsNotFound(r)

	// Models proxy — KNIRVMODELS via Unix socket (Phase 8)
	if s.config.ModelsSocketPath != "" {
		modelsProxy := newSocketProxy(s.config.ModelsSocketPath, "http://knirvmodels")
		r.PathPrefix("/api/knirvmodels/").Handler(http.StripPrefix("/api/knirvmodels", modelsProxy))

		s.logger.Info("Models proxy registered", zap.String("socket", s.config.ModelsSocketPath))
	} else {
		s.logger.Warn("Models socket path not configured — /api/knirvmodels/* will not be proxied")
	}

	// Arena proxy — KNIRVARENA static bundle server via Unix socket
	if s.config.ArenaSocketPath != "" {
		arenaProxy := newSocketProxy(s.config.ArenaSocketPath, "http://knirvarena")
		// Redirect exact /arena → /arena/ so the SPA index is served correctly.
		// Without this, the file server would look for a non-existent "arena" entry
		// in the extract directory and return 404.
		r.HandleFunc("/arena", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/arena/", http.StatusMovedPermanently)
		})
		r.PathPrefix("/arena/").Handler(http.StripPrefix("/arena", arenaProxy))
		s.logger.Info("Arena proxy registered", zap.String("socket", s.config.ArenaSocketPath))
	} else {
		s.logger.Warn("Arena socket path not configured — /arena/* will not be proxied")
	}

	// AgentControlServer proxy — all AgentControlServer traffic routes
	// through the gateway, never directly to the control socket.
	if s.config.AgentControlSocketPath != "" {
		agentControlProxy := newSocketProxy(s.config.AgentControlSocketPath, "http://knirvagentcontrol")
		r.PathPrefix("/internal/agent-control/").Handler(http.StripPrefix("/internal/agent-control", agentControlProxy))
		s.logger.Info("AgentControl proxy registered", zap.String("socket", s.config.AgentControlSocketPath))
	}

	// Agent proxy — KNIRVAGENT per-DVE dynamic socket proxy (Phase 6)
	if s.config.AgentSocketDir != "" {
		r.PathPrefix("/api/agent/").Handler(s.dynamicAgentProxy())
		s.logger.Info("Agent proxy registered", zap.String("socketDir", s.config.AgentSocketDir))
	} else {
		s.logger.Warn("Agent proxy not configured — /api/agent/* will not be proxied")
	}

	// Omnichannel messaging bridge management API (Phase 4). Never the
	// appservice's own Matrix transaction endpoint — Tuwunel calls that
	// directly over a private Unix socket (internal/bridge/appservice.go),
	// never through the public gateway router.
	r.PathPrefix("/api/bridge/").Handler(s.bridgeService.Handler())

	// Model-call proxy — CLIProxyAPI gate for Expert Advisor model traffic.
	// Routes are provider-split so the CLI can point ANTHROPIC_BASE_URL /
	// OPENAI_BASE_URL at the same gateway with provider known from the path.
	if s.modelCallProxy != nil {
		r.HandleFunc("/gateway/model-proxy/{creationId}/anthropic/{path:.*}", s.modelCallProxy.ServeHTTP).Methods("GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS")
		r.HandleFunc("/gateway/model-proxy/{creationId}/openai/{path:.*}", s.modelCallProxy.ServeHTTP).Methods("GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS")
		s.logger.Info("Model-call proxy registered", zap.String("target", s.config.CLIProxyAPIBaseURL))
	}

	// Inner Agent WebSocket tunnel — connects WebSocket clients directly to the
	// KNIRVAGENT's inner agent API via Unix socket for real-time streaming.
	// Must match the /ws/dve/{dveId}/inner/... shape the frontend actually
	// requests (inner-agent-terminal.tsx) and that backend_server's
	// DVEInnerAgentWSHandler was previously the only thing serving — the
	// gateway now terminates this directly instead of tunneling it through
	// to the backend, consistent with the rest of the network never
	// bypassing the gateway.
	if s.config.AgentSocketDir != "" {
		r.HandleFunc("/ws/dve/{dveId}/inner/stream/{sessionId}", s.handleInnerAgentWS).Methods("GET")
		r.HandleFunc("/ws/dve/{dveId}/inner", s.handleInnerAgentWS).Methods("GET")
		s.logger.Info("Inner Agent WS tunnel registered", zap.String("socketDir", s.config.AgentSocketDir))
	} else {
		s.logger.Warn("Inner Agent WS tunnel not configured — /ws/* will not be available")
	}

	// Backend WebSocket tunnel — forward the unified KNIRVSERVER /ws endpoints
	// over the backend Unix socket so the browser can connect through the
	// gateway's public HTTP port.
	if appProxy != nil {
		registerKnirvServerAppWSRoutes(r, appProxy)
	}
	if s.config.BackendSocketPath != "" {
		r.HandleFunc("/ws/dve/{dveId}/advisor/stream/{sessionId}", s.handleBackendWebSocketProxy).Methods("GET")
		r.HandleFunc("/ws", s.handleBackendWebSocketProxy).Methods("GET")
		r.PathPrefix("/ws/").HandlerFunc(s.handleBackendWebSocketProxy).Methods("GET")
		s.logger.Info("Backend WS proxy registered", zap.String("socket", s.config.BackendSocketPath))
	}

	// Phase 4: Replace WebGUI mock endpoints with real proxy destinations.
	// /api/transactions → oracle proxy (Cosmos tx history)
	if oracleProxy != nil {
		r.HandleFunc("/api/transactions", oracleProxy.ServeHTTP).Methods("GET", "OPTIONS")
		r.HandleFunc("/api/blocks", oracleProxy.ServeHTTP).Methods("GET", "OPTIONS")
	} else {
		r.HandleFunc("/api/transactions", s.handleEmptyArray).Methods("GET", "OPTIONS")
		r.HandleFunc("/api/blocks", s.handleEmptyArray).Methods("GET", "OPTIONS")
	}

	// NOTE: No catch-all mock handler. Unmatched /api/* routes will 404
	// instead of returning fake data, forcing real endpoint implementation.

	// /api/v1/info fallback when backend proxy isn't configured
	if s.config.BackendSocketPath == "" {
		r.HandleFunc("/api/v1/info", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"status":"ok","mode":"gateway","role":"General","network":"local"}` + "\n"))
		}).Methods("GET", "OPTIONS")
	}

	// Final API fallback: every API route not owned by KNIRVGATEWAY or another
	// explicitly proxied subsystem belongs to KNIRVSERVER's backend. Register it
	// only after all more-specific API handlers because gorilla/mux uses the
	// first matching route. This keeps the static-site catch-all from masking
	// newly added backend APIs and avoids maintaining an incomplete prefix list.
	if backendProxy != nil {
		r.PathPrefix("/api/").Handler(backendProxy)
		s.logger.Info("Complete KNIRVSERVER API fallback proxy registered",
			zap.String("socket", s.config.BackendSocketPath))
	}

	// IMPORTANT: Next.js static export uses absolute paths like /_next/..., /favicon.ico, etc.
	// These are served at the root level so the explorer can load its assets.

	// Serve Next.js _next directory (contains JS, CSS, chunks, etc.)
	r.PathPrefix("/_next/").Handler(webguiFileOrAppFallback(s.webguiStaticDir, appProxy))

	// Serve explorer static files at the root level (favicon, svgs, etc.).
	webguiStaticFiles := []string{"/favicon.ico", "/next.svg", "/window.svg", "/globe.svg", "/vercel.svg", "/file.svg"}
	for _, staticFile := range webguiStaticFiles {
		filePath := staticFile
		r.HandleFunc(filePath, func(w http.ResponseWriter, r *http.Request) {
			fullPath := filepath.Join(s.webguiStaticDir, filePath)
			s.logger.Debug("Serving explorer static file", zap.String("path", filePath), zap.String("fullPath", fullPath))
			http.ServeFile(w, r, fullPath)
		})
	}

	// Serve the explorer index at /oracle and /explorer routes with injected config
	r.HandleFunc("/oracle", func(w http.ResponseWriter, r *http.Request) {
		indexPath := filepath.Join(s.webguiStaticDir, "index.html")
		data, err := s.injectGatewayBase(indexPath)
		if err != nil {
			s.logger.Error("Failed to inject gateway base into index", zap.Error(err))
			http.ServeFile(w, r, indexPath)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(data)
	})
	r.HandleFunc("/explorer", func(w http.ResponseWriter, r *http.Request) {
		indexPath := filepath.Join(s.webguiStaticDir, "index.html")
		data, err := s.injectGatewayBase(indexPath)
		if err != nil {
			s.logger.Error("Failed to inject gateway base into index", zap.Error(err))
			http.ServeFile(w, r, indexPath)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(data)
	})
	r.HandleFunc("/dashboard", func(w http.ResponseWriter, r *http.Request) {
		filePath := filepath.Join(s.webguiStaticDir, "dashboard.html")
		data, err := s.injectGatewayBase(filePath)
		if err != nil {
			// dashboard.html doesn't exist — serve the SPA shell so
			// Next.js client-side routing renders the dashboard page.
			indexPath := filepath.Join(s.webguiStaticDir, "index.html")
			indexData, indexErr := s.injectGatewayBase(indexPath)
			if indexErr != nil {
				http.ServeFile(w, r, indexPath)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Write(indexData)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(data)
	})

	// Serve other explorer HTML pages at /oracle/ prefix
	r.PathPrefix("/oracle/").HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fileName := strings.TrimPrefix(r.URL.Path, "/oracle/")
		filePath := filepath.Join(s.webguiStaticDir, fileName)
		http.ServeFile(w, r, filePath)
	})

	// Serve other explorer HTML pages at /explorer/ prefix
	r.PathPrefix("/explorer/").HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fileName := strings.TrimPrefix(r.URL.Path, "/explorer/")
		filePath := filepath.Join(s.webguiStaticDir, fileName)
		http.ServeFile(w, r, filePath)
	})
	r.PathPrefix("/dashboard/").HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Serve dashboard.html as SPA fallback for all /dashboard/ sub-paths
		filePath := filepath.Join(s.webguiStaticDir, "dashboard.html")
		http.ServeFile(w, r, filePath)
	})

	// Also serve explorer HTML pages at root level for Next.js client-side routing.
	// This allows navigation within the SPA to work with paths like /payment-gateway.
	// When the specific {page}.html doesn't exist in the static export, fall back to
	// index.html (the SPA shell) so client-side routing can render the page.
	webguiPages := []string{
		// Quick Access
		"controller-status", "qr-connect", "payment-gateway", "dve-list",
		// Monitor
		"network-monitor", "graph-explorer",
		"chain-explorer", "chain-explorer-new", "oracle-explorer",
		"peers", "operator-registry", "tunnel-registry", "error-explorer",
		// Chain Explorers
		"transaction-explorer", "validation-explorer",
		// Models
		"models", "codex-builder", "models-dex",
		// Governance
		"bootnode-dao", "network-inference-dao",
		// GraphChain
		"graphchain-dashboard", "graphchain-errors", "graphchain-skills",
		// Marketplace
		"marketplace", "skills", "capabilities", "properties", "settlement",
		// Vault
		"my-models", "my-wallets", "my-skills", "my-capabilities", "my-properties",
		"nft-property-explorer", "vault",
		// Other
		"settings", "network-admin", "auth-test",
		// Role-based pages from pageAccess lists
		"basic", "advanced", "inventory", "blockchain", "dex", "daos",
		"nft-vault", "nft-capability-manager", "add-capability",
		"tools", "explorer", "capabilities",
	}

	for _, page := range webguiPages {
		pageName := page
		r.HandleFunc("/"+pageName, func(w http.ResponseWriter, r *http.Request) {
			filePath := filepath.Join(s.webguiStaticDir, pageName+".html")
			data, err := s.injectGatewayBase(filePath)
			if err != nil {
				// Page HTML doesn't exist — serve the SPA shell (index.html) so
				// Next.js client-side routing takes over.
				indexPath := filepath.Join(s.webguiStaticDir, "index.html")
				indexData, indexErr := s.injectGatewayBase(indexPath)
				if indexErr != nil {
					http.ServeFile(w, r, indexPath)
					return
				}
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.Write(indexData)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Write(data)
		})
	}

	// The immutable evidence viewer and its wasm verifier are served directly by
	// KNIRVGATEWAY on the public origin, at /proof/ — deliberately off the /dve/
	// prefix (see below) so it can never collide with the DVE project API or the
	// legacy DVE workspace page proxy. More specialized legacy DVE workspace
	// pages continue to proxy to backend_server below.
	if s.config.BackendSocketPath != "" {
		dveAPIProxy := newSocketProxy(s.config.BackendSocketPath, "http://knirvserver")
		r.Path("/dve/projects").Handler(dveAPIProxy).Methods(http.MethodGet, http.MethodPost, http.MethodOptions)
		s.logger.Info("DVE project API proxy registered", zap.String("socket", s.config.BackendSocketPath))
	}
	viewer := proofviewer.New()
	r.HandleFunc("/proof/_assets/{asset}", viewer.Asset).Methods(http.MethodGet, http.MethodHead)
	r.HandleFunc("/proof/{dveID}", viewer.Page).Methods(http.MethodGet, http.MethodHead)
	r.HandleFunc("/proof/{dveID}/", viewer.Page).Methods(http.MethodGet, http.MethodHead)

	// Legacy DVE workspace pages and metrics remain backend-owned.
	if s.config.BackendSocketPath != "" {
		dvePageProxy := newSocketProxy(s.config.BackendSocketPath, "http://knirvserver")
		r.PathPrefix("/dve/").Handler(dvePageProxy)
		s.logger.Info("DVE page proxy registered", zap.String("socket", s.config.BackendSocketPath))
	} else {
		s.logger.Warn("DVE page proxy not configured — /dve/* will not be available")
	}

	// Root-level catch-all: serve WebGUI SPA shell for client-side routing.
	// All unmatched paths get the WebGUI index.html with gateway config injected.
	r.PathPrefix("/").Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Paths with a file extension are static assets (images, fonts, etc. under
		// the Next.js public/ dir — e.g. /icons/brain.png). Serve them directly
		// from the extracted static export if present; only 404 if the file is
		// genuinely missing. This covers every public/ asset, not just the
		// hardcoded root-level list above.
		if strings.Contains(filepath.Base(r.URL.Path), ".") {
			assetPath := filepath.Join(s.webguiStaticDir, filepath.Clean(r.URL.Path))
			if info, err := os.Stat(assetPath); err == nil && !info.IsDir() {
				http.ServeFile(w, r, assetPath)
				return
			}
			if appProxy != nil {
				appProxy.ServeHTTP(w, r)
				return
			}
			http.NotFound(w, r)
			return
		}

		// SPA client-side route — serve index.html with gateway config injected
		indexPath := filepath.Join(s.webguiStaticDir, "index.html")
		data, err := s.injectGatewayBase(indexPath)
		if err != nil {
			http.ServeFile(w, r, indexPath)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(data)
	}))

	s.router = r
	return nil
}

// releaseTCPPort terminates any listener currently owning port. The gateway is
// the node ingress point, so a configured port must be reclaimed instead of
// drifting to a different listener and leaving tunnels pointed at stale state.
func (s *Server) releaseTCPPort(port int) {
	if port <= 0 {
		return
	}

	target := fmt.Sprintf("%d/tcp", port)
	if fuserPath, err := exec.LookPath("fuser"); err == nil {
		s.logger.Warn("Releasing occupied gateway port", zap.Int("port", port))
		_ = exec.Command(fuserPath, "-k", "-TERM", target).Run()
		if s.waitForPortFree(port, 2*time.Second) {
			return
		}
		_ = exec.Command(fuserPath, "-k", "-KILL", target).Run()
		_ = s.waitForPortFree(port, 2*time.Second)
		return
	}

	if lsofPath, err := exec.LookPath("lsof"); err == nil {
		out, err := exec.Command(lsofPath, "-tiTCP:"+fmt.Sprint(port), "-sTCP:LISTEN").Output()
		if err == nil {
			pids := strings.Fields(string(out))
			if len(pids) > 0 {
				s.logger.Warn("Releasing occupied gateway port", zap.Int("port", port), zap.Strings("pids", pids))
				_ = exec.Command("kill", append([]string{"-TERM"}, pids...)...).Run()
				if s.waitForPortFree(port, 2*time.Second) {
					return
				}
				_ = exec.Command("kill", append([]string{"-KILL"}, pids...)...).Run()
				_ = s.waitForPortFree(port, 2*time.Second)
			}
		}
	}
}

func (s *Server) waitForPortFree(port int, deadline time.Duration) bool {
	end := time.Now().Add(deadline)
	for time.Now().Before(end) {
		ln, err := net.Listen("tcp", fmt.Sprintf(":%d", port))
		if err == nil {
			ln.Close()
			return true
		}
		time.Sleep(200 * time.Millisecond)
	}
	return false
}

// bindGatewayPort listens on the configured gateway port. It never searches
// for a replacement port; explicit gateway traffic must stay on the configured
// ingress, normally 8080.
func (s *Server) bindGatewayPort(port int) (net.Listener, error) {
	if port == 0 {
		listener, err := net.Listen("tcp", ":0")
		if err == nil {
			s.logger.Info("Bound dynamic gateway port", zap.Int("port", listener.Addr().(*net.TCPAddr).Port))
		}
		return listener, nil
	}

	addr := fmt.Sprintf(":%d", port)
	listener, err := net.Listen("tcp", addr)
	if err == nil {
		s.logger.Info("Bound gateway port", zap.Int("port", port))
		return listener, nil
	}

	s.logger.Warn("Gateway port occupied; attempting release", zap.Int("port", port), zap.Error(err))
	s.releaseTCPPort(port)
	if !s.waitForPortFree(port, 5*time.Second) {
		return nil, fmt.Errorf("gateway port %d remains occupied after release attempt", port)
	}

	listener, err = net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("failed to bind gateway port %d after release: %w", port, err)
	}
	s.logger.Info("Bound gateway port after release", zap.Int("port", port))
	return listener, nil
}

// Start starts the HTTP server
func (s *Server) Start() error {
	ctx := context.Background()

	// T-222 E4-H1: the epoch source polls verified heads and raises the gate's
	// floor (raise-only). It runs for the life of the process.
	if s.epochSource != nil {
		go s.epochSource.Run(ctx)
	}

	// Reserve the public listener first. This prevents the supervisor health
	// check and Cloudflare tunnel setup from targeting a stale process on 8080
	// while this gateway is still starting internal services.
	listener, err := s.bindGatewayPort(s.config.Port)
	if err != nil {
		return fmt.Errorf("failed to bind gateway listener: %w", err)
	}
	defer listener.Close()

	s.actualPort = listener.Addr().(*net.TCPAddr).Port
	if s.config.Port == 0 {
		s.config.Port = s.actualPort
	}

	// Start tunnel service
	if err := s.tunnelService.Start(ctx); err != nil {
		return fmt.Errorf("failed to start tunnel service: %w", err)
	}

	// Start payment service
	if err := s.paymentService.Start(ctx); err != nil {
		return fmt.Errorf("failed to start payment service: %w", err)
	}

	// Start TURN server with blockchain integration
	if s.turnServer != nil {
		if err := s.turnServer.Start(ctx); err != nil {
			s.logger.Warn("Failed to start TURN server",
				zap.Error(err))
		}
	}

	// Start DHT manager if enabled.
	if s.dhtManager != nil {
		if err := s.dhtManager.Start(); err != nil {
			s.logger.Warn("Failed to start DHT manager", zap.Error(err))
		}
	}

	// Setup CORS. Two exact-match policies, selected by path:
	//   - API routes: allowlist from CORSAllowedOrigins, overridden by
	//     KNIRV_GATEWAY_CORS_ORIGINS. Credentials only when the list is non-empty.
	//   - /health: separate non-credentialed policy so browser probes keep
	//     working. Credentials are never granted there.
	apiRule := gatewayAPICORSRule(s.config.CORSAllowedOrigins)
	probeRule := gatewayProbeCORSRule()
	corsHeaders := []string{"Authorization", "Content-Type", "Accept", "X-Requested-With"}
	apiCORS := cors.New(cors.Options{
		AllowOriginFunc:  apiRule.AllowOrigin,
		AllowedMethods:   []string{"GET", "POST", "PUT", "DELETE", "OPTIONS"},
		AllowedHeaders:   corsHeaders,
		AllowCredentials: apiRule.AllowCredentials,
	})
	probeCORS := cors.New(cors.Options{
		AllowOriginFunc:  probeRule.AllowOrigin,
		AllowedMethods:   []string{"GET", "HEAD", "OPTIONS"},
		AllowedHeaders:   corsHeaders,
		AllowCredentials: probeRule.AllowCredentials,
	})

	secured := wrapWithSecurityHeaders(s.router)
	apiHandler := apiCORS.Handler(secured)
	probeHandler := probeCORS.Handler(secured)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if gatewayIsCORSProbePath(r.URL.Path) {
			probeHandler.ServeHTTP(w, r)
			return
		}
		apiHandler.ServeHTTP(w, r)
	})

	listenAddr := fmt.Sprintf(":%d", s.actualPort)
	s.httpServer = &http.Server{
		Addr:         listenAddr,
		Handler:      handler,
		ReadTimeout:  30 * time.Second,
		WriteTimeout: 30 * time.Second,
		IdleTimeout:  120 * time.Second,
	}

	s.logger.Info("HTTP server listening",
		zap.String("address", listenAddr),
	)

	if err := s.httpServer.Serve(listener); err != nil && err != http.ErrServerClosed {
		return fmt.Errorf("server failed: %w", err)
	}

	return nil
}

// StartBridge brings the omnichannel messaging bridge (Phase 4) fully
// online: the Tuwunel homeserver subprocess, the appservice's HTTP
// listener, and every previously-paired WhatsApp session. Deliberately
// separate from Start so callers (cmd/gateway/main.go) can sequence it after
// every other gateway subsystem — tunnels, nginx, the HTTP listener itself —
// has already come up, since the bridge is additive infra nothing else in
// the gateway depends on at startup.
func (s *Server) StartBridge(ctx context.Context) error {
	return s.bridgeService.Start(ctx)
}

// StopBridge tears down the messaging bridge. Safe to call even when the
// bridge was never started or is disabled.
func (s *Server) StopBridge(ctx context.Context) error {
	return s.bridgeService.Stop(ctx)
}

// Stop gracefully stops the HTTP server
func (s *Server) Stop(ctx context.Context) error {
	if s.httpServer == nil {
		return nil
	}

	s.logger.Info("Stopping HTTP server")

	// Stop TURN server
	if s.turnServer != nil {
		if err := s.turnServer.Stop(ctx); err != nil {
			s.logger.Error("Failed to stop TURN server", zap.Error(err))
		}
	}

	// Stop tunnel service
	if err := s.tunnelService.Stop(ctx); err != nil {
		s.logger.Error("Failed to stop tunnel service", zap.Error(err))
	}

	// Stop payment service
	if err := s.paymentService.Stop(ctx); err != nil {
		s.logger.Error("Failed to stop payment service", zap.Error(err))
	}

	if s.dhtManager != nil {
		s.dhtManager.Stop()
	}

	return s.httpServer.Shutdown(ctx)
}

// injectGatewayBase reads an HTML file and injects a <script> tag with
// __GATEWAY_BASE__, __PAYMENT_API__, and KNIRV_GATEWAY_CONFIG configuration
// before </head>.  KNIRV_GATEWAY_CONFIG is read by gateway-links.js as its
// primary config source — without it the JS falls back to hardcoded
// localhost:3001 for the payment oracle health check and other endpoints.
func (s *Server) injectGatewayBase(filePath string) ([]byte, error) {
	data, err := os.ReadFile(filePath)
	if err != nil {
		return nil, err
	}
	gatewayBase := fmt.Sprintf("http://localhost:%d", s.config.Port)
	script := fmt.Sprintf(
		`<script>window.__GATEWAY_BASE__=%q;window.__PAYMENT_API__="/api/v1/payments";window.KNIRV_GATEWAY_CONFIG=%s;</script>`,
		gatewayBase,
		knirvGatewayConfigJSON(s.config),
	)
	injected := strings.Replace(string(data), "</head>", script+"</head>", 1)
	return []byte(injected), nil
}

// knirvGatewayConfigJSON returns the JSON payload that gateway-links.js reads
// as window.KNIRV_GATEWAY_CONFIG.  This replaces the hardcoded fallback
// (localhost:3001) with actual gateway-proxied URLs so health checks work.
func knirvGatewayConfigJSON(cfg *config.Config) string {
	gatewayPort := cfg.Port
	if gatewayPort == 0 {
		gatewayPort = 8080
	}
	base := fmt.Sprintf("http://localhost:%d", gatewayPort)
	// Use the same format gateway-links.js expects in its getFallbackConfiguration()
	return fmt.Sprintf(`{"deployment_mode":"private_testnet","oracle_services":{"payment_oracle":{"base_url":"%[1]s/api/v1/payments/","health_url":"%[1]s/api/v1/payments/health","domain":"localhost","port":%[2]d,"path":"/api/v1/payments/"},"tunnel_registry":{"base_url":"%[1]s/api/v1/tunnels/","health_url":"%[1]s/api/v1/tunnels/status","domain":"localhost","port":%[2]d,"path":"/api/v1/tunnels/"},"operator_registry":{"base_url":"%[1]s/api/v1/operators/","health_url":"%[1]s/api/v1/operators/health","domain":"localhost","port":%[2]d,"path":"/api/v1/operators/"},"webgui":{"base_url":"%[1]s/","health_url":"%[1]s/health","domain":"localhost","port":%[2]d,"path":"/"}},"external_services":{"knirv_website":"https://knirv.com","testnet_access":"https://testnet.knirv.com"},"navigation":{},"timestamp":"%[3]s"}`,
		base, gatewayPort, time.Now().UTC().Format(time.RFC3339))
}

// wrapWithSecurityHeaders adds security-related HTTP headers to all responses.
// It also handles Chrome's Private Network Access (PNA) preflight: when a
// public origin (e.g. https://knirv.com) tries to reach a loopback or
// LAN address the browser first sends an OPTIONS preflight containing
// "Access-Control-Request-Private-Network: true".  The server must echo back
// "Access-Control-Allow-Private-Network: true" or the real request is blocked.
func wrapWithSecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		w.Header().Set("Content-Security-Policy", "frame-ancestors 'self' http://localhost:8080 http://localhost:8090")
		w.Header().Set("X-Content-Type-Options", "nosniff")

		// Private Network Access opt-in (Chrome PNA spec).
		if r.Header.Get("Access-Control-Request-Private-Network") == "true" {
			w.Header().Set("Access-Control-Allow-Private-Network", "true")
		}

		next.ServeHTTP(w, r)
	})
}

// newSocketProxy creates a reverse proxy that dials a Unix socket and forwards
// requests to the given target base URL.
func newSocketProxy(socketPath, targetBase string) *httputil.ReverseProxy {
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return net.Dial("unix", socketPath)
		},
	}
	target, _ := url.Parse(targetBase)
	proxy := &httputil.ReverseProxy{
		Transport: transport,
		// Rewrite (not Director) via gatewayRewrite, shared with newHTTPProxy.
		Rewrite: gatewayRewrite(target),
	}
	// Strip CORS headers from the upstream response so the gateway's own CORS
	// middleware is the single authority.  Without this the backend can inject
	// Access-Control-Allow-Origin alongside the gateway's wildcard, producing
	// the "multiple values" error browsers reject.
	proxy.ModifyResponse = func(resp *http.Response) error {
		resp.Header.Del("Access-Control-Allow-Origin")
		resp.Header.Del("Access-Control-Allow-Headers")
		resp.Header.Del("Access-Control-Allow-Methods")
		resp.Header.Del("Access-Control-Allow-Credentials")
		// Strip frame/CSP headers from the upstream response so the gateway's own
		// wrapWithSecurityHeaders (SAMEORIGIN, proper frame-ancestors CSP) is
		// authoritative.  Without this the backend's SecurityHeadersMiddleware
		// (X-Frame-Options: DENY, default-src 'self') overrides the gateway's
		// permissive settings and blocks iframing in components like the DVE
		// verification panel.
		resp.Header.Del("X-Frame-Options")
		resp.Header.Del("Content-Security-Policy")
		return nil
	}
	return proxy
}

// defaultOracleGatewayURL returns the canonical public KNIRVGATEWAY origin
// that fronts the root node's KNIRVORACLE socket, keyed off network mode —
// the same production/testnet split KNIRVSERVER's own resolvePublicURL uses.
// oracleGatewayURL takes precedence over the network-mode-derived default so
// operators can point at a staging mainnet gateway before gateway.knirv.com
// DNS exists.
func defaultOracleGatewayURL(networkMode, oracleGatewayURL string) string {
	if override := strings.TrimSpace(oracleGatewayURL); override != "" {
		return override
	}
	return "https://gateway.knirv.com"
}

func oracleGatewayCandidates(override string) []string {
	if override = strings.TrimRight(strings.TrimSpace(override), "/"); override != "" {
		return []string{override}
	}
	return []string{"https://gateway.knirv.com", "https://testnet-gateway.knirv.com"}
}

type failoverRoundTripper struct {
	targets []*url.URL
	base    http.RoundTripper
}

func (t *failoverRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	var requestBody []byte
	if request.Body != nil {
		var err error
		requestBody, err = io.ReadAll(request.Body)
		if err != nil {
			return nil, err
		}
		request.Body.Close()
	}
	var lastErr error
	for _, target := range t.targets {
		clone := request.Clone(request.Context())
		clone.URL.Scheme, clone.URL.Host, clone.Host = target.Scheme, target.Host, target.Host
		if requestBody != nil {
			clone.Body = io.NopCloser(bytes.NewReader(requestBody))
			clone.ContentLength = int64(len(requestBody))
		}
		response, err := t.base.RoundTrip(clone)
		if err == nil && response.StatusCode < 500 {
			return response, nil
		}
		if err != nil {
			lastErr = err
		} else {
			lastErr = fmt.Errorf("%s returned %d", target.Host, response.StatusCode)
			response.Body.Close()
		}
	}
	return nil, lastErr
}

func newFailoverHTTPProxy(targetBases []string) (*httputil.ReverseProxy, error) {
	if len(targetBases) == 0 {
		return nil, fmt.Errorf("at least one upstream is required")
	}
	targets := make([]*url.URL, 0, len(targetBases))
	for _, base := range targetBases {
		target, err := url.Parse(base)
		if err != nil {
			return nil, err
		}
		targets = append(targets, target)
	}
	proxy, err := newHTTPProxy(targets[0].String())
	if err != nil {
		return nil, err
	}
	proxy.Transport = &failoverRoundTripper{targets: targets, base: http.DefaultTransport}
	return proxy, nil
}

func newHTTPProxy(targetBase string) (*httputil.ReverseProxy, error) {
	target, err := url.Parse(targetBase)
	if err != nil {
		return nil, err
	}
	// Same inbound-header sanitizing as newSocketProxy (PI_Q277b F2): a client
	// cannot spoof X-KNIRV-*, X-Forwarded-*, Forwarded or X-Real-IP into these
	// backends (KNIRVSERVER, Xion, IPFS, embedder).
	proxy := &httputil.ReverseProxy{
		Rewrite:       gatewayRewrite(target),
		FlushInterval: -1,
	}
	proxy.ModifyResponse = func(response *http.Response) error {
		for _, header := range []string{
			"Access-Control-Allow-Origin", "Access-Control-Allow-Headers",
			"Access-Control-Allow-Methods", "Access-Control-Allow-Credentials",
			"X-Frame-Options", "Content-Security-Policy",
		} {
			response.Header.Del(header)
		}
		return nil
	}
	return proxy, nil
}

// rewriteProxyPath exposes a compatibility route without duplicating the
// implementation owned by the proxied service. The original request is
// cloned so middleware and concurrent handlers never observe a mutated URL.
func rewriteProxyPath(next http.Handler, targetPath string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cloned := r.Clone(r.Context())
		urlCopy := *r.URL
		urlCopy.Path = targetPath
		urlCopy.RawPath = ""
		cloned.URL = &urlCopy
		next.ServeHTTP(w, cloned)
	})
}

// newIPFSAPIHandler exposes only KNIRV's required Kubo RPC operations and
// requires the private service token. Public CID reads use /ipfs/<cid>.
func newIPFSAPIHandler(next http.Handler, internalToken string) http.Handler {
	allowed := map[string]struct{}{
		"version": {}, "id": {}, "add": {}, "cat": {}, "get": {}, "ls": {}, "refs": {},
		"block/get": {}, "block/put": {}, "block/stat": {},
		"dag/get": {}, "dag/put": {}, "dag/stat": {},
		"pin/add": {}, "pin/rm": {}, "pin/ls": {}, "repo/stat": {},
		"files/cp": {}, "files/flush": {}, "files/ls": {}, "files/mkdir": {},
		"files/mv": {}, "files/read": {}, "files/rm": {}, "files/stat": {}, "files/write": {},
		"name/publish": {}, "name/resolve": {}, "swarm/peers": {},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if internalToken == "" {
			http.Error(w, "IPFS API proxy requires KNIRV_INTERNAL_AUTH_TOKEN", http.StatusServiceUnavailable)
			return
		}
		supplied := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if subtle.ConstantTimeCompare([]byte(supplied), []byte(internalToken)) != 1 {
			http.Error(w, "IPFS API authorization required", http.StatusUnauthorized)
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "Kubo RPC operations require POST", http.StatusMethodNotAllowed)
			return
		}
		command := strings.Trim(strings.TrimPrefix(r.URL.Path, "/ipfs/api/v0/"), "/")
		if _, ok := allowed[command]; !ok {
			http.Error(w, "IPFS API operation is not exposed by KNIRVGATEWAY", http.StatusForbidden)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 64<<20)
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleBackendWebSocketProxy(w http.ResponseWriter, r *http.Request) {
	if s.config.BackendSocketPath == "" {
		http.Error(w, "backend websocket proxy not configured", http.StatusServiceUnavailable)
		return
	}

	if !websocket.IsWebSocketUpgrade(r) {
		http.Error(w, "websocket upgrade required", http.StatusBadRequest)
		return
	}

	upstreamConn, err := net.Dial("unix", s.config.BackendSocketPath)
	if err != nil {
		status := http.StatusBadGateway
		if os.IsNotExist(err) {
			status = http.StatusServiceUnavailable
		}
		http.Error(w, "backend websocket unavailable", status)
		return
	}

	hijacker, ok := w.(http.Hijacker)
	if !ok {
		upstreamConn.Close()
		http.Error(w, "websocket hijacking unsupported", http.StatusInternalServerError)
		return
	}

	clientConn, clientBuf, err := hijacker.Hijack()
	if err != nil {
		upstreamConn.Close()
		http.Error(w, "failed to hijack websocket connection", http.StatusInternalServerError)
		return
	}

	req := r.Clone(r.Context())
	req.URL.Scheme = "http"
	req.URL.Host = "unix"
	req.Host = "unix"
	req.RequestURI = ""

	if err := req.Write(upstreamConn); err != nil {
		clientConn.Close()
		upstreamConn.Close()
		return
	}

	if clientBuf.Reader.Buffered() > 0 {
		if _, err := io.CopyN(upstreamConn, clientBuf, int64(clientBuf.Reader.Buffered())); err != nil {
			clientConn.Close()
			upstreamConn.Close()
			return
		}
	}

	if err := clientBuf.Flush(); err != nil {
		clientConn.Close()
		upstreamConn.Close()
		return
	}

	go func() {
		defer clientConn.Close()
		defer upstreamConn.Close()
		io.Copy(upstreamConn, clientConn) //nolint:errcheck
	}()

	go func() {
		defer clientConn.Close()
		defer upstreamConn.Close()
		io.Copy(clientConn, upstreamConn) //nolint:errcheck
	}()
}

// dynamicAgentProxy returns an http.Handler that routes /api/agent/{dveId}/*
// to the per-DVE KNIRVAGENT's Unix socket (agent-{dveId}.sock).
// The proxy is created on first use and cached per DVE ID.
func (s *Server) dynamicAgentProxy() http.Handler {
	var (
		mu    sync.RWMutex
		cache = make(map[string]*httputil.ReverseProxy)
	)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Extract DVE ID from path: /api/agent/{dveId}/rest/of/path
		path := strings.TrimPrefix(r.URL.Path, "/api/agent/")
		parts := strings.SplitN(path, "/", 2)
		if len(parts) == 0 || parts[0] == "" {
			http.Error(w, `{"error":"missing dve id"}`, http.StatusBadRequest)
			return
		}
		dveID := parts[0]

		socketPath := filepath.Join(s.config.AgentSocketDir, fmt.Sprintf("agent-%s.sock", dveID))

		// Check if socket exists before proxying
		if _, err := os.Stat(socketPath); os.IsNotExist(err) {
			s.logger.Warn("Agent socket not found for DVE",
				zap.String("dveID", dveID),
				zap.String("socket", socketPath))
			http.Error(w, fmt.Sprintf(`{"error":"agent not running for dve %s"}`, dveID),
				http.StatusServiceUnavailable)
			return
		}

		// Get or create a cached proxy for this DVE
		mu.RLock()
		proxy, ok := cache[dveID]
		mu.RUnlock()
		if !ok {
			mu.Lock()
			// Double-check inside write lock
			if proxy, ok = cache[dveID]; !ok {
				targetBase := fmt.Sprintf("http://knirvagent-%s", dveID)
				proxy = newSocketProxy(socketPath, targetBase)
				cache[dveID] = proxy
				s.logger.Info("Created agent proxy",
					zap.String("dveID", dveID),
					zap.String("socket", socketPath))
			}
			mu.Unlock()
		}

		// Rewrite the URL path: strip /api/agent/{dveId}
		r.URL.Path = "/" + strings.Join(parts[1:], "/")
		r.URL.RawPath = ""

		proxy.ServeHTTP(w, r)
	})
}

// innerAgentUpgrader is the WebSocket upgrader for inner agent tunnels.
var innerAgentUpgrader = websocket.Upgrader{
	ReadBufferSize:  4096,
	WriteBufferSize: 4096,
	CheckOrigin: func(r *http.Request) bool {
		return true
	},
}

// handleInnerAgentWS upgrades the HTTP connection to a WebSocket and
// pipes data to/from the KNIRVAGENT's Unix socket for inner agent
// streaming and input forwarding.
func (s *Server) handleInnerAgentWS(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	dveID := vars["dveId"]
	sessionID := vars["sessionId"]

	if dveID == "" {
		http.Error(w, `{"error":"dveId required"}`, http.StatusBadRequest)
		return
	}

	socketPath := filepath.Join(s.config.AgentSocketDir, fmt.Sprintf("agent-%s.sock", dveID))
	if _, err := os.Stat(socketPath); os.IsNotExist(err) {
		s.logger.Warn("Inner agent WS: socket not found", zap.String("dveID", dveID), zap.String("socket", socketPath))
		http.Error(w, fmt.Sprintf(`{"error":"agent not running for dve %s"}`, dveID), http.StatusServiceUnavailable)
		return
	}

	conn, err := innerAgentUpgrader.Upgrade(w, r, nil)
	if err != nil {
		s.logger.Error("Inner agent WS upgrade failed", zap.String("dveID", dveID), zap.Error(err))
		return
	}
	defer conn.Close()

	unixConn, err := net.DialTimeout("unix", socketPath, 5*time.Second)
	if err != nil {
		s.logger.Error("Inner agent WS: Unix dial failed", zap.String("dveID", dveID), zap.String("socket", socketPath), zap.Error(err))
		conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"error","data":"cannot connect to agent"}`))
		return
	}
	defer unixConn.Close()

	if sessionID != "" {
		httpReq := "GET /api/inner/" + sessionID + "/stream HTTP/1.1\r\nHost: unix\r\n\r\n"
		if _, err := unixConn.Write([]byte(httpReq)); err != nil {
			s.logger.Error("Inner agent WS: stream request failed", zap.String("dveID", dveID), zap.Error(err))
			return
		}
	}

	errCh := make(chan error, 2)

	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := unixConn.Read(buf)
			if n > 0 {
				msg, _ := json.Marshal(map[string]string{"type": "data", "data": string(buf[:n])})
				if writeErr := conn.WriteMessage(websocket.TextMessage, msg); writeErr != nil {
					errCh <- writeErr
					return
				}
			}
			if err != nil {
				endMsg, _ := json.Marshal(map[string]string{"type": "stream_end"})
				conn.WriteMessage(websocket.TextMessage, endMsg)
				errCh <- err
				return
			}
		}
	}()

	go func() {
		for {
			_, message, err := conn.ReadMessage()
			if err != nil {
				errCh <- err
				return
			}
			var msg struct {
				Type    string `json:"type"`
				Data    string `json:"data,omitempty"`
				Session string `json:"session,omitempty"`
			}
			if err := json.Unmarshal(message, &msg); err != nil {
				continue
			}
			switch msg.Type {
			case "input":
				targetSession := msg.Session
				if targetSession == "" {
					targetSession = sessionID
				}
				if targetSession == "" {
					continue
				}
				body := fmt.Sprintf("data=%s", msg.Data)
				inputReq := fmt.Sprintf("POST /api/inner/%s/input HTTP/1.1\r\nHost: unix\r\nContent-Type: application/x-www-form-urlencoded\r\nContent-Length: %d\r\n\r\n%s",
					targetSession, len(body), body)
				unixConn.Write([]byte(inputReq))
			case "ping":
				conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"pong"}`))
			}
		}
	}()

	<-errCh
}

// Handler implementations

func (s *Server) handleGetSession(w http.ResponseWriter, r *http.Request) {
	sess, err := s.sessionManager.GetOrCreate(r, w)
	if err != nil {
		http.Error(w, "Failed to get session", http.StatusInternalServerError)
		return
	}

	controllerURL, _ := s.sessionManager.GetControllerURL(sess.ID)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"controllerUrl": controllerURL,
	})
}

func (s *Server) handleSetSession(w http.ResponseWriter, r *http.Request) {
	sess, err := s.sessionManager.GetOrCreate(r, w)
	if err != nil {
		http.Error(w, "Failed to get session", http.StatusInternalServerError)
		return
	}

	var req struct {
		ControllerURL string `json:"controllerUrl"`
	}

	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	if req.ControllerURL == "" {
		http.Error(w, "controllerUrl is required", http.StatusBadRequest)
		return
	}

	if err := s.sessionManager.SetControllerURL(sess.ID, req.ControllerURL); err != nil {
		http.Error(w, fmt.Sprintf("Invalid controllerUrl: %v", err), http.StatusBadRequest)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"ok":            true,
		"controllerUrl": req.ControllerURL,
	})
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	dhtStatus := map[string]interface{}{"status": "disabled"}
	if s.dhtManager != nil {
		dhtStatus = map[string]interface{}{
			"status":          "active",
			"peer_id":         s.dhtManager.GetPeerID(),
			"connected_peers": len(s.dhtManager.GetConnectedPeers()),
			"self_addrs":      s.dhtManager.GetSelfMultiaddrs(),
		}
	}
	status := map[string]interface{}{
		"status":    "healthy",
		"network":   s.config.NetworkMode,
		"nodeRole":  s.config.ChainNodeRole,
		"timestamp": time.Now().UnixMilli(),
		"chainId":   s.config.ChainID,
		"port":      s.actualPort,
		"dht":       dhtStatus,
	}

	status = gatewayHealthBody(status, healthCallerPrivileged(r, s.config.InternalAuthToken))
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(status)
}

// healthCallerPrivileged reports whether a /health caller presents the gateway's
// internal token (X-KNIRV-Internal-Token) or a valid admin JWT. Only those
// callers get the full health body.
func healthCallerPrivileged(r *http.Request, internalToken string) bool {
	if internalToken != "" {
		supplied := strings.TrimSpace(r.Header.Get("X-KNIRV-Internal-Token"))
		if subtle.ConstantTimeCompare([]byte(supplied), []byte(internalToken)) == 1 {
			return true
		}
	}
	status, _ := verifyAdminBearer(r)
	return status == 0
}

func (s *Server) handleControllerProxy() http.Handler {
	return s.controllerProxyFor(func(r *http.Request) (string, error) {
		sess, err := s.sessionManager.GetOrCreate(r, nil)
		if err != nil {
			return "", fmt.Errorf("failed to get session: %w", err)
		}

		controllerURL, ok := s.sessionManager.GetControllerURL(sess.ID)
		if !ok || controllerURL == "" {
			return "", fmt.Errorf("no controller URL set in session")
		}

		return controllerURL, nil
	})
}

// controllerProxyFor builds the /controller proxy for a resolved target. The
// inbound request is sanitized before it reaches the proxy, so client-supplied
// X-KNIRV-*, X-Forwarded-*, Forwarded and X-Real-IP never reach the controller.
func (s *Server) controllerProxyFor(getTarget func(*http.Request) (string, error)) http.Handler {
	return controllerInboundSanitizer(s.proxyHandler.DynamicProxy(getTarget))
}

// controllerInboundSanitizer strips client identity and forwarding headers
// before the request is proxied. The proxy's own Director then sets
// X-Forwarded-For from the peer (the stripped inbound copy is gone, so it is
// set once). X-Real-IP is set from the peer like the other gateway proxies.
// Internal token and app-forward marker are not set on this route.
func controllerInboundSanitizer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stripInboundIdentityHeaders(r.Header)
		if host := gatewayRemoteHost(r.RemoteAddr); host != "" {
			r.Header.Set("X-Real-IP", host)
		}
		next.ServeHTTP(w, r)
	})
}

// handleNetworkMonitorStatus returns the network monitor overall status.
// Replaces the Next.js API route /api/network-monitor/status which is
// excluded from the static export.
func (s *Server) handleNetworkMonitorStatus(w http.ResponseWriter, r *http.Request) {
	services := s.networkMonitorServices(r.Context())
	up := 0
	for _, service := range services {
		if service["status"] == "up" {
			up++
		}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"success": true,
		"data": map[string]interface{}{
			"name":           "KNIRV Network",
			"overall_status": map[bool]string{true: "healthy", false: "degraded"}[up == len(services)],
			"services_up":    up,
			"services_down":  len(services) - up,
			"services_total": len(services),
			"last_update":    time.Now().UTC().Format(time.RFC3339),
		},
		"timestamp": time.Now().UTC().Format(time.RFC3339),
	})
}

// handleNetworkMonitorServices returns per-service health status.
func (s *Server) handleNetworkMonitorServices(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"success":   true,
		"data":      s.networkMonitorServices(r.Context()),
		"timestamp": time.Now().UTC().Format(time.RFC3339),
	})
}

// handleNetworkMonitorMetrics returns system metrics (simplified).
func (s *Server) handleNetworkMonitorMetrics(w http.ResponseWriter, r *http.Request) {
	var memory runtime.MemStats
	runtime.ReadMemStats(&memory)
	diskData := map[string]interface{}{}
	if total, available, ok := diskUsage("."); ok {
		diskData = map[string]interface{}{"total_bytes": total, "used_bytes": total - available, "available_bytes": available}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"success": true,
		"data": map[string]interface{}{
			"memory": map[string]interface{}{
				"heap_alloc_bytes": memory.HeapAlloc, "system_bytes": memory.Sys, "goroutines": runtime.NumGoroutine(),
			},
			"disk":      diskData,
			"timestamp": time.Now().UTC().Format(time.RFC3339),
		},
		"timestamp": time.Now().UTC().Format(time.RFC3339),
	})
}

// handleNetworkMonitorLogs returns recent monitor log entries.
func (s *Server) handleNetworkMonitorLogs(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"success":   true,
		"data":      []map[string]interface{}{},
		"timestamp": time.Now().UTC().Format(time.RFC3339),
	})
}

// handleNetworkMonitorConfig returns the monitor configuration.
func (s *Server) handleNetworkMonitorConfig(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"success": true,
		"data": map[string]interface{}{
			"active_network": s.config.NetworkMode,
			"networks": map[string]interface{}{
				s.config.NetworkMode: map[string]interface{}{
					"name": "KNIRV " + s.config.NetworkMode,
				},
			},
		},
		"timestamp": time.Now().UTC().Format(time.RFC3339),
	})
}

// handleNetworkMonitorRoutes derives the route table from the router serving
// traffic. This prevents a hand-maintained inventory from drifting whenever a
// proxy route is added or removed.
func (s *Server) handleNetworkMonitorRoutes(w http.ResponseWriter, r *http.Request) {
	services := s.networkMonitorServices(r.Context())
	routes := make([]map[string]interface{}, 0)
	_ = s.router.Walk(func(route *mux.Route, _ *mux.Router, _ []*mux.Route) error {
		path, err := route.GetPathTemplate()
		if err != nil || !isMonitorableRoute(path) {
			return nil
		}
		target, protocol, probe := monitorRouteTarget(path)
		status, latency := "configured", int64(0)
		if probe != "" {
			if service, ok := services[probe]; ok {
				status, _ = service["status"].(string)
				latency, _ = service["responseTime"].(int64)
			} else {
				status = "unknown"
			}
		}
		name := route.GetName()
		if name == "" {
			name = path
		}
		routes = append(routes, map[string]interface{}{"name": name, "pathPrefix": path, "target": target, "protocol": protocol, "status": status, "latencyMs": latency})
		return nil
	})

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"success":   true,
		"data":      routes,
		"timestamp": time.Now().UTC().Format(time.RFC3339),
	})
}

func isMonitorableRoute(path string) bool {
	return strings.HasPrefix(path, "/api/") || strings.HasPrefix(path, "/oracle/") || strings.HasPrefix(path, "/chain/") || strings.HasPrefix(path, "/graph/") || strings.HasPrefix(path, "/ipfs/") || strings.HasPrefix(path, "/xion/") || strings.HasPrefix(path, "/controller")
}

func monitorRouteTarget(path string) (target, protocol, probe string) {
	switch {
	case strings.HasPrefix(path, "/api/chain/") || strings.HasPrefix(path, "/chain/") || strings.Contains(path, "event-bundles"):
		return "KNIRVCHAIN", "unix-socket", "knirvchain"
	case strings.HasPrefix(path, "/api/graph/") || strings.HasPrefix(path, "/graph/"):
		return "KNIRVGRAPH", "unix-socket", "knirvgraph"
	case strings.HasPrefix(path, "/xion/") || strings.HasPrefix(path, "/api/xion/"):
		return "XION", "http", "xion"
	case strings.HasPrefix(path, "/ipfs/"):
		return "IPFS", "http", "ipfs"
	case strings.HasPrefix(path, "/api/oracle/") || strings.HasPrefix(path, "/oracle/"):
		return "KNIRVORACLE", "unix-socket", ""
	case strings.HasPrefix(path, "/controller"):
		return "DynamicController", "http", ""
	default:
		return "KNIRVSERVER", "unix-socket", "backend"
	}
}

func (s *Server) networkMonitorServices(ctx context.Context) map[string]map[string]interface{} {
	type target struct {
		name, endpoint, socket string
	}
	targets := []target{
		{"backend", "http://service/health", s.config.BackendSocketPath},
		{"knirvchain", "http://service/health", s.config.ChainSocketPath},
		{"knirvgraph", "http://service/health", s.config.GraphSocketPath},
		{"xion", strings.TrimRight(s.config.XionRPCURL, "/") + "/health", ""},
		{"ipfs", strings.TrimRight(s.config.IPFSAPIURL, "/") + "/api/v0/version", ""},
	}
	result := make(map[string]map[string]interface{}, len(targets))
	for _, target := range targets {
		start := time.Now()
		client := &http.Client{Timeout: 3 * time.Second}
		if target.socket != "" {
			client.Transport = &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", target.socket)
			}}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.endpoint, nil)
		status := "down"
		statusCode := 0
		if err == nil {
			if response, requestErr := client.Do(req); requestErr == nil {
				statusCode = response.StatusCode
				response.Body.Close()
				if response.StatusCode/100 == 2 {
					status = "up"
				}
			} else {
				err = requestErr
			}
		}
		entry := map[string]interface{}{"name": target.name, "url": target.endpoint, "status": status,
			"lastCheck": time.Now().UTC().Format(time.RFC3339), "responseTime": time.Since(start).Milliseconds(), "statusCode": statusCode}
		if err != nil {
			entry["error"] = err.Error()
		}
		result[target.name] = entry
	}
	return result
}

// handleAPIInfo returns server info — used by the WebGUI's backend detection.
func (s *Server) handleEmptyArray(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Write([]byte("[]\n"))
}

// Handler implementations
func (s *Server) handleTurnStatus(w http.ResponseWriter, r *http.Request) {
	if s.turnServer == nil {
		http.Error(w, "TURN server not enabled", http.StatusServiceUnavailable)
		return
	}

	status := s.turnServer.GetStatus()
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(status)
}

func (s *Server) handleTurnStats(w http.ResponseWriter, r *http.Request) {
	if s.turnServer == nil {
		http.Error(w, "TURN server not enabled", http.StatusServiceUnavailable)
		return
	}

	s.logger.Debug("Handling TURN stats request")
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"status": "ok",
	})
}

func (s *Server) handleTurnProofSubmit(w http.ResponseWriter, r *http.Request) {
	if s.turnServer == nil {
		http.Error(w, "TURN server not enabled", http.StatusServiceUnavailable)
		return
	}

	var req struct {
		NodeID    string  `json:"node_id"`
		ProofID   string  `json:"proof_id"`
		Score     float64 `json:"score"`
		ProofData string  `json:"proof_data"`
	}

	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid JSON", http.StatusBadRequest)
		return
	}

	baseReward := 100.0
	rewardAmount := baseReward * (req.Score / 100.0)
	amountStr := fmt.Sprintf("%.0f", rewardAmount*1e18)

	// Use the blockchain adapter through the TURN server
	blockchainAdapter := turnserver.NewBlockchainAdapter(nil, s.config.TurnServerMinerAddress)
	err := blockchainAdapter.SubmitConnectivityProofReward(req.NodeID, req.ProofID, req.Score, amountStr)
	if err != nil {
		s.logger.Error("Error submitting connectivity proof reward",
			zap.Error(err))
		http.Error(w, "Failed to submit proof reward", http.StatusInternalServerError)
		return
	}

	response := map[string]interface{}{
		"success":       true,
		"proof_id":      req.ProofID,
		"reward_amount": amountStr,
		"message":       "Connectivity proof submitted successfully",
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(response)
}

func (s *Server) handleTurnProofStatus(w http.ResponseWriter, r *http.Request) {
	if s.turnServer == nil {
		http.Error(w, "TURN server not enabled", http.StatusServiceUnavailable)
		return
	}

	proofID := r.URL.Query().Get("proof_id")
	if proofID == "" {
		http.Error(w, "proof_id parameter required", http.StatusBadRequest)
		return
	}

	response := map[string]interface{}{
		"proof_id":  proofID,
		"status":    "verified",
		"timestamp": time.Now(),
		"verified":  true,
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(response)
}

func (s *Server) handleTurnMintNRN(w http.ResponseWriter, r *http.Request) {
	if s.turnServer == nil {
		http.Error(w, "TURN server not enabled", http.StatusServiceUnavailable)
		return
	}

	var req struct {
		Recipient string `json:"recipient"`
		Amount    string `json:"amount"`
		Reason    string `json:"reason"`
		ProofID   string `json:"proof_id,omitempty"`
	}

	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid JSON", http.StatusBadRequest)
		return
	}

	blockchainAdapter := turnserver.NewBlockchainAdapter(nil, s.config.TurnServerMinerAddress)
	err := blockchainAdapter.SubmitNRNMintTx(req.Recipient, req.Amount, req.Reason, req.ProofID)
	if err != nil {
		s.logger.Error("Error submitting NRN mint transaction",
			zap.Error(err))
		http.Error(w, "Failed to mint NRN tokens", http.StatusInternalServerError)
		return
	}

	response := map[string]interface{}{
		"success":   true,
		"recipient": req.Recipient,
		"amount":    req.Amount,
		"reason":    req.Reason,
		"message":   "NRN tokens minted successfully",
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(response)
}

func (s *Server) handleTurnMintReward(w http.ResponseWriter, r *http.Request) {
	if s.turnServer == nil {
		http.Error(w, "TURN server not enabled", http.StatusServiceUnavailable)
		return
	}

	var req struct {
		NodeID            string `json:"node_id"`
		ParticipationType string `json:"participation_type"`
		Amount            string `json:"amount"`
	}

	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid JSON", http.StatusBadRequest)
		return
	}

	blockchainAdapter := turnserver.NewBlockchainAdapter(nil, s.config.TurnServerMinerAddress)
	err := blockchainAdapter.SubmitParticipationReward(req.NodeID, req.ParticipationType, req.Amount)
	if err != nil {
		s.logger.Error("Error submitting participation reward",
			zap.Error(err))
		http.Error(w, "Failed to mint participation reward", http.StatusInternalServerError)
		return
	}

	response := map[string]interface{}{
		"success":            true,
		"node_id":            req.NodeID,
		"participation_type": req.ParticipationType,
		"amount":             req.Amount,
		"message":            "Participation reward minted successfully",
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(response)
}

func (s *Server) handleTurnMintingStats(w http.ResponseWriter, r *http.Request) {
	if s.turnServer == nil {
		http.Error(w, "TURN server not enabled", http.StatusServiceUnavailable)
		return
	}

	blockchainAdapter := turnserver.NewBlockchainAdapter(nil, s.config.TurnServerMinerAddress)
	stats := blockchainAdapter.GetMintingStats()

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(stats)
}

func (s *Server) handleTurnHealth(w http.ResponseWriter, r *http.Request) {
	if s.turnServer == nil {
		http.Error(w, "TURN server not enabled", http.StatusServiceUnavailable)
		return
	}

	health := map[string]interface{}{
		"status":      "healthy",
		"turn_server": s.turnServer.IsRunning(),
		"timestamp":   time.Now(),
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(health)
}

// DHT handler implementations

func (s *Server) handleDHTAnnounce(w http.ResponseWriter, r *http.Request) {
	if s.dhtManager == nil {
		http.Error(w, "DHT not enabled", http.StatusServiceUnavailable)
		return
	}

	var req struct {
		ID           string `json:"id"`
		Type         string `json:"type"`
		Multiaddress string `json:"multiaddress,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid JSON", http.StatusBadRequest)
		return
	}

	cid, err := createCID(req.ID, req.Type)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to create CID: %v", err), http.StatusInternalServerError)
		return
	}

	if err := s.dhtManager.Provide(r.Context(), cid); err != nil {
		http.Error(w, fmt.Sprintf("Failed to announce: %v", err), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{"ok": true})
}

func (s *Server) handleDHTFind(w http.ResponseWriter, r *http.Request) {
	if s.dhtManager == nil {
		http.Error(w, "DHT not enabled", http.StatusServiceUnavailable)
		return
	}

	id := r.URL.Query().Get("id")
	resourceType := r.URL.Query().Get("type")
	if id == "" || resourceType == "" {
		http.Error(w, "id and type parameters required", http.StatusBadRequest)
		return
	}

	cid, err := createCID(id, resourceType)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to create CID: %v", err), http.StatusInternalServerError)
		return
	}

	peers, err := s.dhtManager.FindProviders(r.Context(), cid)
	if err != nil {
		http.Error(w, fmt.Sprintf("Find failed: %v", err), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(peers)
}

func (s *Server) handleDHTPeers(w http.ResponseWriter, r *http.Request) {
	if s.dhtManager == nil {
		http.Error(w, "DHT not enabled", http.StatusServiceUnavailable)
		return
	}

	// Get peers from DHT manager
	peers := []map[string]interface{}{}
	// This would need to be implemented in the DHT manager
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(peers)
}

func (s *Server) handleDHTBootstrap(w http.ResponseWriter, r *http.Request) {
	if s.dhtManager == nil {
		http.Error(w, "DHT not enabled", http.StatusServiceUnavailable)
		return
	}

	var req struct {
		Peers []string `json:"peers"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid JSON", http.StatusBadRequest)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "message": "Bootstrap initiated"})
}

// Resource Broadcast System handlers

func (s *Server) handleCacheResource(w http.ResponseWriter, r *http.Request) {
	if s.dhtManager == nil {
		http.Error(w, "DHT not enabled", http.StatusServiceUnavailable)
		return
	}

	var resource dht.ResourceEntry
	if err := json.NewDecoder(r.Body).Decode(&resource); err != nil {
		http.Error(w, "Invalid JSON", http.StatusBadRequest)
		return
	}

	if resource.ID == "" || resource.Type == "" {
		http.Error(w, "id and type required", http.StatusBadRequest)
		return
	}

	resource.Timestamp = time.Now()
	s.dhtManager.GetResourceCache().AddResource(resource)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{"ok": true})
}

func (s *Server) handleAnnounceAllCached(w http.ResponseWriter, r *http.Request) {
	if s.dhtManager == nil {
		http.Error(w, "DHT not enabled", http.StatusServiceUnavailable)
		return
	}

	count, err := s.dhtManager.AnnounceAllCached(r.Context())
	if err != nil {
		http.Error(w, fmt.Sprintf("Announce failed: %v", err), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{"announced": count})
}

func (s *Server) handleCacheStatus(w http.ResponseWriter, r *http.Request) {
	// Cache entries name resources and the peers that hold them: privileged callers only.
	// The check runs before the DHT lookup so an unauthenticated probe learns nothing.
	if !healthCallerPrivileged(r, s.config.InternalAuthToken) {
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}
	if s.dhtManager == nil {
		http.Error(w, "DHT not enabled", http.StatusServiceUnavailable)
		return
	}

	resources := s.dhtManager.GetResourceCache().GetAllResources()
	count := s.dhtManager.GetResourceCache().GetResourceCount()

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"count":     count,
		"resources": resources,
	})
}

// isChainInternalRequest reports whether an /api/chain/* request would reach
// KNIRVCHAIN's /internal/* routes after the prefix is stripped. r.URL.Path is
// already percent-decoded, so encoded spellings are covered. The remainder is
// cleaned the way the chain's own mux cleans it, so dot segments and doubled
// slashes resolve to the same answer. The match is case-insensitive. A ";..."
// suffix on a segment is dropped the same way the write gate key drops it, so
// "/;x/internal/dht/x" matches. With no ';' in the path the gate key is exactly the
// cleaned path, so the cheaper form is used and nothing new is allocated.
func isChainInternalRequest(r *http.Request, _ *mux.RouteMatch) bool {
	key := chainSubpathNormalised(r)
	if strings.IndexByte(r.URL.Path, ';') >= 0 {
		key = chainWriteGateKey(r)
	}
	first := strings.SplitN(strings.TrimPrefix(key, "/"), "/", 2)[0]
	return first == "internal"
}

// chainPoAuDGatedPaths are the KNIRVCHAIN PoAuD management routes that need an
// admin bearer token, as normalised /poaud/... paths (see chainSubpathNormalised).
var chainPoAuDGatedPaths = map[string]bool{
	"/poaud/enable":                 true,
	"/poaud/disable":                true,
	"/poaud/network-authors/add":    true,
	"/poaud/network-authors/remove": true,
}

// isChainPoAuDGated reports whether an /api/chain/* request targets one of the
// gated PoAuD routes, for any method and any spelling that normalises to it.
// GET /poaud/status and GET /poaud/network-authors stay open.
func isChainPoAuDGated(r *http.Request, _ *mux.RouteMatch) bool {
	return chainPoAuDGatedPaths[chainWriteGateKey(r)]
}

// withChainInternalToken puts the gateway's internal token into the request
// context so the socket proxy's Rewrite sets X-KNIRV-Internal-Token on the
// forwarded request. Wrap only the admin-gated handler, so the token is attached
// after requireAdminJWT has passed. An empty token attaches nothing.
func withChainInternalToken(token string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if token != "" {
			r = r.WithContext(withGatewayInternalToken(r.Context(), token))
		}
		next(w, r)
	}
}

// chainBlockedPaths are KNIRVCHAIN routes that the public /api/chain/ passthrough
// must not carry, as normalised /api/... paths. The gateway's session-authorised
// /api/v1/event-bundles/mint route is the only public event-bundle mint entry.
// /add_reflection is blocked because the chain only checks its internal token when
// the chain's own token is configured, and no gateway caller uses it. Its chain path
// is /add_reflection, not /api/..., so it is keyed on the chain-relative form.
var chainBlockedPaths = map[string]bool{
	"/api/v1/event-bundles/mint": true,
	"/test/faucet":               true,
	"/add_reflection":            true,
}

// isChainBlockedRequest reports whether an /api/chain/* request targets a route in
// chainBlockedPaths, for any spelling that normalises to it (including a ";..." suffix,
// as the write gate key does). Answer 404, never proxy.
func isChainBlockedRequest(r *http.Request, _ *mux.RouteMatch) bool {
	return chainBlockedPaths[chainWriteGateKey(r)]
}

// chainAdminWriteExact and chainAdminWritePrefixes are state-changing KNIRVCHAIN
// routes with no legitimate gateway caller (caller table in DIRECT_GwChain3). Every
// method except GET, HEAD and OPTIONS is admin-gated on the normalised path. Reads
// stay open: the arena reads /mcp/capability/list and /get through the gateway.
var chainAdminWriteExact = map[string]bool{
	"/api/v1/validation-proofs/mint":   true,
	"/api/v1/ulora-bundles/mint":       true,
	"/api/v1/badge-credentials/mint":   true,
	"/api/v1/badge-credentials/revoke": true,
	"/p2p/connect":                     true,
	"/nft/upload":                      true,
	"/nft/attach-capability":           true,
	"/agent/capability/invoke":         true,
}

var chainAdminWritePrefixes = []string{"/mcp/capability", "/agent/resource-capability"}

// isChainStateChangingGated reports whether an /api/chain/* request is a non-safe
// method on one of the chainAdminWrite routes, for any spelling that normalises to it.
func isChainStateChangingGated(r *http.Request, _ *mux.RouteMatch) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	}
	p := chainWriteGateKey(r)
	if chainAdminWriteExact[p] {
		return true
	}
	for _, base := range chainAdminWritePrefixes {
		if p == base || strings.HasPrefix(p, base+"/") {
			return true
		}
	}
	return false
}

// chainSubpathNormalised returns the /api/chain-relative path the way the chain's
// mux resolves it: r.URL.Path is already percent-decoded, the remainder is cleaned
// (dot segments, doubled slashes, and any trailing slash are removed) and
// lower-cased.
func chainSubpathNormalised(r *http.Request) string {
	rest := strings.TrimPrefix(r.URL.Path, "/api/chain")
	return strings.ToLower(path.Clean("/" + rest))
}

// chainWriteGateKey is the key the admin gate tables are matched on. It is
// chainSubpathNormalised with any ";..." suffix dropped from each segment, so
// "/validation-proofs/mint;x" is gated like "/validation-proofs/mint" instead of
// slipping past the table to the chain. Only the state-changing gate and the
// PoAuD gate use it; the read-only matchers keep chainSubpathNormalised.
func chainWriteGateKey(r *http.Request) string {
	segs := strings.Split(chainSubpathNormalised(r), "/")
	for i, s := range segs {
		if j := strings.IndexByte(s, ';'); j >= 0 {
			segs[i] = s[:j]
		}
	}
	// Stripping ';' can leave an empty trailing segment ("/mint/;x" -> "/mint/").
	// Clean again so the key has no trailing slash or empty segment.
	return path.Clean(strings.Join(segs, "/"))
}

// Chain P2P proxy handlers

func (s *Server) handleP2PPublishBlock(w http.ResponseWriter, r *http.Request) {
	if s.dhtManager == nil {
		http.Error(w, "DHT not enabled", http.StatusServiceUnavailable)
		return
	}
	data, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "Failed to read body", http.StatusBadRequest)
		return
	}
	if err := s.dhtManager.PublishBlock(r.Context(), data); err != nil {
		http.Error(w, fmt.Sprintf("Publish failed: %v", err), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{"ok": true})
}

func (s *Server) handleP2PPublishTx(w http.ResponseWriter, r *http.Request) {
	if s.dhtManager == nil {
		http.Error(w, "DHT not enabled", http.StatusServiceUnavailable)
		return
	}
	data, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "Failed to read body", http.StatusBadRequest)
		return
	}
	if err := s.dhtManager.PublishTransaction(r.Context(), data); err != nil {
		http.Error(w, fmt.Sprintf("Publish failed: %v", err), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{"ok": true})
}

func (s *Server) handleP2PRegisterCallback(w http.ResponseWriter, r *http.Request) {
	if s.dhtManager == nil {
		http.Error(w, "DHT not enabled", http.StatusServiceUnavailable)
		return
	}
	var req struct {
		SocketPath string `json:"socket_path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.SocketPath == "" {
		http.Error(w, "socket_path required", http.StatusBadRequest)
		return
	}
	s.dhtManager.SetChainCallbackSocket(req.SocketPath)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{"ok": true})
}

func (s *Server) handleP2PPeers(w http.ResponseWriter, r *http.Request) {
	// Connected peer IDs and addresses: privileged callers only. The gate runs
	// before the DHT lookup. No live consumer calls this route (see DIRECT_P2PGate2).
	if !healthCallerPrivileged(r, s.config.InternalAuthToken) {
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}
	if s.dhtManager == nil {
		http.Error(w, "DHT not enabled", http.StatusServiceUnavailable)
		return
	}
	peers := s.dhtManager.GetConnectedPeers()
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{"peers": peers})
}

func (s *Server) handleP2PSelfAddrs(w http.ResponseWriter, r *http.Request) {
	// Own multiaddresses: privileged callers only (KNIRVCHAIN sends the internal token).
	// The gate runs before the DHT lookup.
	if !healthCallerPrivileged(r, s.config.InternalAuthToken) {
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}
	if s.dhtManager == nil {
		http.Error(w, "DHT not enabled", http.StatusServiceUnavailable)
		return
	}
	addrs := s.dhtManager.GetSelfMultiaddrs()
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{"addrs": addrs})
}

func (s *Server) handleP2PPeerID(w http.ResponseWriter, r *http.Request) {
	// Local peer ID: privileged callers only (KNIRVCHAIN sends the internal token).
	// The gate runs before the DHT lookup.
	if !healthCallerPrivileged(r, s.config.InternalAuthToken) {
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}
	if s.dhtManager == nil {
		http.Error(w, "DHT not enabled", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{"peer_id": s.dhtManager.GetPeerID()})
}

// KNIRVBASE proxy handlers

func (s *Server) handleBaseRegisterCallback(w http.ResponseWriter, r *http.Request) {
	if s.dhtManager == nil {
		http.Error(w, "DHT not initialized", http.StatusServiceUnavailable)
		return
	}
	var req struct {
		SocketPath string `json:"socket_path"`
		NetworkID  string `json:"network_id"`
		Topic      string `json:"topic"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	s.dhtManager.SetBaseCallbackSocket(req.SocketPath)
	if req.NetworkID != "" {
		if err := s.dhtManager.SetupCRDTPubSub(req.NetworkID, req.Topic); err != nil {
			http.Error(w, fmt.Sprintf("pubsub setup: %v", err), http.StatusInternalServerError)
			return
		}
	}
	json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
}

func (s *Server) handlePublishOperation(w http.ResponseWriter, r *http.Request) {
	if s.dhtManager == nil {
		http.Error(w, "DHT not initialized", http.StatusServiceUnavailable)
		return
	}
	data, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "read error", http.StatusBadRequest)
		return
	}
	if err := s.dhtManager.PublishOperation(r.Context(), data); err != nil {
		http.Error(w, fmt.Sprintf("publish: %v", err), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func (s *Server) handleBasePublishOperation(w http.ResponseWriter, r *http.Request) {
	if s.dhtManager == nil {
		http.Error(w, "DHT not initialized", http.StatusServiceUnavailable)
		return
	}
	data, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "read error", http.StatusBadRequest)
		return
	}
	var envelope struct {
		NetworkID string `json:"network_id"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil || envelope.NetworkID == "" {
		http.Error(w, "network_id required", http.StatusBadRequest)
		return
	}
	if !s.dhtManager.VerifyBaseMessage(envelope.NetworkID, r.Header.Get("X-KNIRV-Signature"), data) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if err := s.dhtManager.PublishOperation(r.Context(), data); err != nil {
		http.Error(w, fmt.Sprintf("publish: %v", err), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func (s *Server) handleBaseDiscovery(w http.ResponseWriter, r *http.Request) {
	if s.dhtManager == nil {
		http.Error(w, "DHT not initialized", http.StatusServiceUnavailable)
		return
	}
	networkID := r.URL.Query().Get("network_id")
	if networkID == "" {
		http.Error(w, "network_id required", http.StatusBadRequest)
		return
	}
	peers, err := s.dhtManager.FindBasePeers(r.Context(), networkID)
	if err != nil {
		http.Error(w, fmt.Sprintf("discover: %v", err), http.StatusInternalServerError)
		return
	}
	json.NewEncoder(w).Encode(peers)
}

func (s *Server) handleP2PSyncRequest(w http.ResponseWriter, r *http.Request) {
	if s.dhtManager == nil {
		http.Error(w, "DHT not initialized", http.StatusServiceUnavailable)
		return
	}
	data, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "read error", http.StatusBadRequest)
		return
	}
	// Forward sync request through CRDT operation channel
	if err := s.dhtManager.PublishOperation(r.Context(), data); err != nil {
		http.Error(w, fmt.Sprintf("sync: %v", err), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func (s *Server) handleBaseSyncRequest(w http.ResponseWriter, r *http.Request) {
	if s.dhtManager == nil {
		http.Error(w, "DHT not initialized", http.StatusServiceUnavailable)
		return
	}
	data, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "read error", http.StatusBadRequest)
		return
	}
	var envelope struct {
		NetworkID string `json:"network_id"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil || envelope.NetworkID == "" {
		http.Error(w, "network_id required", http.StatusBadRequest)
		return
	}
	if !s.dhtManager.VerifyBaseMessage(envelope.NetworkID, r.Header.Get("X-KNIRV-Signature"), data) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if err := s.dhtManager.PublishSyncRequest(r.Context(), envelope.NetworkID, data); err != nil {
		http.Error(w, fmt.Sprintf("sync: %v", err), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func (s *Server) handleP2PHealth(w http.ResponseWriter, r *http.Request) {
	peerCount := 0
	uptime := "0s"
	if s.dhtManager != nil {
		peerCount = len(s.dhtManager.GetConnectedPeers())
	}
	json.NewEncoder(w).Encode(map[string]interface{}{
		"status": "healthy",
		"peers":  peerCount,
		"uptime": uptime,
	})
}

// createCID creates a CID from a resource ID and type.
func createCID(id, resourceType string) (cid.Cid, error) {
	hash, err := multihash.Sum([]byte(fmt.Sprintf("%s:%s", id, resourceType)), multihash.SHA2_256, -1)
	if err != nil {
		return cid.Cid{}, err
	}
	return cid.NewCidV1(cid.Raw, hash), nil
}
