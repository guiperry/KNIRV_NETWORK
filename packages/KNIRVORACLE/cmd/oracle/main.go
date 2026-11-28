package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/knirvcorp/knirvoracle/internal/oracle"
	"github.com/knirvcorp/knirvoracle/internal/oracle/actuarial"
	"github.com/knirvcorp/knirvoracle/internal/oracle/chainverify"
	"github.com/knirvcorp/knirvoracle/internal/oracle/routes"
	"go.uber.org/zap"
)

var (
	socketPath     = flag.String("socket", oracleLegacyPublicSocket, "Unix socket path (public listener, proxied by KNIRVGATEWAY)")
	internalSocket = flag.String("internal-socket", oracleLegacyInternalSocket, "Internal unix socket path (internal-only routes such as verifiers/register)")
	dataDir        = flag.String("data-dir", "", "Oracle data directory")
	configFile     = flag.String("config", "", "Config file path")
)

const (
	oracleLegacyPublicSocket   = "/var/run/knirv/oracle.sock"
	oracleLegacyInternalSocket = "/var/run/knirv/oracle-internal.sock"
	oracleSocketDirName        = "sockets"
	oraclePublicSocketName     = "oracle.sock"
	oracleInternalSocketName   = "oracle-internal.sock"
	oracleInternalSocketEnv    = "ORACLE_INTERNAL_SOCKET_PATH"
	oraclePublicSocketEnv      = "ORACLE_SOCKET_PATH"
)

// Version information (set by build flags)
var (
	Version   = "dev"
	BuildTime = "unknown"
	GitCommit = "unknown"
)

func main() {
	flag.Parse()

	fmt.Printf("KNIRVORACLE v%s (built %s, commit %s)\n", Version, BuildTime, GitCommit)

	if *configFile != "" {
		log.Printf("Config file specified: %s (loading from file not yet implemented)", *configFile)
	}
	if *dataDir != "" {
		if err := os.Setenv("ORACLE_DATA_DIR", *dataDir); err != nil {
			log.Fatalf("Failed to set ORACLE_DATA_DIR: %v", err)
		}
	}

	resolvedSocketPath, err := resolveSocketPath(*socketPath)
	if err != nil {
		log.Fatalf("Failed to resolve oracle socket path: %v", err)
	}
	*socketPath = resolvedSocketPath

	logger, err := zap.NewProduction()
	if err != nil {
		log.Fatalf("Failed to create logger: %v", err)
	}

	oracleInst, err := initOracleForMode(logger)
	if err != nil {
		log.Fatalf("Failed to initialize Oracle: %v", err)
	}
	if oracleInst == nil {
		log.Println("Oracle not activated")
		return
	}

	socketDir := filepath.Dir(*socketPath)
	if err := ensureOracleSocketDir(socketDir); err != nil {
		log.Fatalf("Failed to create socket directory: %v", err)
	}

	if err := os.Remove(*socketPath); err != nil && !os.IsNotExist(err) {
		log.Printf("Warning: failed to remove existing socket: %v", err)
	}

	listener, err := net.Listen("unix", *socketPath)
	if err != nil {
		log.Fatalf("Failed to create socket listener: %v", err)
	}
	if err := setOracleSocketPermissions(*socketPath); err != nil {
		log.Printf("Warning: failed to set socket permissions: %v", err)
	}

	log.Printf("Oracle listening on %s", *socketPath)

	mux := http.NewServeMux()
	oracleRoutes := routes.NewOracleRoutes(oracleInst, logger)
	oracleRoutes.RegisterRoutes(mux)
	mux.HandleFunc("/health", handleHealth(oracleInst))

	// Actuarial syndicate settlement payouts: the only path allowed to
	// disburse NRN for a syndicate settlement, gated on a verified
	// SETTLEMENT_COMMIT proof from KNIRVCHAIN (see internal/oracle/actuarial).
	chainVerifyURL := os.Getenv("ORACLE_CHAIN_VERIFY_URL")
	actuarialHandler := actuarial.NewHandler(oracleInst, chainverify.NewClient(chainVerifyURL), logger)
	mux.HandleFunc("/oracle/v3/actuarial/settlements/payout", actuarialHandler.HandleSettlementPayout)

	server := &http.Server{Handler: routes.Guard(oracleInst.Mode(), mux)}

	if err := oracleInst.Start(); err != nil {
		log.Fatalf("Failed to start Oracle: %v", err)
	}

	log.Println("Oracle services started — tunnel managed by KNIRVGATEWAY")

	go func() {
		if err := server.Serve(listener); err != nil && err != http.ErrServerClosed {
			log.Fatalf("HTTP server error: %v", err)
		}
	}()

	// Internal listener: serves ONLY internal-only routes (e.g. verifiers/
	// register) on a separate unix socket reachable by the node's own
	// supervisor and KNIRVGATEWAY's internal forwarding — never by a public
	// client (DEC-1 rule 2 — not publicly exposed).
	internalMux := http.NewServeMux()
	oracleRoutes.RegisterInternalRoutes(internalMux)
	resolvedInternalSocket, err := resolveOracleSocketPath(*internalSocket, oracleInternalSocketEnv, oracleInternalSocketName, oracleLegacyInternalSocket)
	if err != nil {
		log.Fatalf("Failed to resolve internal socket path: %v", err)
	}
	if err := ensureOracleSocketDir(filepath.Dir(resolvedInternalSocket)); err != nil {
		log.Fatalf("Failed to create internal socket directory: %v", err)
	}
	if err := os.Remove(resolvedInternalSocket); err != nil && !os.IsNotExist(err) {
		log.Printf("Warning: failed to remove existing internal socket: %v", err)
	}
	internalListener, err := net.Listen("unix", resolvedInternalSocket)
	if err != nil {
		log.Fatalf("Failed to create internal socket listener: %v", err)
	}
	if err := setOracleSocketPermissions(resolvedInternalSocket); err != nil {
		log.Printf("Warning: failed to set internal socket permissions: %v", err)
	}
	log.Printf("Oracle internal routes listening on %s", resolvedInternalSocket)
	internalServer := &http.Server{Handler: internalMux}
	go func() {
		if err := internalServer.Serve(internalListener); err != nil && err != http.ErrServerClosed {
			log.Fatalf("Internal HTTP server error: %v", err)
		}
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	<-sigCh

	log.Println("Shutting down Oracle...")

	if err := oracleInst.Stop(); err != nil {
		log.Printf("Error stopping Oracle: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	server.Shutdown(ctx)
	listener.Close()
}

func resolveSocketPath(currentFlag string) (string, error) {
	return resolveOracleSocketPath(currentFlag, oraclePublicSocketEnv, oraclePublicSocketName, oracleLegacyPublicSocket)
}

// resolveOracleSocketPath is the single source of truth for Oracle socket paths.
// The legacy /var/run/knirv defaults are no longer used as live paths: they only
// identify an untouched flag so the env override or the shared app-data socket
// directory can win. Both public and internal sockets live in <app-data>/sockets.
func resolveOracleSocketPath(currentFlag, envName, name, legacy string) (string, error) {
	if flagPath := strings.TrimSpace(currentFlag); flagPath != "" && flagPath != legacy {
		return flagPath, nil
	}
	if envPath := strings.TrimSpace(os.Getenv(envName)); envPath != "" {
		return envPath, nil
	}
	appDataDir, err := getOSAppDataDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(appDataDir, oracleSocketDirName, name), nil
}

// ensureOracleSocketDir creates the socket directory with mode 0700 when this
// code creates it. An existing directory is shared with the other services'
// sockets (arena, agent-control, backend), so its mode is left as it is.
func ensureOracleSocketDir(dir string) error {
	info, err := os.Stat(dir)
	switch {
	case err == nil:
		if !info.IsDir() {
			return fmt.Errorf("socket path %s exists and is not a directory", dir)
		}
		return nil
	case !os.IsNotExist(err):
		return err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	return os.Chmod(dir, 0700)
}

func setOracleSocketPermissions(path string) error {
	return os.Chmod(path, 0600)
}

func handleHealth(o *oracle.Oracle) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"healthy","oracle":"active","version":"` + Version + `"}`))
	}
}
