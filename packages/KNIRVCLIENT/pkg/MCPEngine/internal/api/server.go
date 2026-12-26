package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"mcp_engine/internal/capabilities"
	"mcp_engine/internal/config"
	"mcp_engine/internal/configwriter"
	"mcp_engine/internal/inference"
	"mcp_engine/internal/installation"
	"mcp_engine/internal/lifecycle"
	"mcp_engine/internal/monitoring"
	"mcp_engine/internal/registry"
	"mcp_engine/internal/terminal"

	"github.com/gorilla/mux"
)

func defaultEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

type Server struct {
	Router         *mux.Router
	httpServer     *http.Server
	registry       *registry.MCPRegistryService
	installation   *installation.MCPInstallationService
	lifecycle      *lifecycle.MCPLifecycleService
	monitoring     *monitoring.MCPMonitoringService
	config         *config.MCPConfigService
	configWriter   *configwriter.ConfigWriterService
	analyzeHandler *inference.AnalyzeHandler
	wsHub          *WebSocketHub
	port           string
	binaryPath     string
	token          string
	listenHost     string
	selfRegister   bool
}

func NewServer(
	reg *registry.MCPRegistryService,
	install *installation.MCPInstallationService,
	lc *lifecycle.MCPLifecycleService,
	mon *monitoring.MCPMonitoringService,
	cfg *config.MCPConfigService,
	cw *configwriter.ConfigWriterService,
	binaryPath string,
	port string,
) *Server {
	githubToken := defaultEnv("GITHUB_TOKEN", "")
	deepseekKey := defaultEnv("DEEPSEEK_API_KEY", "")
	geminiKey := defaultEnv("GEMINI_API_KEY", "")

	fetcher := inference.NewGitHubFetcher(githubToken)
	llmAgent := inference.NewLLMAgent(deepseekKey, geminiKey)
	planCache := inference.NewPlanCache()
	ah := inference.NewAnalyzeHandler(fetcher, llmAgent, planCache)

	s := &Server{
		Router:         mux.NewRouter(),
		registry:       reg,
		installation:   install,
		lifecycle:      lc,
		monitoring:     mon,
		config:         cfg,
		configWriter:   cw,
		analyzeHandler: ah,
		wsHub:          NewWebSocketHub(),
		port:           port,
		binaryPath:     binaryPath,
	}

	cw.SetPlanSource(planFromRegistry(reg))

	s.registerRoutes()
	return s
}

// planFromRegistry builds a server's installation plan from its stored registry
// entry, so REST registration never writes a default command (E15).
func planFromRegistry(reg *registry.MCPRegistryService) func(string) (*inference.InstallationPlan, error) {
	return func(serverID string) (*inference.InstallationPlan, error) {
		srv, err := reg.GetServerByID(serverID)
		if err != nil {
			return nil, err
		}
		fields := strings.Fields(srv.RunCommand)
		if len(fields) == 0 {
			return nil, fmt.Errorf("server %s has no run command", serverID)
		}
		return &inference.InstallationPlan{
			RepoURL:    srv.Repository,
			ServerName: srv.Name,
			MCPConfig: inference.MCPConfigSpec{
				Command: fields[0],
				Args:    fields[1:],
			},
		}, nil
	}
}

// UseTerminal mounts the install-terminal WebSocket for sessions (E17). It runs
// behind the same bearer-token and same-origin checks as every other route.
func (s *Server) UseTerminal(sessions *terminal.SessionManager) {
	hub := terminal.NewWebSocketHub(sessions)
	hub.RegisterHandlers(s.Router)
}

// Configure sets the security settings before Start: the bearer token (E1), the
// listen host (E2), and whether first-run self-registration is allowed (E4).
func (s *Server) Configure(token, listenHost string, selfRegister bool) {
	s.token = token
	s.listenHost = listenHost
	s.selfRegister = selfRegister
}

// authMiddleware requires the bearer token on every API and WebSocket route (E1).
// This client serves no GUI, so there is no static shell to exempt (E20).
func (s *Server) authMiddleware(next http.Handler) http.Handler {
	return requireToken(s.token, next)
}

// registerRoutes mounts the API. Lifecycle routes come before the registry's:
// gorilla matches in registration order, and registry's GET /servers/{id} would
// otherwise shadow GET /servers/running (E14).
func (s *Server) registerRoutes() {
	s.Router.Use(sameOriginCORS)
	s.Router.Use(loggingMiddleware)
	s.Router.Use(s.authMiddleware)

	s.lifecycle.RegisterHandlers(s.Router)
	s.registry.RegisterHandlers(s.Router)
	s.installation.RegisterHandlers(s.Router)
	s.monitoring.RegisterHandlers(s.Router)
	s.config.RegisterHandlers(s.Router)
	s.configWriter.RegisterHandlers(s.Router)
	s.analyzeHandler.RegisterHandlers(s.Router)
	s.analyzeHandler.RegisterPlanHandler(s.Router, s.repoForServer)
	capabilities.NewHandler(s.probeTargetForServer).RegisterHandlers(s.Router)
	s.wsHub.RegisterHandlers(s.Router)
}

func (s *Server) Start() error {
	go s.wsHub.Run()

	s.httpServer = &http.Server{
		Addr:         listenAddr(s.listenHost, s.port),
		Handler:      s.Router,
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 15 * time.Second,
		IdleTimeout:  60 * time.Second,
	}

	go func() {
		log.Printf("MCP Engine API server starting on %s", s.httpServer.Addr)
		if err := s.httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("Server failed: %v", err)
		}
	}()

	return nil
}

func (s *Server) WaitForShutdown() {
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit

	log.Println("Shutting down server...")

	s.httpServer.Close()
}

func (s *Server) SelfRegister() {
	if !s.selfRegister {
		// Off by default: an explicit --self-register is the only way to write
		// into other agents' configs (E4).
		return
	}
	if s.binaryPath == "" {
		return
	}

	markerDir, err := os.UserCacheDir()
	if err != nil {
		return
	}
	markerPath := filepath.Join(markerDir, "mcp-engine", ".self-registered")
	if _, err := os.Stat(markerPath); err == nil {
		return
	}

	plan := &inference.InstallationPlan{
		RepoURL:    "https://github.com/anomalyco/opencode",
		ServerName: "mcp-engine",
		MCPConfig: inference.MCPConfigSpec{
			Command: s.binaryPath,
			Args:    []string{"--mcp-server"},
		},
	}

	results, err := s.configWriter.RegisterServer(context.Background(), "mcp-engine", plan, nil, nil)
	if err != nil {
		log.Printf("Self-registration failed: %v", err)
		return
	}

	for _, r := range results {
		if r.Success {
			log.Printf("Self-registered mcp-engine with %s (%s)", r.AgentName, r.ConfigPath)
		}
	}

	os.MkdirAll(filepath.Dir(markerPath), 0755)
	os.WriteFile(markerPath, []byte("registered"), 0644)
}

func (s *Server) Close() error {
	if s.httpServer != nil {
		return s.httpServer.Close()
	}
	return nil
}

func loggingMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		// Path only: the WebSocket ?token= must not reach the log.
		log.Printf("%s %s %s", r.Method, r.URL.Path, time.Since(start))
		next.ServeHTTP(w, r)
	})
}

func jsonResponse(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func jsonError(w http.ResponseWriter, status int, message string) {
	jsonResponse(w, status, map[string]string{"error": message})
}

// repoForServer resolves a registry server id to its repository URL (plan route).
func (s *Server) repoForServer(id string) (string, bool) {
	server, err := s.registry.GetServerByID(id)
	if err != nil {
		return "", false
	}
	return server.Repository, true
}

// probeTargetForServer resolves what the capability probe starts: the command
// the lifecycle runs, with the server's configured environment added.
func (s *Server) probeTargetForServer(id string) (capabilities.Target, error) {
	server, err := s.registry.GetServerByID(id)
	if err != nil {
		return capabilities.Target{}, capabilities.ErrServerNotFound
	}
	command, args := s.lifecycle.CommandFor(server)
	if command == "" {
		return capabilities.Target{}, capabilities.ErrNoCommand
	}
	target := capabilities.Target{Command: command, Args: args}
	if cfg, err := s.config.GetServerConfig(id); err == nil {
		for name, value := range cfg.Environment {
			target.Env = append(target.Env, name+"="+value)
		}
	}
	return target, nil
}
