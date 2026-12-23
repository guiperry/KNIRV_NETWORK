package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"

	"mcp_engine/internal/api"
	"mcp_engine/internal/config"
	"mcp_engine/internal/configwriter"
	"mcp_engine/internal/database"
	"mcp_engine/internal/installation"
	"mcp_engine/internal/lifecycle"
	"mcp_engine/internal/mcpserver"
	"mcp_engine/internal/monitoring"
	"mcp_engine/internal/paths"
	"mcp_engine/internal/registry"
	"mcp_engine/internal/terminal"
)

// defaultPort is the API port when --port is not given. The client passes --port;
// MCP_ENGINE_PORT is the env fallback, and 9801 is the default (E23). ports.config
// is not read by this binary and has been removed.
func defaultPort() string {
	if p := os.Getenv("MCP_ENGINE_PORT"); p != "" {
		return p
	}
	return "9801"
}

func main() {
	port := flag.String("port", defaultPort(), "API server port (E23: client passes --port)")
	listen := flag.String("listen", api.DefaultListenHost, "address the API binds to (E2: loopback by default)")
	token := flag.String("token", "", "API bearer token (default: $MCPENGINE_TOKEN, else a generated token in the data dir)")
	dataDir := flag.String("data-dir", "", "data directory for all app state (E8; default: the per-user app data dir)")
	selfRegister := flag.Bool("self-register", false, "on start, write this binary into agent configs (E4: off by default)")
	mcpMode := flag.Bool("mcp-server", false, "Run as an MCP server over stdio")
	flag.Parse()

	if *mcpMode {
		reg := registry.NewMCPRegistryService()
		if err := reg.SyncWithGitHub(context.Background()); err != nil {
			log.Printf("Warning: initial registry sync failed: %v", err)
		}
		// E18: stdio mode builds the semantic index when it is missing too.
		reg.EnsureEmbeddingIndex()
		mcp := mcpserver.NewServer(reg)
		mcp.Run()
		return
	}

	if *dataDir != "" {
		paths.SetDataDirOverride(*dataDir)
	}

	if err := paths.EnsureAppDataDirs(); err != nil {
		log.Printf("Warning: could not create app data directories: %v", err)
	}

	appDir, err := paths.GetAppDataDir()
	if err != nil {
		log.Fatalf("Cannot resolve data directory: %v", err)
	}

	tok, tokSource, err := api.ResolveToken(envOr(*token, os.Getenv("MCPENGINE_TOKEN")), appDir)
	if err != nil {
		log.Fatalf("Cannot set up API token: %v", err)
	}

	db, err := database.NewDatabase()
	if err != nil {
		log.Printf("Warning: database initialization failed (continuing without persistence): %v", err)
	} else {
		defer db.Close()
	}

	// Service lifetime: install and start work runs under this context, which is
	// cancelled on exit, not under an HTTP request (E9).
	lifetime, stopLifetime := context.WithCancel(context.Background())
	defer stopLifetime()

	registrySvc := registry.NewMCPRegistryService()

	// Install progress streams to the terminal WebSocket (E17).
	sessions := terminal.NewSessionManager()

	installationSvc := installation.NewMCPInstallationService(registrySvc)
	installationSvc.SetLifetime(lifetime)
	installationSvc.SetProgressSink(sessions)

	lifecycleSvc := lifecycle.NewMCPLifecycleService(registrySvc, installationSvc)
	lifecycleSvc.SetLifetime(lifetime)

	// Install and run state survive a restart (E11).
	if db != nil {
		if err := installationSvc.SetStateStore(db); err != nil {
			log.Printf("Warning: install state not restored: %v", err)
		}
		if err := lifecycleSvc.SetStateStore(db); err != nil {
			log.Printf("Warning: run state not restored: %v", err)
		}
	}

	monitoringSvc := monitoring.NewMCPMonitoringService(registrySvc, lifecycleSvc)

	configSvc := config.NewMCPConfigService(registrySvc)

	discoverySvc := configwriter.NewAgentDiscoveryService()
	discoverySvc.DiscoverAll()

	configWriterSvc := configwriter.NewConfigWriterService(discoverySvc, appDir)

	registrySvc.Start(lifetime)

	// E12: the health monitor runs for the life of the service and stops on
	// shutdown, when lifetime is cancelled.
	lifecycleSvc.Start(lifetime)

	binaryPath, _ := os.Executable()
	svr := api.NewServer(
		registrySvc,
		installationSvc,
		lifecycleSvc,
		monitoringSvc,
		configSvc,
		configWriterSvc,
		binaryPath,
		*port,
	)
	svr.Configure(tok, *listen, *selfRegister)
	svr.UseTerminal(sessions)

	fmt.Fprintf(os.Stderr, "MCP Engine v0.1.0\n")
	fmt.Fprintf(os.Stderr, "API server listening on http://%s:%s\n", *listen, *port)
	fmt.Fprintf(os.Stderr, "API bearer token: %s\n", tokSource)
	fmt.Fprintf(os.Stderr, "Press Ctrl+C to stop\n")

	if err := svr.Start(); err != nil {
		log.Fatalf("Failed to start server: %v", err)
	}

	if *selfRegister {
		svr.SelfRegister()
	}
	svr.WaitForShutdown()
}

func envOr(flagValue, env string) string {
	if flagValue != "" {
		return flagValue
	}
	return env
}
