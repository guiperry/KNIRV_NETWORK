// Package launcher owns KNIRV-SERVER process orchestration.
//
// CI sets KNIRV_REQUIRE_GATEWAY_LINK=1 so the tunnel-token gateway link tests fail, not skip, when the
// KNIRVGATEWAY source is absent (see tunnel_token_gateway_link_test.go).
package launcher

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"mime"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	knirvgraph "KNIRVGRAPH"
	knirvagent "github.com/KNIRV/KNIRV_NETWORK/KNIRVAGENT"
	knirvoracle "github.com/KNIRV/KNIRV_NETWORK/KNIRVORACLE"
	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"github.com/guiperry/knirv-sdk-go/noderole"
	"github.com/spf13/viper"
	"github.com/subosito/gotenv"
	"go.uber.org/zap"
	"knirv-server/internal/bootkey"
	dveevidence "knirv-server/internal/dveevidence"
	"knirv-server/internal/enroll"
	"knirv-server/internal/knirvbao"
	"knirv-server/internal/knirvproof"
	"knirv-server/internal/monitor"
	"knirv-server/internal/pidstop"
	"knirv-server/internal/progress"
	"knirv-server/internal/proofledger"
	"knirv-server/internal/tlsprovider"
	"knirv-server/internal/updater"
	"knirv-server/internal/vlmserver"
	"knirv-server/pkg/embedded"
	embeddedbao "knirv-server/pkg/embedded/knirvbao"
	"knirv-server/pkg/embedded/validationchain"
	"knirv-server/pkg/embedded/validationchain/checkpoint"
	"knirvulora"
)

// Assets are embedded by the executable and injected into the launcher. Keeping
// embedding in package main lets the executable retain ownership of its build
// inputs while allowing the orchestration code to be independently tested.
type Assets struct {
	Frontend      fs.FS
	BackendBinary []byte
	ConfigFiles   fs.FS
	Version       string
	BuildTime     string
	GitCommit     string
}

var (
	embeddedFiles fs.FS
	backendBinary []byte
	configFiles   fs.FS
	Version       = "dev"
	BuildTime     = "unknown"
	GitCommit     = "unknown"
)

// defaultSystemAppDataDir and defaultSystemConfigDir are vars so tests can point
// them at directories they control; production always uses the system locations.
var (
	defaultSystemAppDataDir = "/var/lib/knirvserver"
	defaultSystemConfigDir  = "/etc/knirv-server"
)

// Config represents the application configuration
type Config struct {
	Host                  string   `mapstructure:"host"`
	Port                  int      `mapstructure:"port"`
	BackendPort           int      `mapstructure:"backend_port"`
	BackendSocket         string   `mapstructure:"backend_socket"`
	GatewayPort           int      `mapstructure:"gateway_port"`
	GatewaySocket         string   `mapstructure:"gateway_socket"`
	LogLevel              string   `mapstructure:"log_level"`
	Testnet               bool     `mapstructure:"testnet"`
	ProofStoreDir         string   `mapstructure:"proof_store_dir"`
	ProofLedgerDir        string   `mapstructure:"proof_ledger_dir"`
	ProofMaxObjectBytes   int64    `mapstructure:"proof_max_object_bytes"`
	ProofRequiredReplicas int      `mapstructure:"proof_required_replicas"`
	ProofReplicaDirs      []string `mapstructure:"proof_replica_dirs"`
	ProofValidatorID      string   `mapstructure:"proof_validator_id"`
	ProofChainSocket      string   `mapstructure:"proof_chain_socket"`
	// AutoStartModels is command-line only. When -models is set, the wrapper
	// forwards the flag to the embedded backend so it starts the KNIRVMODELS
	// ASIC driver (hasher-host, which deploys/manages hasher-server) during
	// initialization. This is independent of AutoStartPipeline: the driver
	// can run without the data pipeline, and (given an already-running
	// driver) the pipeline can be started without this flag.
	AutoStartModels bool
	// AutoStartPipeline is command-line only. When -pipeline is set, the
	// wrapper forwards the flag to the embedded backend so it starts the
	// KNIRVMODELS data pipeline (data-connector through data-trainer) during
	// initialization. The pipeline needs a running ASIC driver to use real
	// hardware - pair this with -models, or rely on a driver started some
	// other way - but starting it is a decision independent of AutoStartModels.
	AutoStartPipeline bool
	// AutoStartDirect is command-line only. When -direct is set alongside
	// -models, the wrapper forwards it to the embedded backend so that
	// knirvmodels starts in direct ASIC mode (skips CGMiner, drives the ASIC
	// directly over raw USB). Requires -models to take effect.
	AutoStartDirect bool
	// AutoStartDirectJitter opts the direct driver into ASIC jitter hashing.
	AutoStartDirectJitter bool
	// AutoStartLlama turns on local inference: the model harness (Colibri first, with
	// llama.cpp as the fallback on a Colibri failure) and the MiniCPM vision server. On
	// by default; -no-llama or llama.enabled: false turns it off.
	AutoStartLlama bool
	// Llama is ordinary operational configuration. Model locations are not
	// secrets and must never be sourced from root.key.
	Llama   LlamaConfig   `mapstructure:"llama"`
	Secrets SecretsConfig `mapstructure:"secrets"`
	// NetworkMode is "testnet" (default), "production", "development", or
	// "enterprise" — set from the -prod / -dev / -ent flags (or environment),
	// not sourced from the config YAML itself.
	NetworkMode string
	// Enterprise identifies the Enterprise subscription deployment class. It is
	// intentionally distinct from the KNIRV main-network production class.
	Enterprise bool
	// UserIDTag is the DNS-safe user identity suffix used by devnet and enterprise.
	UserIDTag string
	// Domain is the base domain for every public hostname KNIRVSERVER derives
	// (gateway., testnet-gateway., devnet-<tag>., enterprise-<tag>.). It is
	// read from the config file's top-level `domain` key and defaults to
	// defaultPublicDomain when unset.
	Domain string `mapstructure:"domain"`
}

// defaultPublicDomain is used when the config file does not set `domain`.
const defaultPublicDomain = "knirv.com"

// publicDomain returns the configured base domain, normalized to lowercase
// with no surrounding whitespace or dots, or defaultPublicDomain if unset.
func publicDomain(cfg *Config) string {
	domain := strings.Trim(strings.ToLower(strings.TrimSpace(cfg.Domain)), ".")
	if domain == "" {
		return defaultPublicDomain
	}
	return domain
}

// LlamaConfig controls the embedded local inference service through the same
// YAML configuration mechanism as the rest of KNIRVSERVER.
type LlamaConfig struct {
	Enabled   bool   `mapstructure:"enabled"`
	ModelURL  string `mapstructure:"model_url"`
	ModelName string `mapstructure:"model_name"`
	ModelPath string `mapstructure:"model_path"`
	Parallel  int    `mapstructure:"parallel"`
	CtxSize   int    `mapstructure:"ctx_size"`
	Threads   int    `mapstructure:"threads"`
}

func normalizeUserIDTag(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	var tag strings.Builder
	lastWasHyphen := false
	for _, r := range value {
		valid := r >= 'a' && r <= 'z' || r >= '0' && r <= '9'
		if valid {
			tag.WriteRune(r)
			lastWasHyphen = false
			continue
		}
		if tag.Len() > 0 && !lastWasHyphen {
			tag.WriteByte('-')
			lastWasHyphen = true
		}
	}
	normalized := strings.Trim(tag.String(), "-")
	// enterprise- is the longest hostname prefix (11 bytes), leaving 52 bytes
	// for the tag within the DNS label's 63-byte limit.
	if len(normalized) > 52 {
		normalized = strings.TrimRight(normalized[:52], "-")
	}
	return normalized
}

// resolvePublicURL returns the single public origin shared by backend_server,
// KNIRVGATEWAY, and cloudflared. An explicit deployment value always wins.
func resolvePublicURL(cfg *Config) (string, error) {
	if configured := strings.TrimRight(strings.TrimSpace(os.Getenv("KNIRV_PUBLIC_URL")), "/"); configured != "" {
		return configured, nil
	}

	tag := normalizeUserIDTag(cfg.UserIDTag)
	domain := publicDomain(cfg)
	if cfg.Enterprise {
		if tag == "" {
			return "", fmt.Errorf("enterprise mode requires -user-id-tag or KNIRV_USER_ID_TAG")
		}
		return fmt.Sprintf("https://enterprise-%s.%s", tag, domain), nil
	}

	switch strings.ToLower(strings.TrimSpace(cfg.NetworkMode)) {
	case "production", "prod", "mainnet":
		return "https://gateway." + domain, nil
	case "development", "dev", "devnet":
		if tag == "" {
			return "", fmt.Errorf("development mode requires -user-id-tag or KNIRV_USER_ID_TAG")
		}
		return fmt.Sprintf("https://devnet-%s.%s", tag, domain), nil
	default:
		return "https://testnet-gateway." + domain, nil
	}
}

// EmbeddedFS wraps the embedded filesystem for serving static files
type EmbeddedFS struct {
	files fs.FS
}

// NewEmbeddedFS creates a new embedded filesystem
func NewEmbeddedFS() (*EmbeddedFS, error) {
	return &EmbeddedFS{
		files: embeddedFiles,
	}, nil
}

// ServeHTTP implements http.Handler for serving embedded files
func (efs *EmbeddedFS) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := spaExportPath(r.URL.Path)

	// Build candidate paths to try in priority order.
	// Next.js static export with trailingSlash:true produces directory/index.html files,
	// so directory-style paths (ending in / or lacking an extension) must check index.html first.
	var candidates []string
	base := filepath.Base(path)
	hasExt := strings.Contains(base, ".") && !strings.HasSuffix(path, "/")

	if path == "" || strings.HasSuffix(path, "/") {
		// Root or explicit directory request
		candidates = append(candidates,
			"frontend/out/"+path+"index.html",
		)
	} else if hasExt {
		// Direct file with extension
		candidates = append(candidates,
			"frontend/out/"+path,
		)
	} else {
		// No extension — could be a Next.js route (e.g. "login", "menu")
		candidates = append(candidates,
			"frontend/out/"+path+"/index.html",
			"frontend/out/"+path+".html",
		)
	}
	// Always fall back to SPA root for client-side routing
	candidates = append(candidates, "frontend/out/index.html")

	var file fs.File
	var resolvedPath string
	for _, candidate := range candidates {
		f, err := efs.files.Open(candidate)
		if err != nil {
			continue
		}
		stat, err := f.Stat()
		if err != nil || stat.IsDir() {
			f.Close()
			continue
		}
		file = f
		resolvedPath = candidate
		break
	}

	if file == nil {
		http.NotFound(w, r)
		return
	}
	defer file.Close()

	stat, err := file.Stat()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	// Set content type based on resolved file extension
	ext := filepath.Ext(resolvedPath)

	// Service worker must always be revalidated so Chrome picks up updates
	if strings.HasSuffix(resolvedPath, "service-worker.js") {
		w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
		w.Header().Set("Service-Worker-Allowed", "/")
	}

	switch ext {
	case ".html":
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
	case ".css":
		w.Header().Set("Content-Type", "text/css")
	case ".js":
		w.Header().Set("Content-Type", "application/javascript")
	case ".json":
		if strings.HasSuffix(resolvedPath, "manifest.json") {
			w.Header().Set("Content-Type", "application/manifest+json; charset=utf-8")
		} else {
			w.Header().Set("Content-Type", "application/json")
		}
	case ".png":
		w.Header().Set("Content-Type", "image/png")
	case ".jpg", ".jpeg":
		w.Header().Set("Content-Type", "image/jpeg")
	case ".gif":
		w.Header().Set("Content-Type", "image/gif")
	case ".svg":
		w.Header().Set("Content-Type", "image/svg+xml")
	case ".ico":
		w.Header().Set("Content-Type", "image/x-icon")
	case ".woff2":
		w.Header().Set("Content-Type", "font/woff2")
	case ".woff":
		w.Header().Set("Content-Type", "font/woff")
	}

	http.ServeContent(w, r, stat.Name(), stat.ModTime(), file.(io.ReadSeeker))
}

// ServerApp represents the main application
type ServerApp struct {
	config                   *Config
	router                   *gin.Engine
	server                   *http.Server
	agentControl             *AgentControlServer
	dveIngest                *dveevidence.IngestService
	dveRoutes                *gin.Engine
	proofService             *knirvproof.Service
	proofRoutes              *gin.Engine
	proofLedger              *proofledger.Ledger
	proofLedgerRoutes        *gin.Engine
	internalAuthToken        string
	proofValidatorPrivateKey string
	backendCmd               *exec.Cmd
	vlm                      *vlmserver.Supervisor
	vlmCancel                context.CancelFunc
	ipfsCmd                  *exec.Cmd
	xionCmd                  *exec.Cmd
	backendPath              string
	uloraManager             *knirvulora.Manager
	knirvGraphManager        *knirvgraph.Manager
	tempDir                  string
	upd                      *updater.Updater
	monitor                  *monitor.Service
	bao                      baoManager
	// oracleManager is the production 8.6 Oracle failover Manager, constructed via
	// NewOracleManager (which injects the real AppRolePromoter) in startOpenBao. The
	// failover service drives CONFIRMED/RECLAIMED transitions through it; a bare
	// knirvoracle.NewManager would leave a nil promoter and failover would silently
	// no-op.
	oracleManager  *knirvoracle.Manager
	roleResolution atomic.Pointer[noderole.Resolution]
	// rootPrivateKeyHex holds the decrypted root-owner key in process memory only.
	// It is never written to env vars, args, files, or logs. Used by the root
	// tx-chain registry-record publisher (design rev 2).
	rootPrivateKeyHex string
}

// ipfsSwarmAddressesJSON is the IPFS swarm listen set: loopback only, off 4001 (audit row 18).
const ipfsSwarmAddressesJSON = `["/ip4/127.0.0.1/tcp/4101","/ip4/127.0.0.1/udp/4101/quic-v1"]`

func (app *ServerApp) startIPFS(ctx context.Context) error {
	binary, err := resolveOfficialBinary(ctx, "IPFS_BINARY_PATH", "ipfs", "ipfs/kubo")
	if err != nil {
		return fmt.Errorf("resolve IPFS binary: %w", err)
	}
	appDataDir, err := getAppDataDir()
	if err != nil {
		return err
	}
	ipfsPath := strings.TrimSpace(os.Getenv("IPFS_PATH"))
	if ipfsPath == "" {
		ipfsPath = filepath.Join(appDataDir, "ipfs")
	}
	env := ipfsChildEnv(ipfsPath)
	// A daemon that survived an earlier boot (possibly bound to a public 4001 swarm)
	// keeps the repo lock. Config writes do not reach it, so refuse instead of
	// starting a second one. This server never signals a process it did not start.
	held, err := ipfsRepoLockHeld(ipfsPath)
	if err != nil {
		return fmt.Errorf("check IPFS repo lock: %w", err)
	}
	if held {
		return fmt.Errorf("IPFS repo %s is locked by a running ipfs daemon; refusing to start another (stop that daemon, then restart)", ipfsPath)
	}
	run := func(args ...string) error {
		cmd := newChildCmd(ctx, env, binary, args...)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("ipfs %s: %w", strings.Join(args, " "), err)
		}
		return nil
	}
	if _, err := os.Stat(filepath.Join(ipfsPath, "config")); os.IsNotExist(err) {
		if err := run("init", "--profile=server"); err != nil {
			return err
		}
	}
	for _, setting := range [][2]string{{"Addresses.API", "/ip4/127.0.0.1/tcp/5001"}, {"Addresses.Gateway", "/ip4/127.0.0.1/tcp/8081"}} {
		if err := run("config", setting[0], setting[1]); err != nil {
			return err
		}
	}
	// Port rule (audit row 18): the swarm stays on loopback, off the Kubo default
	// 0.0.0.0/:: 4001 (which also collides with the backend libp2p host), and the
	// relay transport is off.
	if err := run("config", "--json", "Addresses.Swarm", ipfsSwarmAddressesJSON); err != nil {
		return err
	}
	// Clear any hand-set public announce list left in an existing repo, and turn off
	// the relay service (not only the relay transport).
	for _, args := range [][]string{
		{"config", "--json", "Addresses.Announce", "[]"},
		{"config", "--json", "Addresses.AppendAnnounce", "[]"},
		{"config", "--bool", "Swarm.RelayService.Enabled", "false"},
	} {
		if err := run(args...); err != nil {
			return err
		}
	}
	if err := run("config", "--bool", "Swarm.Transports.Network.Relay", "false"); err != nil {
		return err
	}
	cmd := newChildCmd(ctx, env, binary, "daemon", "--migrate=true")
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start IPFS daemon: %w", err)
	}
	app.ipfsCmd = cmd
	go func() {
		if err := cmd.Wait(); err != nil && ctx.Err() == nil {
			log.Printf("IPFS daemon exited: %v", err)
		}
	}()
	log.Printf("IPFS daemon started (API 127.0.0.1:5001, gateway 127.0.0.1:8081)")
	return nil
}

// ipfsRepoLockHeld reports whether another process holds the Kubo repo lock
// (<repo>/repo.lock, flock). The probe takes and releases the lock itself and never
// signals a process. A missing repo.lock means no daemon holds the repo.
func ipfsRepoLockHeld(ipfsPath string) (bool, error) {
	lockPath := filepath.Join(ipfsPath, "repo.lock")
	if _, err := os.Stat(lockPath); os.IsNotExist(err) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	f, err := os.OpenFile(lockPath, os.O_RDWR, 0)
	if err != nil {
		return false, err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return true, nil
		}
		return false, err
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false, nil
}

func (app *ServerApp) startXion(ctx context.Context) error {
	binary, err := resolveOfficialBinary(ctx, "XION_BINARY_PATH", "xiond", "burnt-labs/xion")
	if err != nil {
		return fmt.Errorf("resolve Xion binary: %w", err)
	}
	home := strings.TrimSpace(os.Getenv("XION_HOME"))
	if home == "" {
		appDataDir, err := getAppDataDir()
		if err != nil {
			return fmt.Errorf("resolve Xion data directory: %w", err)
		}
		home = filepath.Join(appDataDir, "xion")
	}
	chainID := strings.TrimSpace(os.Getenv("XION_CHAIN_ID"))
	if chainID == "" {
		switch strings.ToLower(strings.TrimSpace(app.config.NetworkMode)) {
		case "production", "prod", "mainnet":
			chainID = "xion-mainnet-1"
		case "development", "dev", "devnet", "local":
			chainID = "xion-local-testnet-1"
		default:
			chainID = "xion-testnet-2"
		}
	}
	if err := os.MkdirAll(home, 0700); err != nil {
		return fmt.Errorf("create Xion home: %w", err)
	}
	configDir := filepath.Join(home, "config")
	genesisPath := filepath.Join(configDir, "genesis.json")
	if _, err := os.Stat(configDir); os.IsNotExist(err) {
		initCmd := newChildCmd(ctx, xionChildEnv(), binary, "init", "knirvserver", "--home", home, "--chain-id", chainID)
		initCmd.Stdout, initCmd.Stderr = os.Stdout, os.Stderr
		initCmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := initCmd.Run(); err != nil {
			return fmt.Errorf("initialize Xion home: %w", err)
		}
	}
	if _, err := os.Stat(genesisPath); os.IsNotExist(err) {
		if chainID == "xion-local-testnet-1" {
			return fmt.Errorf("local Xion genesis is missing at %s; initialize it with xiond add-genesis-account/gentx/collect-gentxs", genesisPath)
		}
		genesisURL := strings.TrimSpace(os.Getenv("XION_GENESIS_URL"))
		if genesisURL == "" {
			if chainID == "xion-mainnet-1" {
				genesisURL = "https://raw.githubusercontent.com/burnt-labs/burnt-networks/main/mainnet/xion-mainnet-1/genesis.json"
			} else if chainID == "xion-testnet-2" {
				genesisURL = "https://raw.githubusercontent.com/burnt-labs/xion-testnet-2/config/genesis.json"
			}
		}
		if genesisURL == "" {
			return fmt.Errorf("no genesis source configured for Xion chain %s", chainID)
		}
		if err := downloadXionGenesis(ctx, genesisURL, genesisPath); err != nil {
			return err
		}
	}
	if err := validateXionGenesis(genesisPath, chainID); err != nil {
		return err
	}
	if err := ensureXionKeyPermissions(home); err != nil {
		return err
	}
	cmd := newChildCmd(ctx, xionChildEnv(), binary, "start", "--home", home,
		"--chain-id", chainID, "--rpc.laddr", "tcp://127.0.0.1:26657",
		"--grpc.address", "127.0.0.1:9091", "--api.address", "tcp://127.0.0.1:1317")
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start Xion: %w", err)
	}
	app.xionCmd = cmd
	go func() {
		if err := cmd.Wait(); err != nil && ctx.Err() == nil {
			log.Printf("Xion exited: %v", err)
		}
	}()
	log.Printf("Xion started (chain %s, home %s, RPC 127.0.0.1:26657, REST 127.0.0.1:1317, gRPC 127.0.0.1:9091)", chainID, home)
	return nil
}

func downloadXionGenesis(ctx context.Context, source, destination string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
	if err != nil {
		return fmt.Errorf("create Xion genesis request: %w", err)
	}
	resp, err := (&http.Client{Timeout: 60 * time.Second}).Do(req)
	if err != nil {
		return fmt.Errorf("download Xion genesis: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download Xion genesis: HTTP %d from %s", resp.StatusCode, source)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 512<<20))
	if err != nil {
		return fmt.Errorf("read Xion genesis: %w", err)
	}
	var document struct {
		ChainID string `json:"chain_id"`
	}
	if err := json.Unmarshal(data, &document); err != nil {
		return fmt.Errorf("decode Xion genesis: %w", err)
	}
	if strings.TrimSpace(document.ChainID) == "" {
		return fmt.Errorf("Xion genesis %s has no chain_id", source)
	}
	if err := os.MkdirAll(filepath.Dir(destination), 0700); err != nil {
		return fmt.Errorf("create Xion config directory: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(destination), ".genesis-*")
	if err != nil {
		return fmt.Errorf("create temporary Xion genesis: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0644); err != nil {
		tmp.Close()
		return fmt.Errorf("set Xion genesis permissions: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("write Xion genesis: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close Xion genesis: %w", err)
	}
	if err := os.Rename(tmpName, destination); err != nil {
		return fmt.Errorf("install Xion genesis: %w", err)
	}
	return nil
}

func validateXionGenesis(path, expectedChainID string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read Xion genesis: %w", err)
	}
	var document struct {
		ChainID string `json:"chain_id"`
	}
	if err := json.Unmarshal(data, &document); err != nil {
		return fmt.Errorf("decode Xion genesis: %w", err)
	}
	if document.ChainID != expectedChainID {
		return fmt.Errorf("Xion genesis chain_id %q does not match configured chain %q", document.ChainID, expectedChainID)
	}
	return nil
}

func ensureXionKeyPermissions(home string) error {
	configDir := filepath.Join(home, "config")
	for _, name := range []string{"priv_validator_key.json", "node_key.json", "priv_validator_state.json"} {
		path := filepath.Join(configDir, name)
		if _, err := os.Stat(path); err == nil {
			if err := os.Chmod(path, 0600); err != nil {
				return fmt.Errorf("secure Xion key %s: %w", path, err)
			}
		} else if !os.IsNotExist(err) {
			return fmt.Errorf("inspect Xion key %s: %w", path, err)
		}
	}
	for _, keyring := range []string{"keyring-file", "keyring-test"} {
		root := filepath.Join(home, keyring)
		if _, err := os.Stat(root); os.IsNotExist(err) {
			continue
		}
		if err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry.Type()&os.ModeSymlink != 0 {
				return nil
			}
			if entry.IsDir() {
				return os.Chmod(path, 0700)
			}
			return os.Chmod(path, 0600)
		}); err != nil {
			return fmt.Errorf("secure Xion %s: %w", keyring, err)
		}
	}
	return nil
}

func stopManagedProcess(name string, cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM); err != nil {
		_ = cmd.Process.Signal(syscall.SIGTERM)
	}
	log.Printf("Stopped %s subprocess", name)
}

const defaultAgentControlSocketName = "agent-control.sock"

const agentControlSocketEnvName = "AGENT_CONTROL_SOCKET_PATH"

func agentControlSocketEnv(appDataDir string) string {
	return agentControlSocketEnvName + "=" + defaultAgentControlSocketPath(appDataDir)
}

type agentSupervisor interface {
	SetWorkspaceResolver(func(dveID string) (string, error))
	SetExtraEnv([]string)
	StartAgent(ctx context.Context, dveID string, startTimeout time.Duration) error
	StopAgent(dveID string, stopTimeout time.Duration) error
	GetSocketPathForDVE(dveID string) (string, error)
	RunningCount() int
	IsRunning() bool
	HealthCheck(ctx context.Context) error
	GetBaseURL() string
	Stop(ctx context.Context) error
}

type AgentControlServer struct {
	socketPath string
	appDataDir string
	authToken  string
	manager    agentSupervisor
	server     *http.Server
	listener   net.Listener

	mu            sync.RWMutex
	workspacePath map[string]string
	baseExtraEnv  []string
	started       bool
}

type agentControlStartRequest struct {
	WorkspacePath  string   `json:"workspace_path,omitempty"`
	ExtraEnv       []string `json:"extra_env,omitempty"`
	StartTimeoutMS int64    `json:"start_timeout_ms,omitempty"`
}

type agentControlAgentResponse struct {
	OK            bool   `json:"ok"`
	DVEID         string `json:"dve_id,omitempty"`
	SocketPath    string `json:"socket_path,omitempty"`
	WorkspacePath string `json:"workspace_path,omitempty"`
	RunningCount  int    `json:"running_count,omitempty"`
	Error         string `json:"error,omitempty"`
}

type agentControlStatusResponse struct {
	OK           bool   `json:"ok"`
	Running      bool   `json:"running"`
	Healthy      bool   `json:"healthy"`
	RunningCount int    `json:"running_count"`
	BaseURL      string `json:"base_url"`
	SocketPath   string `json:"socket_path"`
	Timestamp    string `json:"timestamp"`
	Error        string `json:"error,omitempty"`
}

func defaultAgentControlSocketPath(appDataDir string) string {
	if strings.TrimSpace(appDataDir) == "" {
		appDataDir = "/var/lib/knirvserver"
	}
	return filepath.Join(appDataDir, "sockets", defaultAgentControlSocketName)
}

func mergeEnvSlices(base, extra []string) []string {
	seen := make(map[string]struct{}, len(base)+len(extra))
	result := make([]string, 0, len(base)+len(extra))

	appendUnique := func(list []string) {
		for _, item := range list {
			item = strings.TrimSpace(item)
			if item == "" {
				continue
			}
			if _, ok := seen[item]; ok {
				continue
			}
			seen[item] = struct{}{}
			result = append(result, item)
		}
	}

	appendUnique(base)
	appendUnique(extra)
	return result
}

func newAgentControlServer(manager agentSupervisor, socketPath, appDataDir, authToken string) *AgentControlServer {
	srv := &AgentControlServer{
		socketPath:    socketPath,
		appDataDir:    appDataDir,
		authToken:     authToken,
		manager:       manager,
		workspacePath: make(map[string]string),
		baseExtraEnv:  collectAgentExtraEnv(),
	}

	if srv.manager != nil {
		srv.manager.SetWorkspaceResolver(srv.resolveWorkspacePath)
		srv.manager.SetExtraEnv(srv.baseExtraEnv)
	}

	return srv
}

func (app *ServerApp) startAgentControl() error {
	if app.agentControl != nil {
		return nil
	}

	appDataDir, err := getAppDataDir()
	if err != nil {
		return fmt.Errorf("failed to resolve app data directory: %w", err)
	}

	controlSocket := defaultAgentControlSocketPath(appDataDir)
	binDir := filepath.Join(appDataDir, "bin")
	agentBinaryPath, err := knirvagent.ExtractEmbeddedBinary(binDir)
	if err != nil {
		return fmt.Errorf("failed to extract KNIRVAGENT binary: %w", err)
	}

	managerCfg := knirvagent.DefaultManagerConfig()
	managerCfg.SocketPath = controlSocket
	managerCfg.BinaryPath = agentBinaryPath
	managerCfg.ExtraEnv = collectAgentExtraEnv()

	manager := knirvagent.NewManager(managerCfg, zap.NewNop())
	control := newAgentControlServer(manager, controlSocket, appDataDir, app.internalAuthToken)
	if err := control.Start(); err != nil {
		return err
	}

	app.agentControl = control
	return nil
}

func (app *ServerApp) stopAgentControl() {
	if app.agentControl == nil {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if err := app.agentControl.Stop(ctx); err != nil {
		log.Printf("Error stopping KNIRVAGENT control server: %v", err)
	}
	app.agentControl = nil
}

// llamaHarnessEnv turns the `llama:` configuration into the environment variables
// the model harness (the knirvmodels binary's inference mode) reads.
func llamaHarnessEnv(c LlamaConfig) []string {
	var env []string
	add := func(name, val string) {
		if strings.TrimSpace(val) != "" {
			env = append(env, name+"="+val)
		}
	}
	if c.Parallel > 0 {
		add("KNIRV_LLAMA_PARALLEL", strconv.Itoa(c.Parallel))
	}
	if c.CtxSize > 0 {
		add("KNIRV_LLAMA_CTX_SIZE", strconv.Itoa(c.CtxSize))
	}
	if c.Threads > 0 {
		add("KNIRV_LLAMA_THREADS", strconv.Itoa(c.Threads))
	}
	add("KNIRV_LLAMA_MODEL_URL", c.ModelURL)
	add("KNIRV_LLAMA_MODEL_NAME", c.ModelName)
	add("KNIRV_LLAMA_MODEL_PATH", c.ModelPath)
	return env
}

func collectAgentExtraEnv() []string {
	envNames := []string{"GEMINI_API_KEY", "DEEPSEEK_API_KEY", "CEREBRAS_API_KEY"}
	extras := make([]string, 0, len(envNames))
	for _, name := range envNames {
		if val := strings.TrimSpace(os.Getenv(name)); val != "" {
			extras = append(extras, fmt.Sprintf("%s=%s", name, val))
		}
	}
	return extras
}

func (s *AgentControlServer) resolveWorkspacePath(dveID string) (string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	workspacePath, ok := s.workspacePath[dveID]
	if !ok || strings.TrimSpace(workspacePath) == "" {
		return "", fmt.Errorf("workspace path not configured for DVE %s", dveID)
	}
	return workspacePath, nil
}

func (s *AgentControlServer) updateWorkspacePath(dveID, workspacePath string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if strings.TrimSpace(workspacePath) == "" {
		return
	}
	s.workspacePath[dveID] = workspacePath
}

func (s *AgentControlServer) setMergedEnv(extra []string) {
	if s.manager == nil {
		return
	}
	s.manager.SetExtraEnv(mergeEnvSlices(s.baseExtraEnv, extra))
}

func (s *AgentControlServer) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/control/status", s.handleStatus)
	mux.HandleFunc("/control/agents/", s.handleAgents)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Fields(r.Header.Get("Authorization"))
		if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") || parts[1] == "" || parts[1] != s.authToken {
			w.Header().Set("WWW-Authenticate", `Bearer realm="knirv-agent-control"`)
			http.Error(w, "authentication required", http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func (s *AgentControlServer) Start() error {
	if s == nil || s.manager == nil {
		return fmt.Errorf("agent control server not configured")
	}
	if s.started {
		return nil
	}

	if s.socketPath == "" {
		s.socketPath = defaultAgentControlSocketPath(s.appDataDir)
	}
	if err := os.MkdirAll(filepath.Dir(s.socketPath), 0755); err != nil {
		return fmt.Errorf("failed to create control socket directory: %w", err)
	}
	if err := os.RemoveAll(s.socketPath); err != nil {
		return fmt.Errorf("failed to remove stale control socket: %w", err)
	}

	listener, err := net.Listen("unix", s.socketPath)
	if err != nil {
		return fmt.Errorf("failed to bind control socket %s: %w", s.socketPath, err)
	}
	if err := os.Chmod(s.socketPath, 0600); err != nil {
		_ = listener.Close()
		return fmt.Errorf("failed to chmod control socket %s: %w", s.socketPath, err)
	}

	s.listener = listener
	s.server = &http.Server{Handler: s.routes()}
	s.started = true

	go func() {
		if err := s.server.Serve(listener); err != nil && err != http.ErrServerClosed {
			log.Printf("KNIRVAGENT control server stopped with error: %v", err)
		}
	}()

	log.Printf("KNIRVAGENT control server started on %s", s.socketPath)
	return nil
}

func (s *AgentControlServer) Stop(ctx context.Context) error {
	if s == nil {
		return nil
	}

	if s.server != nil {
		if err := s.server.Shutdown(ctx); err != nil {
			log.Printf("KNIRVAGENT control server shutdown error: %v", err)
		}
	}
	if s.manager != nil {
		if err := s.manager.Stop(ctx); err != nil {
			log.Printf("KNIRVAGENT agent stop error during control shutdown: %v", err)
		}
	}
	if s.listener != nil {
		_ = s.listener.Close()
	}
	if s.socketPath != "" {
		_ = os.Remove(s.socketPath)
	}
	s.started = false
	return nil
}

func (s *AgentControlServer) handleAgents(w http.ResponseWriter, r *http.Request) {
	trimmed := strings.TrimPrefix(r.URL.Path, "/control/agents/")
	parts := strings.Split(strings.Trim(trimmed, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		http.Error(w, "dve id required", http.StatusBadRequest)
		return
	}

	dveID := parts[0]
	action := ""
	if len(parts) > 1 {
		action = parts[1]
	}

	switch r.Method {
	case http.MethodPost:
		if action != "start" {
			http.Error(w, "unsupported control route", http.StatusNotFound)
			return
		}
		s.handleStart(w, r, dveID)
	case http.MethodDelete:
		if action != "" {
			http.Error(w, "unsupported control route", http.StatusNotFound)
			return
		}
		s.handleStop(w, r, dveID)
	case http.MethodGet:
		switch action {
		case "":
			s.handleAgentStatus(w, r, dveID)
		case "socket":
			s.handleSocket(w, r, dveID)
		case "health":
			s.handleAgentHealth(w, r, dveID)
		default:
			http.Error(w, "unsupported control route", http.StatusNotFound)
		}
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *AgentControlServer) handleStatus(w http.ResponseWriter, r *http.Request) {
	healthy := s.manager != nil && s.manager.HealthCheck(r.Context()) == nil
	running := false
	runningCount := 0
	baseURL := "http://localhost"
	if s.manager != nil {
		running = s.manager.IsRunning()
		runningCount = s.manager.RunningCount()
		baseURL = s.manager.GetBaseURL()
	}
	writeJSON(w, http.StatusOK, agentControlStatusResponse{
		OK:           true,
		Running:      running,
		Healthy:      healthy,
		RunningCount: runningCount,
		BaseURL:      baseURL,
		SocketPath:   s.socketPath,
		Timestamp:    time.Now().UTC().Format(time.RFC3339),
	})
}

func (s *AgentControlServer) handleStart(w http.ResponseWriter, r *http.Request, dveID string) {
	if s.manager == nil {
		http.Error(w, "knirvagent manager not configured", http.StatusServiceUnavailable)
		return
	}

	var req agentControlStartRequest
	if r.Body != nil {
		defer r.Body.Close()
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && err != http.ErrBodyNotAllowed {
			http.Error(w, fmt.Sprintf("invalid start request: %v", err), http.StatusBadRequest)
			return
		}
	}

	workspacePath := strings.TrimSpace(req.WorkspacePath)
	if workspacePath == "" {
		if resolved, err := s.resolveWorkspacePath(dveID); err == nil {
			workspacePath = resolved
		}
	}
	if workspacePath == "" {
		http.Error(w, fmt.Sprintf("workspace path not configured for DVE %s", dveID), http.StatusBadRequest)
		return
	}

	s.updateWorkspacePath(dveID, workspacePath)
	s.setMergedEnv(req.ExtraEnv)

	startTimeout := time.Duration(req.StartTimeoutMS) * time.Millisecond
	if startTimeout <= 0 {
		startTimeout = 30 * time.Second
	}

	startCtx, cancel := context.WithTimeout(r.Context(), startTimeout)
	defer cancel()

	if err := s.manager.StartAgent(startCtx, dveID, startTimeout); err != nil {
		http.Error(w, fmt.Sprintf("failed to start knirvagent: %v", err), http.StatusInternalServerError)
		return
	}

	socketPath, err := s.manager.GetSocketPathForDVE(dveID)
	if err != nil {
		http.Error(w, fmt.Sprintf("agent started but socket unavailable: %v", err), http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, agentControlAgentResponse{
		OK:            true,
		DVEID:         dveID,
		SocketPath:    socketPath,
		WorkspacePath: workspacePath,
		RunningCount:  s.manager.RunningCount(),
	})
}

func (s *AgentControlServer) handleStop(w http.ResponseWriter, r *http.Request, dveID string) {
	if s.manager == nil {
		http.Error(w, "knirvagent manager not configured", http.StatusServiceUnavailable)
		return
	}

	stopTimeout := 10 * time.Second
	if err := s.manager.StopAgent(dveID, stopTimeout); err != nil {
		http.Error(w, fmt.Sprintf("failed to stop knirvagent: %v", err), http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, agentControlAgentResponse{
		OK:           true,
		DVEID:        dveID,
		RunningCount: s.manager.RunningCount(),
	})
}

func (s *AgentControlServer) handleSocket(w http.ResponseWriter, r *http.Request, dveID string) {
	if s.manager == nil {
		http.Error(w, "knirvagent manager not configured", http.StatusServiceUnavailable)
		return
	}

	socketPath, err := s.manager.GetSocketPathForDVE(dveID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}

	workspacePath, _ := s.resolveWorkspacePath(dveID)
	writeJSON(w, http.StatusOK, agentControlAgentResponse{
		OK:            true,
		DVEID:         dveID,
		SocketPath:    socketPath,
		WorkspacePath: workspacePath,
		RunningCount:  s.manager.RunningCount(),
	})
}

func (s *AgentControlServer) handleAgentStatus(w http.ResponseWriter, r *http.Request, dveID string) {
	socketPath, err := s.manager.GetSocketPathForDVE(dveID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, agentControlAgentResponse{
			OK:    false,
			DVEID: dveID,
			Error: err.Error(),
		})
		return
	}

	workspacePath, _ := s.resolveWorkspacePath(dveID)
	writeJSON(w, http.StatusOK, agentControlAgentResponse{
		OK:            true,
		DVEID:         dveID,
		SocketPath:    socketPath,
		WorkspacePath: workspacePath,
		RunningCount:  s.manager.RunningCount(),
	})
}

func (s *AgentControlServer) handleAgentHealth(w http.ResponseWriter, r *http.Request, dveID string) {
	socketPath, err := s.manager.GetSocketPathForDVE(dveID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, agentControlAgentResponse{
			OK:    false,
			DVEID: dveID,
			Error: err.Error(),
		})
		return
	}

	healthy := false
	if stat, err := os.Stat(socketPath); err == nil && !stat.IsDir() {
		conn, dialErr := net.DialTimeout("unix", socketPath, 250*time.Millisecond)
		if dialErr == nil {
			healthy = true
			_ = conn.Close()
		}
	}

	workspacePath, _ := s.resolveWorkspacePath(dveID)
	running := false
	runningCount := 0
	if s.manager != nil {
		running = s.manager.IsRunning()
		runningCount = s.manager.RunningCount()
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"ok":             true,
		"dve_id":         dveID,
		"socket_path":    socketPath,
		"workspace_path": workspacePath,
		"healthy":        healthy,
		"running":        running,
		"running_count":  runningCount,
		"timestamp":      time.Now().UTC().Format(time.RFC3339),
	})
}

func writeJSON(w http.ResponseWriter, status int, payload interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(payload); err != nil {
		log.Printf("failed to encode knirvagent control response: %v", err)
	}
}

func unixSocketTransport(socketPath string) *http.Transport {
	dialer := &net.Dialer{}
	return &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", socketPath)
		},
	}
}

func backendBaseURL(cfg *Config) string {
	if cfg.BackendSocket != "" {
		return "http://localhost"
	}
	return fmt.Sprintf("http://localhost:%d", cfg.BackendPort)
}

// monitorAPIPrefixes are the KNIRVMONITOR-owned paths proxied to the
// embedded monitor service — see startMonitor.
var monitorAPIPrefixes = []string{
	"/api/v1/monitor/",
	"/api/v1/knirvbase/",
	"/api/v1/knirvchain/",
	"/api/v1/knirvgraph/",
	"/api/v1/knirvoracle/",
	"/api/v1/gateway/",
	"/api/v1/onboarding/",
}

// monitorAPIExactPaths are single, non-prefixed monitor-owned paths.
var monitorAPIExactPaths = map[string]bool{
	"/api/v1/actuarial/metrics":  true,
	"/api/v1/network/interfaces": true,
	"/api/v1/network/stats":      true,
}

func isMonitorAPIPath(path string) bool {
	if monitorAPIExactPaths[path] {
		return true
	}
	for _, prefix := range monitorAPIPrefixes {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}

// isDVEEvidenceAPIPath identifies the small evidence-ingest surface owned by
// the wrapper.  The backend also exposes DVE workspace APIs under /api/dve/
// (including SSH and supervisor-agent endpoints), so routing the entire
// prefix here would subject those requests to evidence authorization and make
// a newly created DVE unusable.
func isDVEEvidenceAPIPath(path string) bool {
	const sessionPrefix = "/api/dve/"
	if !strings.HasPrefix(path, sessionPrefix) {
		return false
	}

	parts := strings.Split(strings.TrimPrefix(path, sessionPrefix), "/")
	if len(parts) < 3 || parts[0] == "" || parts[1] != "sessions" || parts[2] == "" {
		return false
	}
	if len(parts) == 3 {
		// POST .../sessions/ingest creates evidence and GET
		// .../sessions/{session} reads a stored session.
		return true
	}
	if len(parts) != 4 {
		return false
	}

	switch parts[3] {
	case "evidence", "proof", "report":
		return true
	default:
		return false
	}
}

// monitorJWTClaims mirrors backend_server's UserClaims shape (KNIRV_CORP
// packages/server/backend_server/internal/web/middleware/auth.go) closely
// enough to decode the same tokens it issues — just the Role field, since
// that's all isAdminRequest needs.
type monitorJWTClaims struct {
	Role string `json:"role"`
	jwt.RegisteredClaims
}

// launcherCORSAllowList returns the exact-match origin allowlist for launcher
// CORS. KNIRV_LAUNCHER_CORS_ORIGINS takes precedence over the
// server.cors_allowed_origins config key. Unset means an empty allowlist.
func launcherCORSAllowList() []string {
	raw := os.Getenv("KNIRV_LAUNCHER_CORS_ORIGINS")
	if strings.TrimSpace(raw) == "" {
		raw = viper.GetString("server.cors_allowed_origins")
	}
	return parseLauncherCORSOrigins(raw)
}

// jwtSigningSecret resolves the launcher JWT secret: KNIRV_JWT_SECRET, else
// security.jwt_secret, else auth.jwt_secret from the loaded config. There is
// no built-in fallback. When no secret of 32+ bytes is configured, it returns
// "" and the launcher admin gate rejects every request.
func jwtSigningSecret() string {
	cfgSecret := strings.TrimSpace(viper.GetString("security.jwt_secret"))
	if cfgSecret == "" {
		cfgSecret = strings.TrimSpace(viper.GetString("auth.jwt_secret"))
	}
	secret, err := resolveLauncherJWTSecret(os.Getenv("KNIRV_JWT_SECRET"), cfgSecret)
	if err != nil {
		logLauncherAdminGateDisabled(err)
		return ""
	}
	return secret
}

// isAdminRequest validates the request's bearer token against the shared
// backend JWT secret and reports whether its role claim is "admin". This is
// a minimal, same-repo equivalent of backend_server's
// middleware.RequireRole("admin") (KNIRV_CORP/packages/server/backend_server/
// internal/web/middleware/rbac.go) — duplicated here rather than imported
// because backend_server is a separate Go module in a separate repo and this
// codebase's convention is no cross-package Go imports between services
// (see CLAUDE.md). It intentionally does NOT grant a bypass for any role.
func isAdminRequest(r *http.Request) bool {
	authHeader := strings.TrimSpace(r.Header.Get("Authorization"))
	if authHeader == "" {
		return false
	}
	parts := strings.SplitN(authHeader, " ", 2)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return false
	}
	tokenString := strings.TrimSpace(parts[1])
	if tokenString == "" {
		return false
	}
	secret := jwtSigningSecret()
	if secret == "" {
		return false
	}

	claims := &monitorJWTClaims{}
	token, err := jwt.ParseWithClaims(tokenString, claims, func(t *jwt.Token) (interface{}, error) {
		if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("unexpected signing method: %v", t.Header["alg"])
		}
		return []byte(secret), nil
	})
	if err != nil || !token.Valid {
		return false
	}
	return strings.EqualFold(claims.Role, "admin")
}

// Authorize backend-managed credentials through the same identity endpoint as
// dashboard login. Session tokens are opaque and cannot be verified as JWTs.
func (app *ServerApp) isMonitorAdminRequest(r *http.Request) bool {
	if isAdminRequest(r) {
		return true
	}
	if strings.TrimSpace(r.Header.Get("Authorization")) == "" {
		return false
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, backendBaseURL(app.config)+"/api/auth/me", nil)
	if err != nil {
		return false
	}
	req.Header.Set("Authorization", r.Header.Get("Authorization"))
	client := &http.Client{
		Timeout:       5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	if app.config.BackendSocket != "" {
		transport := unixSocketTransport(app.config.BackendSocket)
		defer transport.CloseIdleConnections()
		client.Transport = transport
	}
	response, err := client.Do(req)
	if err != nil {
		return false
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return false
	}
	var identity struct {
		Role string `json:"role"`
	}
	return json.NewDecoder(io.LimitReader(response.Body, 64<<10)).Decode(&identity) == nil && identity.Role == "admin"
}

func gatewayBaseURL(cfg *Config) string {
	port := cfg.GatewayPort
	if port == 0 {
		port = 8080
	}
	return fmt.Sprintf("http://localhost:%d", port)
}

func socketProxyTransport(socketPath string) http.RoundTripper {
	if strings.TrimSpace(socketPath) == "" {
		return http.DefaultTransport
	}
	return unixSocketTransport(socketPath)
}

type healthProbeResult struct {
	Name       string `json:"name"`
	Healthy    bool   `json:"healthy"`
	SocketPath string `json:"socket_path,omitempty"`
	URL        string `json:"url,omitempty"`
	LatencyMS  int64  `json:"latency_ms,omitempty"`
	Error      string `json:"error,omitempty"`
	Skipped    bool   `json:"skipped,omitempty"`
}

func probeHTTPHealth(url string, transport http.RoundTripper, socketPath string) healthProbeResult {
	result := healthProbeResult{
		Healthy:    false,
		SocketPath: socketPath,
		URL:        url,
	}
	if transport == nil {
		transport = http.DefaultTransport
	}

	client := &http.Client{
		Timeout:   3 * time.Second,
		Transport: transport,
	}
	start := time.Now()
	resp, err := client.Get(url)
	if err != nil {
		result.Error = err.Error()
		return result
	}
	defer resp.Body.Close()

	result.LatencyMS = time.Since(start).Milliseconds()
	if resp.StatusCode >= 200 && resp.StatusCode < 400 {
		result.Healthy = true
		return result
	}

	result.Error = fmt.Sprintf("unexpected status %d", resp.StatusCode)
	return result
}

func (app *ServerApp) collectDeepHealthChecks() map[string]healthProbeResult {
	checks := make(map[string]healthProbeResult)

	addProbe := func(name, socketPath, url string) {
		if strings.TrimSpace(url) == "" {
			checks[name] = healthProbeResult{
				Name:       name,
				SocketPath: socketPath,
				Skipped:    true,
				Error:      "health URL not configured",
			}
			return
		}

		transport := http.DefaultTransport
		if strings.TrimSpace(socketPath) != "" {
			if _, err := os.Stat(socketPath); err != nil {
				checks[name] = healthProbeResult{
					Name:       name,
					SocketPath: socketPath,
					URL:        url,
					Skipped:    true,
					Error:      err.Error(),
				}
				return
			}
			transport = unixSocketTransport(socketPath)
		}

		result := probeHTTPHealth(url, transport, socketPath)
		result.Name = name
		checks[name] = result
	}

	addProbe("backend", app.config.BackendSocket, backendBaseURL(app.config)+"/health")
	addProbe("gateway", app.config.GatewaySocket, gatewayBaseURL(app.config)+"/health")

	appDataDir, err := getAppDataDir()
	if err != nil {
		appDataDir = defaultSystemAppDataDir
	}
	socketDir := filepath.Join(appDataDir, "sockets")

	addProbe("oracle", filepath.Join(socketDir, "oracle.sock"), "http://localhost/health")
	addProbe("graph", filepath.Join(socketDir, "graph.sock"), "http://localhost/health")
	addProbe("chain", filepath.Join(socketDir, "chain.sock"), "http://localhost/health")
	addProbe("arena", filepath.Join(socketDir, "arena.sock"), "http://localhost/health")
	addProbe("models", filepath.Join(socketDir, "models.sock"), "http://localhost/health")
	addProbe("monitor", filepath.Join(filepath.Dir(app.config.BackendSocket), "monitor.sock"), "http://localhost/health")

	if app.agentControl != nil {
		addProbe("agent_control", app.agentControl.socketPath, "http://localhost/control/status")
	}
	app.addBaoHealth(checks)

	return checks
}

func newPrefixProxy(baseURL string, transport http.RoundTripper, sourcePrefix, targetPrefix string) (*httputil.ReverseProxy, error) {
	target, err := url.Parse(baseURL)
	if err != nil {
		return nil, err
	}

	normalizePrefix := func(prefix string) string {
		if prefix == "" || prefix == "/" {
			return ""
		}
		return "/" + strings.Trim(strings.TrimSpace(prefix), "/")
	}

	sourcePrefix = normalizePrefix(sourcePrefix)
	targetPrefix = normalizePrefix(targetPrefix)

	proxy := &httputil.ReverseProxy{
		Director: func(req *http.Request) {
			req.URL.Scheme = target.Scheme
			req.URL.Host = target.Host

			incomingPath := req.URL.Path
			if incomingPath == "" {
				incomingPath = "/"
			}

			trimmed := incomingPath
			if sourcePrefix != "" && strings.HasPrefix(trimmed, sourcePrefix) {
				trimmed = strings.TrimPrefix(trimmed, sourcePrefix)
			}
			if trimmed == "" {
				trimmed = "/"
			}
			if !strings.HasPrefix(trimmed, "/") {
				trimmed = "/" + trimmed
			}

			if targetPrefix != "" {
				if trimmed == "/" {
					req.URL.Path = targetPrefix
				} else {
					req.URL.Path = targetPrefix + trimmed
				}
			} else {
				req.URL.Path = trimmed
			}

			req.Host = target.Host
		},
		Transport: transport,
		ModifyResponse: func(resp *http.Response) error {
			ct := resp.Header.Get("Content-Type")
			if sourcePrefix != "" && strings.Contains(ct, "text/html") {
				body, err := io.ReadAll(resp.Body)
				if err != nil {
					return err
				}
				resp.Body.Close()
				rewritten := strings.ReplaceAll(string(body), "/_next/static/", sourcePrefix+"/_next/static/")
				rewritten = strings.ReplaceAll(rewritten, `"/_next/`, `"`+sourcePrefix+`/_next/`)
				rewritten = strings.ReplaceAll(rewritten, "'/_next/", "'"+sourcePrefix+"/_next/")
				resp.Body = io.NopCloser(strings.NewReader(rewritten))
				resp.ContentLength = int64(len(rewritten))
				resp.Header.Set("Content-Length", strconv.Itoa(len(rewritten)))
			}
			return nil
		},
	}
	proxy.FlushInterval = -1

	return proxy, nil
}

// NewServerApp creates a new KNIRV-SERVER application
func NewServerApp(config *Config) (*ServerApp, error) {
	// Set Gin mode
	if config.LogLevel == "debug" {
		gin.SetMode(gin.DebugMode)
	} else {
		gin.SetMode(gin.ReleaseMode)
	}

	internalAuthToken, err := internalAuthTokenForLaunch()
	if err != nil {
		return nil, fmt.Errorf("failed to initialize internal authorization: %w", err)
	}
	app := &ServerApp{
		config:            config,
		router:            gin.New(),
		internalAuthToken: internalAuthToken,
	}

	// Extract backend binary
	if err := app.extractBackend(); err != nil {
		return nil, fmt.Errorf("failed to extract backend: %w", err)
	}

	// Setup middleware
	app.router.Use(gin.Logger())
	app.router.Use(gin.Recovery())

	// CORS middleware
	app.router.Use(func(c *gin.Context) {
		origin := c.GetHeader("Origin")
		allowed := launcherCORSOriginAllowed(origin, launcherCORSAllowList())
		if origin != "" && !allowed && c.Request.Method == http.MethodOptions {
			c.AbortWithStatus(http.StatusForbidden)
			return
		}
		if allowed {
			c.Header("Access-Control-Allow-Origin", origin)
			c.Header("Access-Control-Allow-Credentials", "true")
			c.Header("Vary", "Origin")
			c.Header("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")

			reqHeaders := c.GetHeader("Access-Control-Request-Headers")
			if reqHeaders != "" {
				c.Header("Access-Control-Allow-Headers", reqHeaders)
			} else {
				c.Header("Access-Control-Allow-Headers", "Origin, Content-Type, Accept, Authorization, X-Requested-With, X-Auth-Token, X-CSRF-Token")
			}

			c.Header("Access-Control-Expose-Headers", "X-Request-ID, Content-Length, Content-Range")
			c.Header("Access-Control-Max-Age", "86400")
		}
		if c.Request.Method == http.MethodOptions {
			c.AbortWithStatus(http.StatusOK)
			return
		}
		c.Next()
	})

	// Setup routes
	if err := app.setupRoutes(); err != nil {
		return nil, fmt.Errorf("failed to setup routes: %w", err)
	}

	return app, nil
}

// decompressBinary decompresses a gzip-compressed embedded binary.
// Returns the raw bytes unchanged if the data is not gzip-compressed (e.g.
// plain binaries from development builds without Makefile compression).
func decompressBinary(data []byte) ([]byte, error) {
	if len(data) < 2 || data[0] != 0x1f || data[1] != 0x8b {
		return data, nil
	}
	r, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("failed to create gzip reader: %w", err)
	}
	defer r.Close()
	decompressed, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("failed to decompress embedded binary: %w", err)
	}
	return decompressed, nil
}

// extractBinaries extracts all embedded binaries to the app data bin directory.
// Returns the bin directory path.
func extractBinaries() (string, error) {
	appDataDir, err := getAppDataDir()
	if err != nil {
		return "", fmt.Errorf("failed to get app data directory: %w", err)
	}

	binDir := filepath.Join(appDataDir, "bin")
	if err := os.MkdirAll(binDir, 0755); err != nil {
		return "", fmt.Errorf("failed to create bin directory: %w", err)
	}

	// Decompressing the embedded (gzip) backend_server is one of the first
	// multi-second holds a fresh install pays, so surface it as progress rather
	// than a silent wait. Degrades to rolling log lines when stderr is not a
	// terminal.
	sp := progress.New(os.Stderr)
	sp.Start("Extracting backend runtime", "decompressing backend archive...", "installing backend binary...", "verifying executable...")

	decompressed, err := decompressBinary(backendBinary)
	if err != nil {
		sp.Stop("Warning: failed to decompress backend binary")
		return "", fmt.Errorf("failed to decompress backend binary: %w", err)
	}

	type entry struct {
		name string
		data []byte
	}
	bins := []entry{
		{"backend_server", decompressed},
	}

	for _, b := range bins {
		sp.Log(fmt.Sprintf("Extracting %s...", b.name))
		dest := filepath.Join(binDir, b.name)
		if err := os.RemoveAll(dest); err != nil {
			sp.Stop("")
			return "", fmt.Errorf("failed to remove existing %s: %w", b.name, err)
		}
		if err := writeFileAtomically(dest, b.data, 0755); err != nil {
			sp.Stop("")
			return "", fmt.Errorf("failed to extract %s: %w", b.name, err)
		}
		log.Printf("Extracted %s to %s", b.name, dest)
	}

	sp.Stop("")
	return binDir, nil
}

// extractBackend extracts all embedded binaries to the app data directory and
// sets app.backendPath.
func (app *ServerApp) extractBackend() error {
	// Create temp directory for ephemeral artefacts.
	tempDir, err := os.MkdirTemp("", "knirv-server-*")
	if err != nil {
		return fmt.Errorf("failed to create temp directory: %w", err)
	}
	if err := os.Chmod(tempDir, 0755); err != nil {
		return fmt.Errorf("failed to chmod temp directory: %w", err)
	}
	app.tempDir = tempDir

	// Extract all binaries to the persistent app data bin directory.
	binDir, err := extractBinaries()
	if err != nil {
		return fmt.Errorf("failed to extract binaries: %w", err)
	}

	app.backendPath = filepath.Join(binDir, "backend_server")
	return nil
}

// mkdirIfUsable reports whether path exists (or can be created) and is writable.
// os.MkdirAll succeeds on an existing directory no matter who owns it, so a
// root-owned /var/lib/knirvserver would otherwise win over the user fallback
// and make provisioning fail on the first write.
//
// Behaviour change (owner-visible): the same check is used for the system
// config dir (defaultSystemConfigDir, /etc/knirv-server). For a non-root user
// with a root-owned /etc/knirv-server, getConfigDir now falls back to the user
// config dir instead of returning the unwritable system path.
func mkdirIfUsable(path string) bool {
	if err := os.MkdirAll(path, 0755); err != nil {
		return false
	}
	f, err := os.CreateTemp(path, ".knirv-write-test-*")
	if err != nil {
		return false
	}
	name := f.Name()
	closeErr := f.Close()
	// Remove the probe file whether or not Close succeeded.
	removeErr := os.Remove(name)
	return closeErr == nil && removeErr == nil
}

// getAppDataDir returns the application data directory path. Privileged
// launches use a system location so sudo does not split sockets/data between
// /root and the invoking user's home directory.
func getAppDataDir() (string, error) {
	if explicit := strings.TrimSpace(os.Getenv("KNIRV_APP_DATA_DIR")); explicit != "" {
		if err := os.MkdirAll(explicit, 0755); err != nil {
			return "", fmt.Errorf("failed to create app data directory %s: %w", explicit, err)
		}
		return explicit, nil
	}

	if mkdirIfUsable(defaultSystemAppDataDir) {
		return defaultSystemAppDataDir, nil
	}

	if xdgDataHome := strings.TrimSpace(os.Getenv("XDG_DATA_HOME")); xdgDataHome != "" {
		appDataDir := filepath.Join(xdgDataHome, "knirvserver")
		if err := os.MkdirAll(appDataDir, 0755); err != nil {
			return "", fmt.Errorf("failed to create app data directory %s: %w", appDataDir, err)
		}
		return appDataDir, nil
	}

	homeDir, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("failed to get user home directory: %w", err)
	}

	appDataDir := filepath.Join(homeDir, ".local", "share", "knirvserver")
	if err := os.MkdirAll(appDataDir, 0755); err != nil {
		return "", fmt.Errorf("failed to create app data directory %s: %w", appDataDir, err)
	}
	return appDataDir, nil
}

func getConfigDir() (string, error) {
	if configDir := strings.TrimSpace(os.Getenv("KNIRV_CONFIG_DIR")); configDir != "" {
		if err := os.MkdirAll(configDir, 0755); err != nil {
			return "", fmt.Errorf("failed to create config directory %s: %w", configDir, err)
		}
		return configDir, nil
	}

	if mkdirIfUsable(defaultSystemConfigDir) {
		return defaultSystemConfigDir, nil
	}

	userConfigDir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("failed to locate user config dir: %w", err)
	}

	configDir := filepath.Join(userConfigDir, "knirv-server")
	if err := os.MkdirAll(configDir, 0755); err != nil {
		return "", fmt.Errorf("failed to create config directory %s: %w", configDir, err)
	}
	return configDir, nil
}

func getExtractedConfigDir() (string, error) {
	configDir, err := getConfigDir()
	if err != nil {
		return "", err
	}

	extractedConfigDir := filepath.Join(configDir, "config")
	if err := os.MkdirAll(extractedConfigDir, 0755); err != nil {
		return "", fmt.Errorf("failed to create extracted config directory %s: %w", extractedConfigDir, err)
	}

	return extractedConfigDir, nil
}

// extractConfigFiles extracts embedded config files to the canonical config directory.
func extractConfigFiles() error {
	configDir, err := getExtractedConfigDir()
	if err != nil {
		return err
	}

	// Walk through embedded config files
	err = fs.WalkDir(configFiles, "config", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		// Skip directories
		if d.IsDir() {
			return nil
		}

		// Read embedded file
		data, err := fs.ReadFile(configFiles, path)
		if err != nil {
			return fmt.Errorf("failed to read embedded file %s: %w", path, err)
		}

		// Extract just the filename (remove "config/" prefix)
		filename := filepath.Base(path)
		destPath := filepath.Join(configDir, filename)

		// Write to local filesystem
		if err := writeFileAtomically(destPath, data, 0644); err != nil {
			return fmt.Errorf("failed to write config file %s: %w", destPath, err)
		}

		log.Printf("Extracted config file: %s", destPath)
		return nil
	})

	return err
}

func writeFileAtomically(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}

	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}

	cleanup = false
	return nil
}

// handleVersion answers GET /version. No in-repo consumer of the launcher's /version was
// found (the gateway has no /version route; the updater reads GitHub; the CLI reads
// backend_server's /supervision/version), so unauthenticated callers get an empty object.
// Callers presenting the internal token (same check as /health) get the build identifiers.
func (app *ServerApp) handleVersion(c *gin.Context) {
	if !app.healthCallerPrivileged(c.Request) {
		c.JSON(200, gin.H{})
		return
	}
	c.JSON(200, gin.H{
		"version":    Version,
		"build_time": BuildTime,
		"git_commit": GitCommit,
	})
}

// setupRoutes configures the application routes
func (app *ServerApp) setupRoutes() error {
	// Create embedded filesystem
	embeddedFS, err := NewEmbeddedFS()
	if err != nil {
		return fmt.Errorf("failed to create embedded filesystem: %w", err)
	}

	// Debug: List embedded files
	log.Println("DEBUG: Listing embedded files:")
	if rdf, ok := embeddedFS.files.(fs.ReadDirFS); ok {
		entries, err := rdf.ReadDir(".")
		if err != nil {
			log.Printf("DEBUG: Error reading embedded dir: %v", err)
		} else {
			log.Printf("DEBUG: Found %d embedded entries", len(entries))
			for _, entry := range entries {
				log.Printf("DEBUG: Embedded file: %s (dir: %v)", entry.Name(), entry.IsDir())
			}
		}
	} else {
		log.Println("DEBUG: Embedded FS does not support ReadDir")
	}

	if err := app.setupDVEIngestRoutes(); err != nil {
		return fmt.Errorf("failed to configure DVE ingest routes: %w", err)
	}
	if err := app.setupProofRoutes(); err != nil {
		return fmt.Errorf("failed to configure native proof routes: %w", err)
	}
	if err := app.setupProofLedgerRoutes(); err != nil {
		return fmt.Errorf("failed to configure proof ledger routes: %w", err)
	}
	// /git/* is served only on the internal git Unix socket (startKnirvRouteSockets),
	// never on this TCP listener. KNIRVGATEWAY proxies the public route to it. Answer
	// 404 explicitly here so the SPA NoRoute fallback never serves HTML for /git/*.
	registerGitTCPNotFound(app.router)

	// Health check endpoint
	app.router.GET("/health", app.handleHealth)

	// Version endpoint (public TCP answers an empty body; see handleVersion)
	app.router.GET("/version", app.handleVersion)

	gatewayTransport := socketProxyTransport(app.config.GatewaySocket)
	gatewayBase := gatewayBaseURL(app.config)
	// KNIRVMONITOR is private: it listens only on this Unix socket. Use a
	// synthetic HTTP host because the transport ignores it and dials the socket.
	monitorSocket := filepath.Join(filepath.Dir(app.config.BackendSocket), "monitor.sock")
	monitorTransport := socketProxyTransport(monitorSocket)
	monitorProxy, monitorProxyErr := newPrefixProxy("http://knirvmonitor", monitorTransport, "", "")
	if monitorProxyErr != nil {
		return fmt.Errorf("configure monitor proxy: %w", monitorProxyErr)
	}

	// KNIRVMONITOR-owned API surface: proxied to the embedded monitor
	// subprocess (see startMonitor / isMonitorAPIPath / isAdminRequest below)
	// rather than falling through to the generic backend proxy, which has no
	// handlers for these paths.

	registerGatewayPrefix := func(prefix, upstreamPrefix string) error {
		proxy, err := newPrefixProxy(gatewayBase, gatewayTransport, prefix, upstreamPrefix)
		if err != nil {
			return err
		}
		handler := func(c *gin.Context) {
			proxy.ServeHTTP(c.Writer, c.Request)
		}
		app.router.Any(prefix, handler)
		app.router.Any(prefix+"/*path", handler)
		return nil
	}

	if err := registerGatewayPrefix("/network", "/"); err != nil {
		return fmt.Errorf("failed to configure /network proxy: %w", err)
	}
	if err := registerGatewayPrefix("/explorer", "/explorer"); err != nil {
		return fmt.Errorf("failed to configure /explorer proxy: %w", err)
	}
	if err := registerGatewayPrefix("/gateway", "/"); err != nil {
		return fmt.Errorf("failed to configure /gateway proxy: %w", err)
	}
	if err := registerGatewayPrefix("/turn", "/api/turn"); err != nil {
		return fmt.Errorf("failed to configure /turn proxy: %w", err)
	}
	// DVE public verification pages — proxied through the gateway to the backend socket
	if err := registerGatewayPrefix("/dve", "/dve"); err != nil {
		return fmt.Errorf("failed to configure /dve proxy: %w", err)
	}
	// Arena proxy — forward /arena/* to the gateway which proxies to the KNIRVARENA
	// Unix socket (arena.sock).  The exact /arena path redirects to /arena/ so that
	// the arena's SPA index is served; all sub-paths are forwarded with the path
	// unchanged so the gateway's gorilla/mux /arena/* routes handle stripping.
	{
		gatewayTarget, err := url.Parse(gatewayBase)
		if err != nil {
			return fmt.Errorf("failed to parse gateway URL for arena proxy: %w", err)
		}
		arenaPassProxy := &httputil.ReverseProxy{
			Director: func(req *http.Request) {
				req.URL.Scheme = gatewayTarget.Scheme
				req.URL.Host = gatewayTarget.Host
				req.Host = gatewayTarget.Host
			},
			Transport:     gatewayTransport,
			FlushInterval: -1,
		}
		app.router.Any("/arena", func(c *gin.Context) {
			c.Redirect(http.StatusMovedPermanently, "/arena/")
		})
		app.router.Any("/arena/*path", func(c *gin.Context) {
			arenaPassProxy.ServeHTTP(c.Writer, c.Request)
		})
	}
	// Network-monitor API routes — proxy to the gateway which has Go handler
	// equivalents for the Next.js API routes excluded from the static export.
	// These are handled inside the /api/*path catch-all below rather than as
	// explicit Gin routes, because Gin rejects a catch-all + explicit routes
	// on the same prefix.

	// API proxy to backend
	api := app.router.Group("/api")
	{
		api.Any("/*path", func(c *gin.Context) {
			// KNIRV-native encrypted CAS and proof protocol. This is kept on a
			// dedicated engine because the /api catch-all owns the Gin prefix.
			// The native proof API is served only on its internal Unix socket
			// (startKnirvRouteSockets). Never proxy it from this TCP listener.
			if strings.HasPrefix(c.Request.URL.Path, "/api/v1/knirv/") {
				c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
				return
			}
			// Update-status endpoint — handled locally; avoids proxying GitHub
			// calls through the backend subprocess.
			if c.Request.URL.Path == "/api/v1/system/update" {
				if c.Request.Method == http.MethodOptions {
					c.Status(http.StatusOK)
					return
				}
				if err := verifyLauncherAdminToken(c.GetHeader("Authorization"), jwtSigningSecret()); err != nil {
					c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
					return
				}
				if c.Request.Method != http.MethodGet {
					c.JSON(http.StatusMethodNotAllowed, gin.H{"error": "method not allowed"})
					return
				}
				if app.upd == nil {
					c.JSON(http.StatusOK, gin.H{
						"available":       false,
						"current_version": GitCommit,
						"latest_tag":      "",
						"checked_at":      time.Now().UTC().Format(time.RFC3339),
					})
					return
				}
				status, err := app.upd.CheckUpdateAvailable()
				if err != nil {
					log.Printf("[updater] check failed: %v", err)
					c.JSON(http.StatusOK, gin.H{
						"available":       false,
						"current_version": GitCommit,
						"latest_tag":      "",
						"checked_at":      time.Now().UTC().Format(time.RFC3339),
					})
					return
				}
				c.JSON(http.StatusOK, status)
				return
			}

			// Update-apply endpoint — triggers self-update and restart.
			if c.Request.URL.Path == "/api/v1/system/update/apply" {
				if c.Request.Method == http.MethodOptions {
					c.Status(http.StatusOK)
					return
				}
				if err := verifyLauncherAdminToken(c.GetHeader("Authorization"), jwtSigningSecret()); err != nil {
					c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
					return
				}
				if c.Request.Method != http.MethodPost {
					c.JSON(http.StatusMethodNotAllowed, gin.H{"error": "method not allowed"})
					return
				}
				mediaType, _, mtErr := mime.ParseMediaType(c.GetHeader("Content-Type"))
				if mtErr != nil || mediaType != "application/json" {
					c.JSON(http.StatusUnsupportedMediaType, gin.H{"error": "content type must be application/json"})
					return
				}
				if app.upd == nil {
					c.JSON(http.StatusServiceUnavailable, gin.H{"error": "updater not configured"})
					return
				}
				c.JSON(http.StatusAccepted, gin.H{"message": "applying update, server will restart"})
				// Flush the response before exec replaces the process.
				c.Writer.(http.Flusher).Flush()
				go func() {
					if err := app.upd.TriggerUpdate(); err != nil {
						log.Printf("[updater] apply error: %v", err)
					}
				}()
				return
			}

			// System-info endpoint — served locally with real /proc metrics.
			// Must come before the backend proxy fall-through so the richer
			// local response supersedes whatever the backend binary returns.
			if c.Request.URL.Path == "/api/v1/system/info" && adminGateRequiredForMethod(c.Request.Method) {
				if err := verifyLauncherAdminToken(c.GetHeader("Authorization"), jwtSigningSecret()); err != nil {
					c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
					return
				}
				if c.Request.Method != http.MethodGet {
					c.JSON(http.StatusMethodNotAllowed, gin.H{"error": "method not allowed"})
					return
				}
				c.JSON(http.StatusOK, collectSysInfo())
				return
			}

			// Detect network-monitor paths and proxy to the gateway instead
			// of the backend, since the gateway has Go handler equivalents.
			if strings.HasPrefix(c.Request.URL.Path, "/api/network-monitor/") {
				nmProxy, nmErr := newPrefixProxy(gatewayBase, gatewayTransport, "", "")
				if nmErr == nil {
					nmProxy.ServeHTTP(c.Writer, c.Request)
					return
				}
			}
			// KNIRVMONITOR-owned API paths (knirvbase/knirvchain/knirvgraph/
			// knirvoracle metrics, the gateway route table, and the onboarding
			// proxy) — reified from KNIRVGATEWAY's route table and internal
			// service metrics, so admin-only. Must come before the generic
			// backend fall-through: KNIRVGATEWAY's own /api/v1/ catch-all proxy
			// would otherwise swallow these paths first (both KNIRVSERVER's and
			// KNIRVGATEWAY's /api/v1/* proxies point at backend_server, which
			// has no handlers for them at all).
			if isMonitorAPIPath(c.Request.URL.Path) {
				if !app.isMonitorAdminRequest(c.Request) {
					c.JSON(http.StatusForbidden, gin.H{"error": "admin role required"})
					return
				}
				if monitorProxyErr == nil {
					monitorProxy.ServeHTTP(c.Writer, c.Request)
					return
				}
				c.JSON(http.StatusServiceUnavailable, gin.H{"error": "monitor proxy unavailable"})
				return
			}
			// DVE evidence ingest API is served locally by the dveevidence
			// sub-router. Other /api/dve/ workspace routes belong to
			// backend_server and must fall through to its proxy below.
			if isDVEEvidenceAPIPath(c.Request.URL.Path) && app.dveRoutes != nil {
				app.dveRoutes.ServeHTTP(c.Writer, c.Request)
				return
			}
			// Per-DVE agent API: /api/agent/{dveId}/... → KNIRVGATEWAY dynamicAgentProxy
			// (cannot register as a named Gin route; /api/*path catch-all owns the prefix)
			if strings.HasPrefix(c.Request.URL.Path, "/api/agent/") {
				agentProxy, agentErr := newPrefixProxy(gatewayBase, gatewayTransport, "", "")
				if agentErr == nil {
					agentProxy.ServeHTTP(c.Writer, c.Request)
					return
				}
			}
			// Construct backend URL
			backendURL := backendBaseURL(app.config) + c.Request.RequestURI
			transport := &http.Transport{}
			if app.config.BackendSocket != "" {
				transport = unixSocketTransport(app.config.BackendSocket)
			}

			// Create proxy request
			req, err := http.NewRequest(c.Request.Method, backendURL, c.Request.Body)
			if err != nil {
				c.JSON(500, gin.H{"error": "Failed to create proxy request"})
				return
			}

			// Copy headers
			for key, values := range c.Request.Header {
				for _, value := range values {
					req.Header.Add(key, value)
				}
			}

			// Detect SSE requests: no Timeout so streaming connections are never killed.
			isSSE := strings.Contains(c.GetHeader("Accept"), "text/event-stream") ||
				c.Request.URL.Query().Get("stream") == "1"

			var client *http.Client
			if isSSE {
				client = &http.Client{
					Transport: transport,
					CheckRedirect: func(req *http.Request, via []*http.Request) error {
						return http.ErrUseLastResponse
					},
				}
			} else {
				client = &http.Client{
					Timeout:   60 * time.Second,
					Transport: transport,
					CheckRedirect: func(req *http.Request, via []*http.Request) error {
						return http.ErrUseLastResponse
					},
				}
			}

			resp, err := client.Do(req)
			if err != nil {
				log.Printf("Proxy error: %v", err)
				c.JSON(http.StatusServiceUnavailable, gin.H{"error": "Backend service unavailable"})
				return
			}
			defer resp.Body.Close()

			// Copy response headers
			for key, values := range resp.Header {
				for _, value := range values {
					c.Header(key, value)
				}
			}

			// For SSE responses flush each chunk immediately; otherwise buffer normally.
			c.Status(resp.StatusCode)
			if strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") {
				flusher, canFlush := c.Writer.(http.Flusher)
				buf := make([]byte, 4096)
				for {
					n, readErr := resp.Body.Read(buf)
					if n > 0 {
						c.Writer.Write(buf[:n]) //nolint:errcheck
						if canFlush {
							flusher.Flush()
						}
					}
					if readErr != nil {
						break
					}
				}
			} else {
				io.Copy(c.Writer, resp.Body) //nolint:errcheck
			}
		})
	}

	app.router.Any("/tunnel", func(c *gin.Context) {
		c.Request.URL.Path = "/status"
		proxy, err := newPrefixProxy(gatewayBase, gatewayTransport, "/tunnel", "")
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to configure tunnel proxy"})
			return
		}
		proxy.ServeHTTP(c.Writer, c.Request)
	})
	app.router.Any("/tunnel/*path", func(c *gin.Context) {
		trimmed := strings.TrimPrefix(c.Request.URL.Path, "/tunnel")
		if trimmed == "" || trimmed == "/" {
			c.Request.URL.Path = "/status"
		} else if strings.HasPrefix(trimmed, "/status") {
			c.Request.URL.Path = trimmed
		} else {
			c.Request.URL.Path = "/api" + trimmed
		}

		proxy, err := newPrefixProxy(gatewayBase, gatewayTransport, "", "")
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to configure tunnel proxy"})
			return
		}
		proxy.ServeHTTP(c.Writer, c.Request)
	})

	// WebSocket proxy — must be registered before NoRoute so the upgrade
	// request reaches the backend instead of being served as a static file.
	// httputil.ReverseProxy handles the 101 Switching Protocols upgrade by
	// hijacking the underlying net.Conn, which works through Gin's wrapper.
	var backendWS *url.URL
	var wsTransport *http.Transport

	if app.config.BackendSocket != "" {
		backendWS, _ = url.Parse("http://localhost")
		wsTransport = unixSocketTransport(app.config.BackendSocket)
	} else {
		backendWS, _ = url.Parse(fmt.Sprintf("http://localhost:%d", app.config.BackendPort))
		wsTransport = &http.Transport{}
	}

	wsProxy := &httputil.ReverseProxy{
		Director: func(req *http.Request) {
			req.URL.Scheme = backendWS.Scheme
			req.URL.Host = backendWS.Host
		},
		Transport: wsTransport,
	}
	wsProxy.FlushInterval = -1 // flush immediately; required for streaming / WebSocket
	wsProxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		// The error handler is only invoked before the connection is hijacked,
		// so it is safe to write an HTTP error response here.
		log.Printf("WebSocket proxy error for %s: %v", r.URL.Path, err)
		http.Error(w, "WebSocket backend unavailable", http.StatusBadGateway)
	}

	wsHandler := func(c *gin.Context) {
		// All WebSocket paths — including /ws/dve/{dveId}/inner/* for inner agent PTY
		// streams — are handled by the backend subprocess (gorilla/mux), which has the
		// DVEInnerAgentWSHandler registered and connects directly to per-DVE sockets.
		wsProxy.ServeHTTP(c.Writer, c.Request)
	}
	app.router.GET("/ws", wsHandler)
	app.router.GET("/ws/*path", wsHandler)

	// Serve embedded frontend files.
	// Before falling through to the main frontend static files, check if
	// the request is a dynamic asset load from the gateway SPA (identified
	// by a Referer header pointing to a gateway route).  The gateway's
	// Next.js app lazy-loads route chunks with hardcoded /_next/ paths
	// that our HTML rewrite cannot intercept — these arrive here via NoRoute.
	app.router.NoRoute(func(c *gin.Context) {
		// A request KNIRVGATEWAY forwarded here is answered locally. Proxying it back
		// to the gateway would loop on assets the gateway does not hold.
		forwarded := c.GetHeader(knirvServerAppForwardHeader) != ""
		// If the Referer indicates this is a sub-request from the gateway
		// SPA (e.g. a dynamically-imported page chunk), proxy it through
		// the gateway's Unix socket so it gets the correct asset.
		if referer := c.GetHeader("Referer"); referer != "" && !forwarded {
			refURL, err := url.Parse(referer)
			if err == nil && (strings.HasPrefix(refURL.Path, "/gateway") ||
				refURL.Path == "/dashboard" ||
				refURL.Path == "/chain-explorer" ||
				refURL.Path == "/graph-explorer" ||
				refURL.Path == "/error-explorer") {
				gwProxy, gwErr := newPrefixProxy(gatewayBase, gatewayTransport, "", "")
				if gwErr == nil {
					gwProxy.ServeHTTP(c.Writer, c.Request)
					return
				}
			}
		}
		// Proxy known gateway SPA routes through the gateway at the same path,
		// preserving the route so the WebGUI loads the correct page.  The
		// gateway serves individual HTML pages (dashboard.html, etc.) with
		// injected __GATEWAY_BASE__ config.  Using the same path avoids the
		// "always shows /explorer" problem that a blanket redirect to /gateway
		// would cause.
		path := c.Request.URL.Path
		if !forwarded && (path == "/dashboard" || path == "/chain-explorer" || path == "/graph-explorer" || path == "/error-explorer") {
			gwProxy, gwErr := newPrefixProxy(gatewayBase, gatewayTransport, "", "")
			if gwErr == nil {
				gwProxy.ServeHTTP(c.Writer, c.Request)
				return
			}
		}
		embeddedFS.ServeHTTP(c.Writer, c.Request)
	})

	return nil
}

func (app *ServerApp) setupDVEIngestRoutes() error {
	if app.dveIngest == nil {
		appDataDir, err := getAppDataDir()
		if err != nil {
			return err
		}
		store := dveevidence.NewFileStore(filepath.Join(appDataDir, "dve-evidence"))
		app.dveIngest = dveevidence.NewIngestService(store, dveevidence.ResolveKeyResolverFromEnv(), dveevidence.ResolvePolicyFromEnv())
	}

	// Registered on a dedicated engine, not app.router: the /api/*path
	// catch-all owns the /api prefix and Gin panics if named routes share it.
	// The catch-all dispatches /api/dve/ requests here.
	app.dveRoutes = gin.New()
	authorizer, err := knirvproof.NewBackendAuthorizer(app.config.BackendSocket, app.internalAuthToken)
	if err != nil {
		return fmt.Errorf("configure DVE ingest authorization: %w", err)
	}
	app.dveRoutes.Use(dveIngestAuthMiddleware(authorizer))
	dveevidence.RegisterDVEIngestRoutes(app.dveRoutes, app.dveIngest)
	return nil
}

func dveIngestAuthMiddleware(authorizer knirvproof.Authorizer) gin.HandlerFunc {
	return func(c *gin.Context) {
		parts := strings.Fields(c.GetHeader("Authorization"))
		if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") || parts[1] == "" {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "authentication required"})
			return
		}
		if authorizer == nil {
			c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"error": "authorization service unavailable"})
			return
		}
		projectID := c.Param("dve")
		action := knirvproof.ActionProofRead
		var userID string
		if c.Request.Method == http.MethodPost && strings.HasSuffix(c.Request.URL.Path, "/sessions/ingest") {
			body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 64<<20))
			if err != nil {
				c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "invalid ingest request"})
				return
			}
			c.Request.Body = io.NopCloser(bytes.NewReader(body))
			var request struct {
				Bundle *struct {
					ProjectID string `json:"project_id"`
					UserID    string `json:"user_id"`
				} `json:"bundle"`
			}
			if err := json.Unmarshal(body, &request); err != nil || request.Bundle == nil || strings.TrimSpace(request.Bundle.ProjectID) == "" {
				c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "bundle project_id is required"})
				return
			}
			projectID, userID, action = request.Bundle.ProjectID, request.Bundle.UserID, knirvproof.ActionProofSubmit
		}
		principal, err := authorizer.Authorize(c.Request.Context(), parts[1], projectID, action)
		if err != nil {
			status := http.StatusForbidden
			switch {
			case errors.Is(err, knirvproof.ErrUnauthorized):
				status = http.StatusUnauthorized
			case errors.Is(err, knirvproof.ErrAuthUnavailable):
				status = http.StatusServiceUnavailable
			}
			c.AbortWithStatusJSON(status, gin.H{"error": err.Error()})
			return
		}
		if principal == nil || principal.ID == "" {
			c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"error": "authorization service omitted principal"})
			return
		}
		if action == knirvproof.ActionProofSubmit && strings.TrimSpace(userID) == "" {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "bundle user_id is required"})
			return
		}
		if userID != "" && userID != principal.ID {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "bundle user_id does not match authenticated principal"})
			return
		}
		c.Set("knirv_principal_id", principal.ID)
		c.Next()
	}
}

func (app *ServerApp) setupProofRoutes() error {
	storeDir := app.config.ProofStoreDir
	if storeDir == "" {
		appDataDir, err := getAppDataDir()
		if err != nil {
			return err
		}
		storeDir = filepath.Join(appDataDir, "proof-protocol")
	}
	maxObjectBytes := app.config.ProofMaxObjectBytes
	if maxObjectBytes <= 0 {
		maxObjectBytes = 64 << 20
	}
	requiredReplicas := app.config.ProofRequiredReplicas
	if requiredReplicas <= 0 {
		if app.config.NetworkMode == "production" {
			requiredReplicas = 3
		} else {
			requiredReplicas = 1
		}
	}
	store, err := knirvproof.NewFileStore(storeDir, maxObjectBytes)
	if err != nil {
		return err
	}
	validatorPrivateKey, err := loadOrCreateProofValidatorKey(storeDir)
	if err != nil {
		return err
	}
	app.proofValidatorPrivateKey = validatorPrivateKey
	replicaStores := make([]*knirvproof.FileStore, 0, len(app.config.ProofReplicaDirs))
	for _, replicaDir := range app.config.ProofReplicaDirs {
		replicaDir = strings.TrimSpace(replicaDir)
		if replicaDir == "" || filepath.Clean(replicaDir) == filepath.Clean(storeDir) {
			continue
		}
		replicaStore, replicaErr := knirvproof.NewFileStore(replicaDir, maxObjectBytes)
		if replicaErr != nil {
			return fmt.Errorf("open proof replica %s: %w", replicaDir, replicaErr)
		}
		replicaStores = append(replicaStores, replicaStore)
	}
	replicator := knirvproof.Replicator(knirvproof.FilesystemReplicator{
		PrimaryLocation: "knirvserver-local-cas", Replicas: replicaStores,
	})
	trustClient, err := knirvproof.NewBackendTrustClient(app.config.BackendSocket, app.internalAuthToken)
	if err != nil {
		return err
	}
	validatorID := strings.TrimSpace(app.config.ProofValidatorID)
	if validatorID == "" {
		hostname, _ := os.Hostname()
		validatorID = "knirvserver:" + hostname
	}
	chainSocket := app.config.ProofChainSocket
	if chainSocket == "" {
		appDataDir, dataErr := getAppDataDir()
		if dataErr != nil {
			return dataErr
		}
		chainSocket = filepath.Join(appDataDir, "sockets", "chain.sock")
	}
	eventBundles, err := knirvproof.NewChainEventBundleFetcher(chainSocket)
	if err != nil {
		return err
	}
	verifier := &knirvproof.NativeVerifier{
		DEKs: trustClient, SigningKeys: trustClient.ResolveSigningKey, ValidatorID: validatorID,
		EventBundles: eventBundles,
	}
	minter, err := knirvproof.NewValidationChainMinter(validationChainSocketPath(), app.internalAuthToken)
	if err != nil {
		return err
	}
	service, err := knirvproof.NewService(store, verifier, replicator, minter, requiredReplicas)
	if err != nil {
		return err
	}
	authorizer, err := knirvproof.NewBackendAuthorizer(app.config.BackendSocket, app.internalAuthToken)
	if err != nil {
		return err
	}
	app.proofService = service
	app.proofRoutes = gin.New()
	app.proofRoutes.Use(gin.Recovery())
	knirvproof.RegisterRoutes(app.proofRoutes, service, authorizer)
	knirvproof.RegisterValidatorKeyRoute(app.proofRoutes, trustClient)
	if err := service.Resume(context.Background()); err != nil {
		return fmt.Errorf("resume proof operations: %w", err)
	}
	return nil
}

func (app *ServerApp) setupProofLedgerRoutes() error {
	root := strings.TrimSpace(app.config.ProofLedgerDir)
	if root == "" {
		appDataDir, err := getAppDataDir()
		if err != nil {
			return err
		}
		root = filepath.Join(appDataDir, "proof-ledger")
	}
	authorizer, err := knirvproof.NewBackendAuthorizer(app.config.BackendSocket, app.internalAuthToken)
	if err != nil {
		return err
	}
	ledger, err := proofledger.New(root, app.dveIngest, authorizer)
	if err != nil {
		return err
	}
	app.proofLedger = ledger
	app.proofLedgerRoutes = gin.New()
	app.proofLedgerRoutes.Use(gin.Recovery())
	proofledger.RegisterRoutes(app.proofLedgerRoutes, ledger)
	return nil
}

func randomInternalToken() (string, error) {
	value := make([]byte, 32)
	if _, err := rand.Read(value); err != nil {
		return "", err
	}
	return hex.EncodeToString(value), nil
}

func loadOrCreateProofValidatorKey(storeDir string) (string, error) {
	if configured := strings.TrimSpace(os.Getenv("KNIRV_PROOF_VALIDATOR_X25519_PRIVATE_KEY")); configured != "" {
		raw, err := base64.StdEncoding.DecodeString(configured)
		if err != nil || len(raw) != 32 {
			return "", fmt.Errorf("KNIRV_PROOF_VALIDATOR_X25519_PRIVATE_KEY must encode 32 bytes")
		}
		return configured, nil
	}
	trustDir := filepath.Join(storeDir, "trust")
	if err := os.MkdirAll(trustDir, 0o700); err != nil {
		return "", err
	}
	keyPath := filepath.Join(trustDir, "validator-x25519.key")
	if existing, err := os.ReadFile(keyPath); err == nil {
		encoded := strings.TrimSpace(string(existing))
		raw, decodeErr := base64.StdEncoding.DecodeString(encoded)
		if decodeErr != nil || len(raw) != 32 {
			return "", fmt.Errorf("persisted proof validator key is invalid")
		}
		return encoded, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	encoded := base64.StdEncoding.EncodeToString(raw)
	file, err := os.OpenFile(keyPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if errors.Is(err, os.ErrExist) {
		return loadOrCreateProofValidatorKey(storeDir)
	}
	if err != nil {
		return "", err
	}
	if _, err := file.WriteString(encoded + "\n"); err != nil {
		_ = file.Close()
		return "", err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return "", err
	}
	if err := file.Close(); err != nil {
		return "", err
	}
	return encoded, nil
}

// ── Real-time system metrics (/api/v1/system/info) ───────────────────────────
// Handled locally in the /api/*path catch-all so we can read /proc directly
// and return disk I/O, network I/O, and process counts that the backend binary
// does not expose.

type sysMemoryInfo struct {
	TotalMB     float64 `json:"total_mb"`
	UsedMB      float64 `json:"used_mb"`
	AvailableMB float64 `json:"available_mb"`
	Percentage  float64 `json:"percentage"`
}

type sysInfoPayload struct {
	CPU              float64       `json:"cpu"`
	Memory           sysMemoryInfo `json:"memory"`
	UptimeSeconds    int64         `json:"uptime_seconds"`
	OS               string        `json:"os"`
	Arch             string        `json:"arch"`
	Hostname         string        `json:"hostname"`
	Processes        int           `json:"processes"`
	DiskReadBytesPS  uint64        `json:"disk_read_bytes_per_sec"`
	DiskWriteBytesPS uint64        `json:"disk_write_bytes_per_sec"`
	NetRxBytesPS     uint64        `json:"net_rx_bytes_per_sec"`
	NetTxBytesPS     uint64        `json:"net_tx_bytes_per_sec"`
}

// ioSnapshot holds raw cumulative counters for rate calculation.
type ioSnapshot struct {
	ts        time.Time
	cpuTotal  uint64
	cpuIdle   uint64
	diskRead  uint64 // cumulative sectors read across all whole-disk devices
	diskWrite uint64 // cumulative sectors written
	netRx     uint64 // cumulative bytes received (all non-loopback interfaces)
	netTx     uint64 // cumulative bytes sent
}

var (
	sysInfoSnapshotMu sync.Mutex
	sysInfoPrevSnap   *ioSnapshot
)

func readProcCPUStat() (total, idle uint64) {
	f, err := os.Open("/proc/stat")
	if err != nil {
		return
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	for s.Scan() {
		l := s.Text()
		if !strings.HasPrefix(l, "cpu ") {
			continue
		}
		fields := strings.Fields(l)
		// fields: cpu user nice system idle iowait irq softirq steal guest guest_nice
		var vals [10]uint64
		for i := 1; i < len(fields) && i-1 < len(vals); i++ {
			vals[i-1], _ = strconv.ParseUint(fields[i], 10, 64)
		}
		idle = vals[3] + vals[4] // idle + iowait
		for _, v := range vals {
			total += v
		}
		return
	}
	return
}

func readProcMeminfo() sysMemoryInfo {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return sysMemoryInfo{}
	}
	defer f.Close()
	m := make(map[string]uint64)
	s := bufio.NewScanner(f)
	for s.Scan() {
		fields := strings.Fields(s.Text())
		if len(fields) < 2 {
			continue
		}
		key := strings.TrimSuffix(fields[0], ":")
		val, _ := strconv.ParseUint(fields[1], 10, 64)
		m[key] = val
	}
	total := m["MemTotal"]
	avail := m["MemAvailable"]
	used := total - avail
	pct := 0.0
	if total > 0 {
		pct = float64(used) / float64(total) * 100
	}
	return sysMemoryInfo{
		TotalMB:     float64(total) / 1024,
		UsedMB:      float64(used) / 1024,
		AvailableMB: float64(avail) / 1024,
		Percentage:  pct,
	}
}

func readProcUptime() int64 {
	data, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(data))
	if len(fields) == 0 {
		return 0
	}
	f, _ := strconv.ParseFloat(fields[0], 64)
	return int64(f)
}

// readProcDiskstats returns cumulative sectors read/written across all
// whole-disk block devices (entries that have a matching /sys/block/<name> dir,
// which excludes partitions).
func readProcDiskstats() (readSectors, writeSectors uint64) {
	f, err := os.Open("/proc/diskstats")
	if err != nil {
		return
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	for s.Scan() {
		fields := strings.Fields(s.Text())
		if len(fields) < 10 {
			continue
		}
		name := fields[2]
		// Only aggregate whole-disk devices — partitions don't appear in /sys/block.
		if _, serr := os.Stat("/sys/block/" + name); serr != nil {
			continue
		}
		r, _ := strconv.ParseUint(fields[5], 10, 64) // sectors read
		w, _ := strconv.ParseUint(fields[9], 10, 64) // sectors written
		readSectors += r
		writeSectors += w
	}
	return
}

// readProcNetDev returns cumulative bytes received/sent across all non-loopback
// network interfaces.
func readProcNetDev() (rx, tx uint64) {
	f, err := os.Open("/proc/net/dev")
	if err != nil {
		return
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	for s.Scan() {
		l := strings.TrimSpace(s.Text())
		if !strings.Contains(l, ":") {
			continue
		}
		parts := strings.SplitN(l, ":", 2)
		if strings.TrimSpace(parts[0]) == "lo" {
			continue
		}
		fields := strings.Fields(parts[1])
		if len(fields) < 9 {
			continue
		}
		r, _ := strconv.ParseUint(fields[0], 10, 64) // rx bytes
		t, _ := strconv.ParseUint(fields[8], 10, 64) // tx bytes
		rx += r
		tx += t
	}
	return
}

func readProcProcessCount() int {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return 0
	}
	count := 0
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if _, err := strconv.Atoi(e.Name()); err == nil {
			count++
		}
	}
	return count
}

func collectSysInfo() sysInfoPayload {
	cpuTotal, cpuIdle := readProcCPUStat()
	diskRead, diskWrite := readProcDiskstats()
	netRx, netTx := readProcNetDev()
	now := time.Now()

	var cpuPct float64
	var diskReadPS, diskWritePS, netRxPS, netTxPS uint64

	sysInfoSnapshotMu.Lock()
	prev := sysInfoPrevSnap
	sysInfoPrevSnap = &ioSnapshot{
		ts:        now,
		cpuTotal:  cpuTotal,
		cpuIdle:   cpuIdle,
		diskRead:  diskRead,
		diskWrite: diskWrite,
		netRx:     netRx,
		netTx:     netTx,
	}
	sysInfoSnapshotMu.Unlock()

	if prev != nil && cpuTotal > prev.cpuTotal {
		dt := now.Sub(prev.ts).Seconds()
		if dt > 0 {
			totalDelta := float64(cpuTotal - prev.cpuTotal)
			idleDelta := float64(cpuIdle - prev.cpuIdle)
			if totalDelta > 0 {
				cpuPct = (1 - idleDelta/totalDelta) * 100
				if cpuPct < 0 {
					cpuPct = 0
				}
			}
			if diskRead >= prev.diskRead {
				diskReadPS = uint64(float64(diskRead-prev.diskRead) * 512 / dt)
			}
			if diskWrite >= prev.diskWrite {
				diskWritePS = uint64(float64(diskWrite-prev.diskWrite) * 512 / dt)
			}
			if netRx >= prev.netRx {
				netRxPS = uint64(float64(netRx-prev.netRx) / dt)
			}
			if netTx >= prev.netTx {
				netTxPS = uint64(float64(netTx-prev.netTx) / dt)
			}
		}
	}

	hostname, _ := os.Hostname()
	return sysInfoPayload{
		CPU:              cpuPct,
		Memory:           readProcMeminfo(),
		UptimeSeconds:    readProcUptime(),
		OS:               runtime.GOOS,
		Arch:             runtime.GOARCH,
		Hostname:         hostname,
		Processes:        readProcProcessCount(),
		DiskReadBytesPS:  diskReadPS,
		DiskWriteBytesPS: diskWritePS,
		NetRxBytesPS:     netRxPS,
		NetTxBytesPS:     netTxPS,
	}
}

// backendRecord is the pidstop record name of the backend_server child this launcher started.
const backendRecord = "backend_server"

// launcherRunDir is where the launcher records the children it starts (pidstop):
// <app data dir>/run. It returns an error when the app data dir is unavailable. It never
// falls back to the world-writable os.TempDir() (mustAppDataDir does, for other callers).
func launcherRunDir() (string, error) {
	return launcherRunDirFrom(getAppDataDir)
}

// runDirFn is the run dir source startBackend uses. It is a var so the tests can stub
// the refusal path. Production always uses launcherRunDir.
var runDirFn = launcherRunDir

// launcherRunDirFrom is launcherRunDir with the app data dir source passed in, so tests
// can exercise the failure path.
func launcherRunDirFrom(appDir func() (string, error)) (string, error) {
	dir, err := appDir()
	if err != nil {
		return "", fmt.Errorf("launcher run dir unavailable (no app data dir; not falling back to the temp dir): %w", err)
	}
	abs, err := filepath.Abs(dir)
	if err != nil || dir == "" {
		return "", fmt.Errorf("launcher run dir unavailable: app data dir %q is not usable", dir)
	}
	return filepath.Join(abs, "run"), nil
}

// startBackendChild starts the backend_server command and records its pid under runDir,
// so a later launcher that finds this one dead can stop the child. Only the recorded pid
// is ever signalled. It fails closed: an empty runDir (no usable run dir) returns an error
// before anything is started, and a child that cannot be recorded (for example an untrusted
// run dir that pidstop refuses) is stopped again and the error returned. A child is never
// left running unrecorded.
func startBackendChild(runDir string, cmd *exec.Cmd) error {
	if runDir == "" {
		log.Printf("ERROR: backend_server not started: no usable run dir (a later launcher could not stop this child)")
		return errors.New("backend_server not started: no usable run dir")
	}
	// Refuse an untrusted run dir before the child exists. A missing dir is allowed here:
	// RecordCmd creates it (0700) and checks it again once the child has started.
	if err := pidstop.CheckRunDir(runDir); err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Printf("ERROR: backend_server not started: run dir %s is not trusted: %v", runDir, err)
		return fmt.Errorf("backend_server not started: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	pid := cmd.Process.Pid
	if err := pidstop.RecordCmd(runDir, backendRecord, cmd); err != nil {
		log.Printf("ERROR: could not record backend_server pid %d in run dir %s: %v; stopping the child (fail closed)", pid, runDir, err)
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return fmt.Errorf("backend_server pid %d not recorded, stopped: %w", pid, err)
	}
	return nil
}

// killStaleBackend stops the backend_server recorded in runDir by an earlier launcher that
// died without stopping it, so port 4001 (P2P/libp2p) and other ports are free before a new
// instance starts. Only that recorded pid is signalled, and only while it is still the process
// the record names. No process is matched by name.
var stopRecordedBackend = pidstop.StopNamed

func killStaleBackend(runDir string) error {
	outcome, err := stopRecordedBackend(runDir, backendRecord)
	if outcome == pidstop.Refused {
		log.Printf("stale backend_server record in %s not usable: %v", runDir, err)
		return fmt.Errorf("stale backend_server record in %s was refused: %w", runDir, err)
	}
	if err != nil {
		log.Printf("stale backend_server record in %s not usable: %v", runDir, err)
	}
	return nil
}

// waitForPortFreeMain blocks until the given TCP port is no longer occupied or the deadline.
func waitForPortFreeMain(port int, deadline time.Duration) bool {
	end := time.Now().Add(deadline)
	for time.Now().Before(end) {
		ln, err := net.Listen("tcp", fmt.Sprintf(":%d", port))
		if err == nil {
			ln.Close()
			return true
		}
		time.Sleep(300 * time.Millisecond)
	}
	return false
}

// killTCPPortListenersMain does not signal anything listening on the given TCP port. A
// listener this launcher did not start is not ours to stop (Q152), so the port is left as
// it is: the holder is reported, and the caller decides whether the port is still usable.
func killTCPPortListenersMain(port int) {
	pids := listenerPIDsOnTCPPortMain(port)
	if len(pids) == 0 {
		log.Printf("Port %d is held by a process this launcher did not start; not signalled", port)
		return
	}
	log.Printf("Port %d is held by PID(s) %v, which this launcher did not start; not signalled", port, pids)
}

func listenerPIDsOnTCPPortMain(port int) []int {
	pids := listenerPIDsViaLsofMain(port)
	if len(pids) > 0 {
		return uniqueIntsMain(pids)
	}

	return uniqueIntsMain(listenerPIDsViaSSMain(port))
}

func listenerPIDsViaLsofMain(port int) []int {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	out, err := newChildCmd(ctx, nil, "lsof", "-nP", "-t", fmt.Sprintf("-iTCP:%d", port), "-sTCP:LISTEN").Output()
	if err != nil && len(out) == 0 {
		return nil
	}

	return parsePIDLinesMain(string(out))
}

func listenerPIDsViaSSMain(port int) []int {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	out, err := newChildCmd(ctx, nil, "ss", "-H", "-ltnp").Output()
	if err != nil && len(out) == 0 {
		return nil
	}

	pidPattern := regexp.MustCompile(`pid=([0-9]+)`)
	target := fmt.Sprintf(":%d", port)
	seen := make(map[int]struct{})
	var pids []int

	for _, line := range strings.Split(string(out), "\n") {
		if !strings.Contains(line, target) || !strings.Contains(line, "pid=") {
			continue
		}
		matches := pidPattern.FindAllStringSubmatch(line, -1)
		for _, match := range matches {
			if len(match) < 2 {
				continue
			}
			pid, err := strconv.Atoi(match[1])
			if err != nil {
				continue
			}
			if _, ok := seen[pid]; ok {
				continue
			}
			seen[pid] = struct{}{}
			pids = append(pids, pid)
		}
	}

	return pids
}

func parsePIDLinesMain(output string) []int {
	seen := make(map[int]struct{})
	var pids []int

	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		pid, err := strconv.Atoi(line)
		if err != nil {
			continue
		}
		if _, ok := seen[pid]; ok {
			continue
		}
		seen[pid] = struct{}{}
		pids = append(pids, pid)
	}

	return pids
}

func uniqueIntsMain(values []int) []int {
	if len(values) == 0 {
		return nil
	}

	seen := make(map[int]struct{}, len(values))
	out := make([]int, 0, len(values))
	for _, value := range values {
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	return out
}

func setChildEnv(env []string, key, value string) []string {
	prefix := key + "="
	filtered := env[:0]
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			continue
		}
		filtered = append(filtered, entry)
	}
	return append(filtered, prefix+value)
}

// appendValidationServiceChildEnv propagates the validation service endpoint and
// token-file handoff to the graph child (KNIRVGRAPH, spawned by backend_server).
// The endpoint is forced to an internal unix socket: an operator override is only
// honored when it is an http+unix:// URL, so any TCP override is dropped and the
// DRQ validation surface can never be pointed at a network endpoint (fail-closed).
func appendValidationServiceChildEnv(cfg *Config, env []string) []string {
	// 8.9 (a): a scoped validation service token handoff file path. The path lives
	// in the node's app-data dir so both the backend_server process and its
	// KNIRVGRAPH grandchild can reach it. An operator-set override wins.
	if strings.TrimSpace(os.Getenv("KNIRV_VALIDATION_SERVICE_TOKEN_FILE")) == "" {
		if appDataDir, err := getAppDataDir(); err == nil {
			tokenFilePath := filepath.Join(appDataDir, "validation_service_token")
			env = setChildEnv(env, "KNIRV_VALIDATION_SERVICE_TOKEN_FILE", tokenFilePath)
		}
	}
	// Point the graph child's validation client at the backend API unix socket. Any
	// operator override that is not http+unix:// is rejected so the DRQ validation
	// surface can never be directed at a TCP endpoint.
	if override := strings.TrimSpace(os.Getenv("KNIRV_VALIDATION_SERVICE_URL")); override != "" {
		if !strings.HasPrefix(override, "http+unix://") {
			log.Printf("[validation] KNIRV_VALIDATION_SERVICE_URL must be an http+unix:// socket; ignoring TCP override")
		} else {
			env = setChildEnv(env, "KNIRV_VALIDATION_SERVICE_URL", override)
		}
	} else if cfg.BackendSocket != "" {
		env = setChildEnv(env, "KNIRV_VALIDATION_SERVICE_URL", "http+unix://"+cfg.BackendSocket)
	}
	return env
}

// ensureMainHTTPPortFree waits for the main HTTP port to be free before startup. Listeners
// are reported, never signalled: the launcher stops only the children it recorded.
func ensureMainHTTPPortFree(port int) error {
	if waitForPortFreeMain(port, 250*time.Millisecond) {
		return nil
	}

	log.Printf("Port %d is already in use; listeners this launcher did not start are not signalled", port)
	killTCPPortListenersMain(port)

	deadline := 10 * time.Second
	if waitForPortFreeMain(port, deadline) {
		log.Printf("Port %d is now free", port)
		return nil
	}

	return fmt.Errorf("port %d is still in use; it is held by a process this launcher did not start", port)
}

// validationChainSocketPath and transactionChainSocketPath resolve the Unix
// domain sockets KNIRVSERVER binds these embedded subprocesses to.
// backend_server/KNIRVGATEWAY proxy requests to them over these same
// sockets; neither process exposes a TCP port.
func validationChainSocketPath() string {
	return embeddedChainSocketPath("KNIRV_VALIDATION_CHAIN_SOCKET_PATH", "validationchain.sock")
}

func transactionChainSocketPath() string {
	return embeddedChainSocketPath("KNIRV_TRANSACTION_CHAIN_SOCKET_PATH", "transactionchain.sock")
}

func embeddedChainSocketPath(overrideEnv, filename string) string {
	if override := strings.TrimSpace(os.Getenv(overrideEnv)); override != "" {
		return override
	}
	if appDataDir, err := getAppDataDir(); err == nil {
		return filepath.Join(appDataDir, "sockets", filename)
	}
	return filepath.Join("/var/lib/knirvserver", "sockets", filename)
}

// unixHTTPClient builds an http.Client that dials a Unix domain socket
// regardless of the URL host given to it — callers use the "http://unix"
// base URL by convention (matching pkg/knirvoracle/client.go's pattern).
func unixHTTPClient(socketPath string, timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", socketPath)
			},
		},
	}
}

// startValidationChain starts the Validation Chain subprocess that
// KNIRVSERVER owns directly (pkg/embedded/validationchain — mirroring the
// using the shared embedded-service lifecycle), bound
// to a Unix domain socket. backend_server (KNIRV_CORP) only holds an HTTP
// client dialing that same socket; it does not spawn its own copy and
// nothing exposes a TCP port for it. On success, also starts the
// checkpoint-posting runtime that registers Validation Chain with
// KNIRVORACLE and periodically submits signed checkpoints — making it the
// merkle source in place of KNIRVCHAIN.
//
// Must be called last, after backend_server (and the KNIRVORACLE it spawns)
// and Transaction Chain have started, so KNIRVORACLE has already established
// its public tunnel endpoint through KNIRVGATEWAY by the time the checkpoint
// runtime attempts its first registration — registering against a gateway
// whose tunnel isn't up yet just wastes the first attempt. Failure here is
// logged and non-fatal either way, since ensureRegistered retries on every
// subsequent poll.
//
// LoadCheckpointSigner requires an explicitly provisioned service key
// (KNIRV_VALIDATION_SERVICE_KEY_FILE/_PRIVATE_KEY). startBackend already
// derives and sets that env var from root.key (Root) or boot.key (Bootnode)
// before this runs, so operators only need to set it explicitly on Client
// nodes with neither key.
func (app *ServerApp) startValidationChain(ctx context.Context) error {
	socketPath := validationChainSocketPath()

	// When OpenBao is ready, route Validation Chain signing through the node-local
	// OpenBao plugin's checkpoint-signer. This keeps the raw key inside OpenBao and
	// gives the embedded binary and the Go-side checkpoint runtime the same identity.
	// The launcher's own admin token is used ONLY here, to mint a single-use wrapped
	// AppRole secret ID for the Validation Chain's own role — it is never propagated
	// to the child (OpenBao audit P1). The child authenticates for its role and
	// receives only its short-lived role token via the 0600 handoff file; until that
	// login path lands, we fall back to the legacy raw-hex key (set from root.key/
	// boot.key in startBackend) and never hand the child a broad Bao token.
	if app.bao != nil {
		if st := app.bao.Health(); st.State == knirvbao.Ready {
			if adminToken := strings.TrimSpace(baoAdminToken()); adminToken != "" {
				ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				defer cancel()
				if wrap, err := MintRoleSecretID(ctx, app.bao.Socket(), adminToken, BaoRoleValidation, 60*time.Second); err == nil {
					handoffDir := filepath.Join(mustAppDataDir(), "bao-handoff")
					if path, werr := WriteHandoffFile(handoffDir, BaoRoleValidation, wrap); werr == nil {
						os.Setenv("VALIDATION_CHAIN_BAO_SOCKET", app.bao.Socket())
						os.Setenv("VALIDATION_CHAIN_BAO_WRAP_TOKEN_FILE", path)
						// Bao owns the checkpoint-signer identity now; strip the raw
						// root/boot-derived key from the environment so it is never
						// handed to (or read by) the validation chain.
						os.Unsetenv("KNIRV_VALIDATION_SERVICE_PRIVATE_KEY")
						os.Unsetenv("KNIRV_VALIDATION_SERVICE_KEY_FILE")
					} else {
						log.Printf("Warning: bao validation handoff write failed, falling back to legacy key: %v", werr)
					}
				} else {
					log.Printf("Warning: bao validation AppRole mint failed, falling back to legacy key: %v", err)
				}
			}
		}
	}

	signer, err := validationchain.LoadCheckpointSigner()
	if err != nil {
		return fmt.Errorf("load explicitly provisioned Validation Chain service signer: %w", err)
	}
	servicePrivateKey, err := validationchain.LoadCheckpointPrivateKeyHex()
	if err != nil {
		return fmt.Errorf("load Validation Chain service key for legacy child handoff: %w", err)
	}
	// Record the validation-chain child under the launcher run dir (pidstop), so a later launcher
	// stops it before starting its own. An empty run dir makes the chain refuse to start.
	chainRunDir, chainRunDirErr := runDirFn()
	if chainRunDirErr != nil {
		log.Printf("Warning: validation chain run dir unavailable, chain will not start: %v", chainRunDirErr)
	}
	validationchain.Get().SetRunDir(chainRunDir)
	if err := embedded.GetManager().StartValidationChain(ctx, socketPath, servicePrivateKey); err != nil {
		return fmt.Errorf("start Validation Chain: %w", err)
	}
	log.Printf("Validation Chain started on socket %s with registered service signer %s", socketPath, validationchain.CheckpointAddress(signer))
	gatewayURL, gwErr := resolvePublicURL(app.config)
	if gwErr != nil {
		gatewayURL = checkpoint.DefaultOracleGatewayURL
	}
	gatewayURL = strings.TrimRight(gatewayURL, "/")
	oracleURL := strings.TrimRight(strings.TrimSpace(os.Getenv("KNIRV_ORACLE_URL")), "/")
	if oracleURL == "" {
		oracleURL = gatewayURL
	}

	if !waitForOracleHealth(ctx, 60*time.Second, oracleURL, oracleWaitSpinner("Waiting for KNIRVORACLE (checkpoint registration)")) {
		log.Printf("Warning: KNIRVORACLE did not become healthy in time; Validation Chain checkpoint registration will retry in the background")
	}

	runtime := checkpoint.NewRuntime(socketPath, gatewayURL, oracleURL, signer)
	go func() {
		defer runtime.Close()
		runtime.Run(ctx, 30*time.Second)
	}()
	log.Printf("Validation Chain checkpoint runtime started (posting to KNIRVORACLE via gateway %s, oracle %s)", gatewayURL, oracleURL)
	return nil
}

// startMonitor starts the embedded KNIRVMONITOR service, the aggregation
// backend for the dashboard's admin-only Network Monitor tab.
// It is started last, after every other embedded service, since its own
// probes target them (gateway, and optionally knirvbase/knirvchain/knirvgraph/
// knirvoracle/prometheus/grafana via env overrides below) — nothing else
// depends on monitor being up, so a failure here is logged but never fatal.
//
// Embedded graph and chain metrics are scraped over their private Unix sockets.
// Explicit monitor URL overrides take precedence.
func (app *ServerApp) startMonitor(ctx context.Context) error {
	// Fail closed: with no usable launcher JWT secret (unset or shorter than the
	// minimum) the monitor/gateway admin path is not started. The reason is logged
	// by the caller; no secret value is logged.
	gatewayJWTSecret := jwtSigningSecret()
	if !monitorSecretConfigured(gatewayJWTSecret) {
		return errors.New("launcher JWT secret is not usable: unset or shorter than the required minimum")
	}
	cfg := &monitor.Config{
		GatewayJWTSecret: gatewayJWTSecret,
		ProbeSockets: map[string]string{
			"knirvgraph": filepath.Join(mustAppDataDir(), "sockets", "graph.sock"),
			"knirvchain": filepath.Join(mustAppDataDir(), "sockets", "chain.sock"),
		},
		SocketPath:        filepath.Join(filepath.Dir(app.config.BackendSocket), "monitor.sock"),
		GatewayURL:        gatewayBaseURL(app.config),
		RegistryURL:       strings.TrimSpace(os.Getenv("KNIRV_REGISTRY_URL")),
		BackendSocketPath: app.config.BackendSocket,
		OracleSocketPath:  filepath.Join(mustAppDataDir(), "sockets", "oracle.sock"),
		// OpenBao file audit device log (internal/knirvbao renders it at <data>/openbao/audit.log).
		BaoAuditLogPath: filepath.Join(mustAppDataDir(), "openbao", "audit.log"),
		KNIRVBaseURL:    strings.TrimSpace(os.Getenv("KNIRV_MONITOR_KNIRVBASE_URL")),
		KNIRVChainURL:   strings.TrimSpace(os.Getenv("KNIRV_MONITOR_KNIRVCHAIN_URL")),
		KNIRVGraphURL:   strings.TrimSpace(os.Getenv("KNIRV_MONITOR_KNIRVGRAPH_URL")),
		KNIRVOracleURL:  strings.TrimSpace(os.Getenv("KNIRV_MONITOR_KNIRVORACLE_URL")),
		PrometheusURL:   strings.TrimSpace(os.Getenv("KNIRV_MONITOR_PROMETHEUS_URL")),
		GrafanaURL:      strings.TrimSpace(os.Getenv("KNIRV_MONITOR_GRAFANA_URL")),
	}

	service, err := monitor.Start(ctx, cfg)
	if err != nil {
		return fmt.Errorf("start KNIRVMONITOR: %w", err)
	}
	app.monitor = service
	log.Printf("KNIRVMONITOR started on unix://%s (gateway probe target %s)", cfg.SocketPath, cfg.GatewayURL)
	return nil
}

func (app *ServerApp) stopMonitor() {
	if app.monitor == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := app.monitor.Shutdown(ctx); err != nil {
		log.Printf("Warning: KNIRVMONITOR shutdown error: %v", err)
	}
	app.monitor = nil
}

// oracleGatewayURL resolves KNIRVORACLE's public address. KNIRVORACLE only
// runs on the root node — every instance (root or not) must reach it
// through the public KNIRVGATEWAY, never a local socket, so this always
// reuses resolvePublicURL()'s network-mode-aware resolution (testnet →
// testnet-gateway.<domain>, production → gateway.<domain>, devnet
// → devnet-<tag>.<domain>, enterprise → enterprise-<tag>.<domain>, where
// <domain> is the config file's `domain`, default knirv.com)
// instead of assuming co-location. KNIRV_ORACLE_URL overrides everything,
// for whatever exceptional deployment needs it.
func oracleGatewayURL(cfg *Config) string {
	if override := strings.TrimSpace(os.Getenv("KNIRV_ORACLE_URL")); override != "" {
		return strings.TrimRight(override, "/")
	}
	if url, err := resolvePublicURL(cfg); err == nil {
		return url
	}
	return checkpoint.DefaultOracleGatewayURL
}

// waitForOracleHealth polls KNIRVORACLE's health endpoint through the
// public gateway with a bounded retry. Non-fatal: Transaction Chain still
// starts if Oracle never comes up, it just skips the funding step (which
// requires Oracle's Faucet). sp, when non-nil, renders determinate progress
// across the full polling budget so the (up to) timeout-long hold shows an
// active loading bar instead of silence.
func waitForOracleHealth(ctx context.Context, timeout time.Duration, oracleURL string, sp *progress.Spinner) bool {
	if sp == nil {
		sp = progress.New(io.Discard)
		sp.StartWithTimeout("Waiting for KNIRVORACLE", timeout, "probing oracle health...")
	}
	// Always retire the spinner before returning so the bar is cleared and the
	// caller's own Warning / success line lands on a clean terminal row.
	defer sp.Stop("")

	client := &http.Client{Timeout: 3 * time.Second}
	deadline := time.Now().Add(timeout)
	attempt := 0
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return false
		default:
		}
		sp.SetStats(fmt.Sprintf("attempt %d", attempt+1))
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, oracleURL+"/oracle/v3/health", nil)
		if err == nil {
			if resp, err := client.Do(req); err == nil {
				resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					return true
				}
			}
		}
		attempt++
		time.Sleep(2 * time.Second)
	}
	return false
}

// oracleWaitSpinner builds a determinate progress bar for a KNIRVORACLE health
// wait. The status labels mirror the stages KNIRVORACLE walks through on
// startup, so the rolling text reads as real work even when every poll fails.
func oracleWaitSpinner(title string) *progress.Spinner {
	sp := progress.New(os.Stderr)
	sp.StartWithTimeout(title, 60*time.Second,
		"loading genesis block and root.key signers",
		"installing audit MMR checkpoint ledger",
		"starting economics engine",
		"starting consensus engine",
		"starting IBC handler",
		"starting P2P manager",
		"opening oracle tunnel socket",
		"awaiting first health check",
	)
	return sp
}

// startTransactionChain starts the Transaction Chain subprocess bound to a
// Unix domain socket. Must be called after backend_server has started, per
// the requirement that KNIRVORACLE funds every Transaction Chain wallet's
// provisional balance pool — see fundRootKeyHolderWallet. KNIRVORACLE itself
// is reached through the public gateway (it only runs on the root node),
// not assumed local even when this happens to be the root node.
func (app *ServerApp) startTransactionChain(ctx context.Context) error {
	socketPath := transactionChainSocketPath()
	if err := embedded.GetManager().StartTransactionChain(ctx, socketPath, app.internalAuthToken); err != nil {
		return fmt.Errorf("start Transaction Chain: %w", err)
	}
	log.Printf("Transaction Chain started on socket %s", socketPath)

	// Nothing later in startup needs the chain to be healthy or funded, so the
	// waits happen in the background: a slow chain (or a busy host, e.g. while the
	// model harness is loading) must never stop the server.
	go app.fundTransactionChainWhenReady(ctx, socketPath)
	return nil
}

// transactionChainHealthTimeout bounds how long the funding goroutine waits for the
// Transaction Chain's own /health; it is long because boot competes for CPU and disk
// with the other services (a model load can take minutes).
const transactionChainHealthTimeout = 10 * time.Minute

// fundTransactionChainWhenReady waits for KNIRVORACLE and the Transaction Chain, then
// funds the root.key holder's wallet when demo funding is enabled. Every failure is
// logged and none stops the server.
func (app *ServerApp) fundTransactionChainWhenReady(ctx context.Context, socketPath string) {
	oracleURL := oracleGatewayURL(app.config)
	if !waitForOracleHealth(ctx, 5*time.Minute, oracleURL, nil) {
		log.Printf("Warning: KNIRVORACLE did not become healthy in time; skipping Transaction Chain wallet funding")
		return
	}
	// StartTransactionChain only guarantees the process was spawned, not that
	// its HTTP server has finished booting (sqlite table creation + chain
	// load happen asynchronously before app.listen()) — wait for its own
	// /health before crediting, or the very first request loses this race.
	if !waitForTransactionChainHealth(ctx, socketPath, transactionChainHealthTimeout) {
		log.Printf("Warning: Transaction Chain did not become healthy within %s; skipping wallet funding (the server keeps running)", transactionChainHealthTimeout)
		return
	}
	demo := strings.TrimSpace(os.Getenv("KNIRV_ENABLE_DEMO"))
	if demo == "1" || strings.EqualFold(demo, "true") {
		app.fundRootKeyHolderWallet(ctx, oracleURL)
	} else {
		log.Printf("Transaction Chain demo funding disabled; balances must be established through Oracle settlement")
	}
}

// waitForTransactionChainHealth polls the Transaction Chain's own /health
// endpoint over its Unix domain socket with a bounded retry.
func waitForTransactionChainHealth(ctx context.Context, socketPath string, timeout time.Duration) bool {
	client := unixHTTPClient(socketPath, 3*time.Second)
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return false
		default:
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://unix/health", nil)
		if err == nil {
			if resp, err := client.Do(req); err == nil {
				resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					return true
				}
			}
		}
		time.Sleep(1 * time.Second)
	}
	return false
}

// testFundingAmountNRN is the flat provisional balance credited to the
// root.key holder's Transaction Chain wallet on startup, for testing.
// There is no per-address staking lookup or root.key-to-wallet linkage
// anywhere in this codebase today (see pkg/embedded/validationchain.
// LoadCheckpointSigner's doc comment) — sizing this off "current
// stake" is future work once that infrastructure exists.
const testFundingAmountNRN = 100_000_000

// fundRootKeyHolderWallet derives the root.key holder's address from the
// same checkpoint signer identity (LoadCheckpointSigner) and credits
// its Transaction Chain wallet with a flat provisional NRN balance, sourced
// from KNIRVORACLE's Faucet via the public gateway. One-time per process
// start; safe to call repeatedly since both the Faucet mint and the wallet
// credit are additive (a restart adds another testFundingAmountNRN, which
// is fine for testing).
func (app *ServerApp) fundRootKeyHolderWallet(ctx context.Context, oracleURL string) {
	signer, err := validationchain.LoadCheckpointSigner()
	if err != nil {
		log.Printf("Warning: failed to load checkpoint signer for wallet funding: %v", err)
		return
	}
	address := validationchain.CheckpointAddress(signer)

	if err := requestOracleFaucet(ctx, oracleURL, address, testFundingAmountNRN); err != nil {
		log.Printf("Warning: failed to fund %s from KNIRVORACLE faucet: %v", address, err)
		return
	}
	if err := creditTransactionChainWallet(ctx, transactionChainSocketPath(), app.internalAuthToken, address, testFundingAmountNRN); err != nil {
		log.Printf("Warning: failed to credit Transaction Chain wallet for %s: %v", address, err)
		return
	}
	log.Printf("Funded root.key holder wallet %s with %d NRN on Transaction Chain", address, testFundingAmountNRN)
}

func requestOracleFaucet(ctx context.Context, oracleURL, address string, amount int64) error {
	body, err := json.Marshal(map[string]any{"address": address, "amount": amount})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, oracleURL+"/test/faucet", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("oracle faucet returned %d", resp.StatusCode)
	}
	return nil
}

func creditTransactionChainWallet(ctx context.Context, txChainSocketPath, internalAuthToken, address string, amount int64) error {
	body, err := json.Marshal(map[string]any{"address": address, "amount": amount, "reason": "root-key-holder-provisional-funding"})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/wallet/credit", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+internalAuthToken)
	resp, err := unixHTTPClient(txChainSocketPath, 15*time.Second).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("transaction chain /wallet/credit returned %d", resp.StatusCode)
	}
	return nil
}

// buildBackendEnv returns the environment for the backend_server child: the inherited
// entries followed by the launcher-supplied entries, with every KNIRV_BAO_TOKEN removed.
// The backend authenticates with its own AppRole (wrapped secret-id handoff), so the
// launcher's ambient admin/bootstrap token must not reach the backend or any grandchild it
// spawns (Q43). Both input slices are left unmodified. The launcher's own os.Getenv reads
// are unaffected.
func buildBackendEnv(inherited []string, launcherEntries ...string) []string {
	env := make([]string, 0, len(inherited)+len(launcherEntries))
	env = append(env, inherited...)
	env = append(env, launcherEntries...)
	return StripBaoAdminToken(env)
}

// startBackend starts the embedded unified backend service
func (app *ServerApp) startBackend() error {
	if app.config.BackendSocket != "" {
		log.Printf("Starting unified backend service on socket %s...", app.config.BackendSocket)
	} else {
		log.Printf("Starting unified backend service on port %d...", app.config.BackendPort)
	}

	// Kill any stale backend_server processes from previous runs so they do not
	// hold the P2P port (4001) or other resources that would cause the new
	// instance to crash on startup.
	// Fail closed: without a run dir the launcher can neither stop a stale child nor record
	// the new one, so backend_server is not started at all.
	runDir, err := runDirFn()
	if err != nil {
		log.Printf("ERROR: backend_server not started: cannot resolve the launcher run dir: %v", err)
		return fmt.Errorf("backend_server not started: %w", err)
	}
	if runDir == "" {
		log.Printf("ERROR: backend_server not started: the launcher run dir is empty")
		return errors.New("backend_server not started: empty launcher run dir")
	}
	log.Println("Stopping any stale backend_server recorded by an earlier launcher...")
	if err := killStaleBackend(runDir); err != nil {
		log.Printf("ERROR: backend_server not started: %v", err)
		return err
	}
	// A gateway token file left by an earlier launcher run is removed before this run starts.
	if err := removeGatewayTunnelTokenFile(runDir); err != nil {
		log.Printf("WARN: stale gateway tunnel token dir not removed: %v", err)
	}
	if !waitForPortFreeMain(4001, 8*time.Second) {
		log.Println("Warning: P2P port 4001 still occupied after kill — proceeding anyway")
	}

	// Pass the config file path used by the wrapper to the backend.
	// This ensures the backend uses the same configuration.
	configFile := viper.ConfigFileUsed()
	// backend_server starts the model harness (KNIRVMODELS: Colibri, with llama.cpp as
	// its fallback) behind this socket when -llama is set, and registers it as the
	// local provider.
	llamaSocket := filepath.Join(mustAppDataDir(), "sockets", "llama.sock")
	backendArgs := backendCommandArgs(configFile, app.config.AutoStartModels, app.config.AutoStartPipeline, app.config.AutoStartDirect, app.config.AutoStartDirectJitter, app.config.AutoStartLlama, llamaSocket)
	if configFile != "" {
		log.Printf("Passing config file to backend: %s", configFile)
	}
	if app.config.AutoStartModels {
		log.Println("Models driver auto-start requested; forwarding -models to backend")
	}
	if app.config.AutoStartPipeline {
		log.Println("Models pipeline auto-start requested; forwarding -pipeline to backend")
	}
	if app.config.AutoStartDirect {
		log.Println("Direct ASIC mode requested; forwarding -direct to backend")
	}
	app.backendCmd = newChildCmd(context.Background(), nil, app.backendPath, backendArgs...)

	// Resolve the browser-facing origin before spawning backend_server. The
	// backend passes this same value to KNIRVGATEWAY, whose cloudflared tunnel
	// uses it as the authoritative public hostname during initialization.
	publicURL, err := resolvePublicURL(app.config)
	if err != nil {
		return err
	}
	publicOrigin, err := url.Parse(publicURL)
	if err != nil || publicOrigin.Hostname() == "" {
		return fmt.Errorf("invalid KNIRV public URL %q", publicURL)
	}
	userIDTag := normalizeUserIDTag(app.config.UserIDTag)
	// Browser authentication links are built on the public gateway origin. The
	// launcher TCP port answers only /health and /version, so it cannot serve /login.
	// KNIRV_AUTH_PUBLIC_URL still overrides this origin.
	authPublicURL := authPublicURLFor(publicURL)
	env := buildBackendEnv(os.Environ(),
		fmt.Sprintf("KNIRV_API_PORT=%d", app.config.BackendPort),
		fmt.Sprintf("KNIRV_API_SOCKET=%s", app.config.BackendSocket),
		fmt.Sprintf("KNIRV_API_SOCKET_PATH=%s", app.config.BackendSocket),
		fmt.Sprintf("KNIRV_INTERNAL_AUTH_TOKEN=%s", app.internalAuthToken),
		// Where backend_server reaches the authority service (Task 2d.1). Which
		// surfaces actually call it is KNIRV_AUTHORITY_SURFACES, inherited from
		// this process's environment; empty means none (the default).
		fmt.Sprintf("KNIRV_AUTHORITY_SOCKET_PATH=%s", authoritySocketPath()),
		fmt.Sprintf("KNIRV_PROOF_VALIDATOR_X25519_PRIVATE_KEY=%s", app.proofValidatorPrivateKey),
		fmt.Sprintf("KNIRV_SERVER_BASE_URL=%s", knirvServerBaseURLFor(publicURL)),
		fmt.Sprintf("KNIRV_AGENT_CONTROL_GATEWAY_URL=http://127.0.0.1:%d/internal/agent-control", app.config.GatewayPort),
		fmt.Sprintf("KNIRV_AGENT_CONTROL_TOKEN=%s", app.internalAuthToken),
		fmt.Sprintf("KNIRV_PUBLIC_URL=%s", publicURL),
		fmt.Sprintf("KNIRV_AUTH_PUBLIC_URL=%s", authPublicURL),
		fmt.Sprintf("PUBLIC_HOST=%s", publicOrigin.Hostname()),
		fmt.Sprintf("KNIRV_USER_ID_TAG=%s", userIDTag),
		fmt.Sprintf("KNIRV_ENTERPRISE=%t", app.config.Enterprise),
		fmt.Sprintf("KNIRV_PROOF_REQUIRED_REPLICAS=%d", app.config.ProofRequiredReplicas),
		fmt.Sprintf("KNIRV_CONFIG_FILE=%s", configFile),
		"KNIRV_API_HOST=127.0.0.1",
	)

	// Hand the node-local OpenBao plugin socket + a per-role wrapped AppRole secret
	// ID to the backend_server child so it (and the KNIRVORACLE subprocess it spawns)
	// can sign through OpenBao instead of loading raw keys. We never propagate the
	// launcher's ambient admin token (OpenBao audit P1): the launcher uses it only to
	// mint a single-use wrapped secret ID for the backend's own AppRole, and the child
	// authenticates for that role over its unix-socket handoff file to obtain only a
	// short-lived role token. startValidationChain does the same for the Validation
	// Chain itself; it runs AFTER startBackend, so for the subprocesses that start now
	// we mint here. openbao.env (0600) is never logged or embedded.
	baoBackendHandedOff := false
	if app.bao != nil {
		if st := app.bao.Health(); st.State == knirvbao.Ready {
			if adminToken := strings.TrimSpace(baoAdminToken()); adminToken != "" {
				ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				defer cancel()
				if wrap, err := MintRoleSecretID(ctx, app.bao.Socket(), adminToken, BaoRoleBackend, 60*time.Second); err == nil {
					handoffDir := filepath.Join(mustAppDataDir(), "bao-handoff")
					if path, werr := WriteHandoffFile(handoffDir, BaoRoleBackend, wrap); werr == nil {
						env = append(env, HandoffEnv(app.bao.Socket(), path)...)
						baoBackendHandedOff = true
					} else {
						log.Printf("Warning: bao backend handoff write failed, backend falls back to local signing: %v", werr)
					}
				} else {
					log.Printf("Warning: bao backend AppRole mint failed, backend falls back to local signing: %v", err)
				}
			}
		}
	}

	// The model harness reads its tuning from the environment. Only explicit
	// settings are passed so its own defaults apply otherwise.
	env = append(env, llamaHarnessEnv(app.config.Llama)...)
	// Ollama is owned by the KNIRVMODELS inference child; the launcher only
	// translates the reviewed YAML configuration into that child's contract.
	env = append(env, ollamaHarnessEnv()...)

	if app.config.Testnet {
		testnetJWT, err := testnetJWTEnv(
			os.Getenv("KNIRV_JWT_SECRET"),
			viper.GetString("security.jwt_secret"),
			viper.GetString("auth.jwt_secret"),
			os.Getenv("KNIRV_TESTNET_EPHEMERAL_JWT"),
		)
		if err != nil {
			return err
		}
		env = append(env, testnetJWT...)
	}

	// Propagate paths to bundled binaries so the backend does not rely on CWD
	// or system PATH to locate knirvgateway and knirvshell.  Also propagate the
	// app data directory so the gateway runtime extracts files there instead of
	// /tmp, and so the backend can locate config/log directories consistently.
	if appDataDir, err := getAppDataDir(); err == nil {
		binDir := filepath.Join(appDataDir, "bin")
		env = append(env,
			fmt.Sprintf("KNIRV_APP_DATA_DIR=%s", appDataDir),
			fmt.Sprintf("KNIRV_DVE_EVIDENCE_DIR=%s", filepath.Join(appDataDir, "dve-evidence")),
			fmt.Sprintf("KNIRV_GATEWAY_BINARY_PATH=%s", filepath.Join(binDir, "knirvgateway")),
			fmt.Sprintf("KNIRV_GATEWAY_BINARY_DIR=%s", binDir),
			fmt.Sprintf("KNIRV_CHAIN_BINARY_DIR=%s", binDir),
			fmt.Sprintf("KNIRV_GRAPH_BINARY_DIR=%s", binDir),
			fmt.Sprintf("KNIRV_ORACLE_BINARY_DIR=%s", binDir),
			fmt.Sprintf("KNIRV_KNIRVCLI_PATH=%s", filepath.Join(binDir, "knirvshell")),
			fmt.Sprintf("KNIRV_ARENA_SOCKET_PATH=%s", filepath.Join(appDataDir, "sockets", "arena.sock")),
			agentControlSocketEnv(appDataDir),
		)
		// ulorad is standalone: only this outer launcher translates the
		// platform token and paths into its generic service contract.
		env = append(env, uloraServiceEnv(appDataDir, app.internalAuthToken)...)
		// KNIRVGRAPH is started by the launcher (startKNIRVGraphOptional); tell the
		// backend not to start a second one on the same socket and ports.
		env = append(env, app.graphOwnershipEnv()...)
	}
	if configDir, err := getConfigDir(); err == nil {
		env = append(env, fmt.Sprintf("KNIRV_CONFIG_DIR=%s", configDir))
	}

	// Pass the project log directory as an absolute path so the backend writes
	// logs to <cwd>/logs/server.log regardless of where the backend binary runs from.
	if cwd, err := os.Getwd(); err == nil {
		env = append(env, fmt.Sprintf("KNIRV_PROJECT_LOG_DIR=%s", filepath.Join(cwd, "logs")))
	}

	// Add testnet environment variable if enabled
	if app.config.Testnet {
		env = append(env,
			"KNIRV_TESTNET=true",
			"KNIRV_MODE=headless",
		)
		log.Println("Starting backend in testnet mode (auth still required)")
	}

	// Propagate network mode and node role to sub-processes (backend_server, KNIRVGATEWAY).
	// KNIRVGATEWAY inherits these via os.Environ() and provisions its tunnel
	// from KNIRV_PUBLIC_URL, keeping device authorization and public ingress on
	// one origin for testnet, production, devnet, and enterprise deployments.
	networkMode := app.config.NetworkMode
	if networkMode == "" {
		networkMode = "testnet"
	}
	env = append(env, "KNIRV_NETWORK_MODE="+networkMode)
	// Keep the embedded Gateway, CLI-facing services, and xiond subprocess on
	// the same Xion network selected by the server wrapper.
	xionChainID := strings.TrimSpace(os.Getenv("XION_CHAIN_ID"))
	if xionChainID == "" {
		switch strings.ToLower(strings.TrimSpace(networkMode)) {
		case "production", "prod", "mainnet":
			xionChainID = "xion-mainnet-1"
		case "development", "dev", "devnet", "local":
			xionChainID = "xion-local-testnet-1"
		default:
			xionChainID = "xion-testnet-2"
		}
	}
	env = append(env, "XION_CHAIN_ID="+xionChainID)
	if strings.TrimSpace(os.Getenv("XION_HOME")) == "" {
		if appDataDir, err := getAppDataDir(); err == nil {
			env = append(env, "XION_HOME="+filepath.Join(appDataDir, "xion"))
		}
	}
	// 8.9 (a): propagate the validation service endpoint + token-file handoff to the
	// graph child (KNIRVGRAPH, spawned by backend_server). See
	// appendValidationServiceChildEnv for the fail-closed rules (unix-socket only).
	env = appendValidationServiceChildEnv(app.config, env)

	// Node role is decided in exactly one place: noderole.Resolve. This block
	// gathers the key-file facts it needs, propagates the credentialed
	// environment those keys imply, and renders the decision for the children.
	rootKeyPath := bootkey.FindRootKey()
	bootKeyPath := bootkey.FindBootKey()

	var rootCreds *bootkey.RootKeyCloudflareCreds
	var bootContent *bootkey.Content
	var keyLoadErr error
	var tunnelCands tunnelTokenCandidates

	if rootKeyPath != "" {
		// Pass the resolved key path using both names understood by the two
		// independently-versioned server modules. The launcher discovers keys
		// through ORACLE_KEY_PATH, while backend_server's config loader resolves
		// KNIRV_ROOT_KEY_PATH before it initializes KNIRVORACLE. Without the
		// latter, a valid key found in a noncanonical location is lost across the
		// process boundary and the oracle silently remains inactive.
		env = setChildEnv(env, "ORACLE_KEY_PATH", rootKeyPath)
		env = setChildEnv(env, "KNIRV_ROOT_KEY_PATH", rootKeyPath)
		log.Printf("[KEY] Root node: root.key at %s", rootKeyPath)

		// Propagate Cloudflare credentials from root.key so KNIRVGATEWAY can start
		// its tunnels on Root nodes the same way it does for Bootnodes (from
		// boot.key, below). Requires ORACLE_KEY_PASSWORD to already be set.
		rootCreds, keyLoadErr = bootkey.LoadRootKeyCloudflareCreds()
		if rootCreds != nil && rootCreds.RootPrivateKeyHex != "" {
			// Keep the decrypted root key in process memory for the root tx-chain
			// registry-record publisher. Never written to env/args/files/logs.
			app.rootPrivateKeyHex = rootCreds.RootPrivateKeyHex
			// Derive this root node's immutable network-registry id and set it in the
			// launcher process, overriding any inherited value (P4).
			app.configureNodeRegistrationID(true, rootCreds.RootPrivateKeyHex)
		}
		if rootCreds != nil {
			if rootCreds.CloudflareAPIToken != "" {
				env = append(env, "CLOUDFLARE_API_TOKEN="+rootCreds.CloudflareAPIToken)
			}
			if rootCreds.CloudflareZoneID != "" {
				env = append(env, "CLOUDFLARE_ZONE_ID="+rootCreds.CloudflareZoneID)
			}
			if rootCreds.CloudflareAccountID != "" {
				env = append(env, "CLOUDFLARE_ACCOUNT_ID="+rootCreds.CloudflareAccountID)
			}
			// Tunnel tokens never enter the child environment. They reach the gateway only
			// through the token file written in startBackend (applyGatewayTunnelTokenEnv).
			tunnelCands = tunnelTokenCandidates{
				Mainnet: rootCreds.CloudflareMainnetTunnelToken,
				Testnet: rootCreds.CloudflareTestnetTunnelToken,
				Oracle:  rootCreds.CloudflareOracleTunnelTok,
			}
			log.Println("[KEY] Cloudflare credentials loaded from root.key")

			// Derive the Validation Chain checkpoint signer from root.key's root
			// private key — the same identity KNIRVORACLE itself represents on a
			// Root node — unless the operator already set an explicit override.
			// Set in this process's own environment (not the child env slice
			// above) since startValidationChain runs here in KNIRVSERVER, not in
			// the backend_server subprocess.
			if strings.TrimSpace(os.Getenv("KNIRV_VALIDATION_SERVICE_PRIVATE_KEY")) == "" &&
				strings.TrimSpace(os.Getenv("KNIRV_VALIDATION_SERVICE_KEY_FILE")) == "" &&
				rootCreds.RootPrivateKeyHex != "" {
				os.Setenv("KNIRV_VALIDATION_SERVICE_PRIVATE_KEY", rootCreds.RootPrivateKeyHex)
				log.Println("[KEY] Validation Chain checkpoint signer derived from root.key")
			}
		} else if keyLoadErr != nil {
			log.Printf("[KEY] root.key found but Cloudflare credentials could not be loaded: %v", keyLoadErr)
			log.Printf("[KEY] Set ORACLE_KEY_PASSWORD to unlock root.key credentials, or export CLOUDFLARE_API_TOKEN/CLOUDFLARE_ZONE_ID directly")
		}
	} else {
		bootContent, keyLoadErr = bootkey.Load()
		if bootContent != nil {
			if bootContent.RegistrationID != "" {
				env = append(env, "KNIRV_NODE_REGISTRATION_ID="+bootContent.RegistrationID)
			}
			if bootContent.CloudflareAPIToken != "" {
				env = append(env, "CLOUDFLARE_API_TOKEN="+bootContent.CloudflareAPIToken)
			}
			if bootContent.CloudflareZoneID != "" {
				env = append(env, "CLOUDFLARE_ZONE_ID="+bootContent.CloudflareZoneID)
			}
			if bootContent.CloudflareAccountID != "" {
				env = append(env, "CLOUDFLARE_ACCOUNT_ID="+bootContent.CloudflareAccountID)
			}
			// Tunnel tokens never enter the child environment (see the root.key branch).
			tunnelCands = tunnelTokenCandidates{
				Mainnet: bootContent.CloudflareMainnetTunnelToken,
				Testnet: bootContent.CloudflareTestnetTunnelToken,
				Oracle:  bootContent.CloudflareOracleTunnelToken,
			}
			log.Printf("Boot node detected: registration_id=%s", bootContent.RegistrationID)

			// Derive the Validation Chain checkpoint signer from boot.key's master
			// wallet key on Bootnodes that have no root.key, mirroring the Root
			// node derivation above, unless the operator already set an explicit
			// override.
			if strings.TrimSpace(os.Getenv("KNIRV_VALIDATION_SERVICE_PRIVATE_KEY")) == "" &&
				strings.TrimSpace(os.Getenv("KNIRV_VALIDATION_SERVICE_KEY_FILE")) == "" &&
				bootContent.MasterWalletKeyHex != "" {
				os.Setenv("KNIRV_VALIDATION_SERVICE_PRIVATE_KEY", bootContent.MasterWalletKeyHex)
				log.Println("[KEY] Validation Chain checkpoint signer derived from boot.key")
			}
		} else if bootKeyPath != "" {
			// boot.key present but couldn't decrypt — still mark as bootnode role.
			log.Printf("Boot node detected (boot.key found) but decryption failed: %v", keyLoadErr)
			log.Printf("Set BOOT_KEY_PASSWORD to unlock boot.key credentials at startup")
		}
		// Non-root nodes must never register under a root-derived or inherited
		// KNIRV_NODE_REGISTRATION_ID (P4).
		app.configureNodeRegistrationID(false, "")
	}

	// One decision, rendered for every child. A privileged role is never
	// inherited without its key file, and a locked key file keeps its kind but
	// marks the node Degraded.
	resolution := noderole.Resolve(noderole.Inputs{
		RootKeyPath:  rootKeyPath,
		BootKeyPath:  bootKeyPath,
		RootUnlocked: rootCreds != nil,
		BootUnlocked: bootContent != nil,
	})
	app.roleResolution.Store(&resolution)
	roleEnv := resolution.ChildEnv()
	roleKeys := make([]string, 0, len(roleEnv))
	for key := range roleEnv {
		roleKeys = append(roleKeys, key)
	}
	sort.Strings(roleKeys)
	for _, key := range roleKeys {
		env = setChildEnv(env, key, roleEnv[key])
	}
	roleSource := "none"
	if resolution.KeyPath != "" {
		roleSource = filepath.Base(resolution.KeyPath)
	}
	log.Println(resolution.LogLine(roleSource))
	for _, ignored := range resolution.Ignored {
		log.Printf("[ROLE] WARN: %s", ignored)
	}

	if controlSocket := defaultAgentControlSocketPath(mustAppDataDir()); controlSocket != "" {
		env = append(env, fmt.Sprintf("KNIRV_AGENT_CONTROL_SOCKET=%s", controlSocket))
	}

	// The backend reports the secrets backend the launcher resolved (same value in
	// every deployment class).
	if mode, err := secretsBackendMode(); err == nil {
		env = append(env, secretsBackendEnv+"="+mode)
	}

	// ORACLE_KEY_PASSWORD is passed only when the backend must decrypt a key file
	// itself: a key file is present AND the backend was not handed an OpenBao role
	// token. Under the OpenBao handoff the child never receives the password
	// (OpenBao 2a.5: no password in child environments under the Bao backend).
	// Without it the backend cannot decrypt root.key and skips those secrets.
	if pwd := os.Getenv("ORACLE_KEY_PASSWORD"); pwd != "" {
		switch {
		case resolution.KeyPath == "":
			log.Printf("[KEY] ORACLE_KEY_PASSWORD not passed to backend: no key file present")
		case baoBackendHandedOff:
			log.Printf("[KEY] ORACLE_KEY_PASSWORD not passed to backend: secrets served via OpenBao handoff")
		default:
			env = append(env, fmt.Sprintf("ORACLE_KEY_PASSWORD=%s", pwd))
		}
	}

	env = factualityEmbeddingEnv(env, viper.GetViper())
	// Strip KNIRV_BAO_TOKEN from the final backend env (Q87); buildBackendEnv already
	// strips the base, this covers anything appended after it.
	env, tunnelTokenPath, tunnelTokenErr := applyGatewayTunnelTokenEnv(env, networkMode, tunnelCands, runDir)
	if tunnelTokenErr != nil {
		log.Printf("ERROR: gateway tunnel token file not written: %v; the gateway starts without a tunnel token (no environment fallback)", tunnelTokenErr)
	} else if tunnelTokenPath != "" {
		log.Print(gatewayTunnelTokenNotice(tunnelTokenPath, selectGatewayTunnelToken(networkMode, tunnelCands)))
	}
	app.backendCmd.Env = childEnv(env)
	app.backendCmd.Stdout = os.Stdout
	app.backendCmd.Stderr = os.Stderr

	if err := startBackendChild(runDir, app.backendCmd); err != nil {
		_ = removeGatewayTunnelTokenFile(runDir)
		return fmt.Errorf("failed to start unified backend: %w", err)
	}

	log.Printf("Unified backend started (PID: %d)", app.backendCmd.Process.Pid)

	// Wait for backend to accept connections on its health endpoint.
	var healthURL string
	var client *http.Client

	if app.config.BackendSocket != "" {
		healthURL = "http://localhost/health"
		client = newBackendHealthClient(unixSocketTransport(app.config.BackendSocket))
	} else {
		healthURL = fmt.Sprintf("http://localhost:%d/health", app.config.BackendPort)
		client = newBackendHealthClient(nil)
	}

	// backend_server starts KNIRVGATEWAY synchronously as part of its own Start()
	// sequence (KNIRV_CORP/packages/server/backend_server/cmd/backend_server/main.go),
	// and KNIRVGATEWAY's own health wait budgets up to StartTimeout (30s, see
	// pkg/knirvgateway/manager.go) before giving up and letting backend_server
	// continue. So backend_server's own /health endpoint can legitimately take
	// well over 30s to come up. On a cold root-node launch the serial chain,
	// gateway, arena, and provider health waits can take more than five minutes;
	// the former 150s deadline exited the launcher while the backend continued
	// correctly booting in the background. The default leaves headroom for that
	// valid first-run path and can be adjusted by an operator when needed.
	backendHealthTimeout := configuredBackendHealthTimeout()
	deadline := time.Now().Add(backendHealthTimeout)
	// Readiness is a dependency snapshot built from real observations. The
	// backend /health answer is one required row. Optional rows (VLM, root
	// registry) are logged on change and never block. Nothing is printed on a
	// timer: a line is written only when a row or the aggregate changes.
	readiness := newReadinessTracker(time.Now, log.Printf)
	_ = readiness.Observe(readinessBackendComponent, true, ReadinessStarting, "waiting for backend health endpoint")
	for time.Now().Before(deadline) {
		// The internal token makes the backend include its component rows. A
		// 503 with status "starting" is still starting, not failed.
		probe := probeBackendHealth(client, healthURL, app.internalAuthToken)
		healthy, reason := backendHealthReadiness(probe)
		if healthy {
			_ = readiness.Observe(readinessBackendComponent, true, ReadinessReady, "health endpoint ok")
		} else {
			_ = readiness.Observe(readinessBackendComponent, true, ReadinessStarting, reason)
		}
		if probe.HasComponents {
			observeBackendComponents(readiness, probe.Components)
		}
		app.observeReadinessSources(readiness)
		if healthy && readiness.Ready() {
			if app.config.BackendSocket != "" {
				log.Printf("Backend ready on socket %s", app.config.BackendSocket)
			} else {
				log.Printf("Backend ready on port %d", app.config.BackendPort)
			}
			return nil
		}
		time.Sleep(500 * time.Millisecond)
	}
	return &backendHealthTimeoutError{
		timeout:  backendHealthTimeout,
		blocking: readiness.BlockingSummary(),
	}
}

// backendHealthTimeoutError is deliberately distinct from a child-start or
// configuration error. Only an otherwise-running backend that has not reached
// readiness is safe to restart automatically.
type backendHealthTimeoutError struct {
	timeout  time.Duration
	blocking string
}

func (e *backendHealthTimeoutError) Error() string {
	return fmt.Sprintf("unified backend did not become healthy within %s (not ready: %s)", e.timeout, e.blocking)
}

const (
	// A cold root-node launch starts several services serially and can also
	// provision local model assets. Eight minutes is shorter than a legitimate
	// first start on a slower disk or network.
	defaultBackendHealthTimeout = 30 * time.Minute
	defaultBackendStartAttempts = 2
	backendRestartBackoff       = 5 * time.Second
)

// configuredBackendHealthTimeout reads KNIRV_BACKEND_HEALTH_TIMEOUT. Values below
// 30 seconds or above one hour are rejected so a typo cannot make startup fail
// immediately or wait indefinitely.
func configuredBackendHealthTimeout() time.Duration {
	raw := strings.TrimSpace(os.Getenv("KNIRV_BACKEND_HEALTH_TIMEOUT"))
	if raw == "" {
		return defaultBackendHealthTimeout
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d < 30*time.Second || d > time.Hour {
		log.Printf("Invalid KNIRV_BACKEND_HEALTH_TIMEOUT=%q; using %s", raw, defaultBackendHealthTimeout)
		return defaultBackendHealthTimeout
	}
	return d
}

// configuredBackendStartAttempts controls complete backend start attempts. A
// health probe is retried within each attempt; this setting controls the extra
// restart after a full readiness timeout. It is intentionally small because a
// configuration or asset problem should remain visible to the operator.
func configuredBackendStartAttempts() int {
	raw := strings.TrimSpace(os.Getenv("KNIRV_BACKEND_START_ATTEMPTS"))
	if raw == "" {
		return defaultBackendStartAttempts
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || n > 3 {
		log.Printf("Invalid KNIRV_BACKEND_START_ATTEMPTS=%q; using %d", raw, defaultBackendStartAttempts)
		return defaultBackendStartAttempts
	}
	return n
}

// startBackendWithRetries retries only a complete, timed-out readiness attempt.
// startBackend already retries individual /health probes; restarting here gives a
// child stuck during first-run provisioning one clean second attempt without
// hiding immediate launch/configuration failures.
var backendRetrySleep = time.Sleep

func retryBackendStart(attempts int, start func() error, stop func()) error {
	for attempt := 1; attempt <= attempts; attempt++ {
		err := start()
		if err == nil {
			return nil
		}

		var timedOut *backendHealthTimeoutError
		if !errors.As(err, &timedOut) || attempt == attempts {
			return err
		}

		log.Printf("Backend readiness attempt %d/%d timed out after %s (%s); restarting in %s", attempt, attempts, timedOut.timeout, timedOut.blocking, backendRestartBackoff)
		stop()
		backendRetrySleep(backendRestartBackoff)
	}
	return errors.New("backend startup attempts exhausted")
}

func (app *ServerApp) startBackendWithRetries() error {
	return retryBackendStart(configuredBackendStartAttempts(), app.startBackend, func() {
		app.stopBackend()
		app.backendCmd = nil
	})
}

func ollamaHarnessEnv() []string {
	keys := []struct{ yaml, env string }{
		{"icme.ollama_enabled", "KNIRV_OLLAMA_ENABLED"},
		{"icme.ollama_base_url", "KNIRV_OLLAMA_BASE_URL"},
		{"icme.ollama_server_url", "KNIRV_OLLAMA_SERVER_URL"},
		{"icme.ollama_server_sha256", "KNIRV_OLLAMA_SERVER_SHA256"},
		{"icme.ollama_version", "KNIRV_OLLAMA_VERSION"},
		{"icme.ollama_embedding_model", "KNIRV_OLLAMA_EMBEDDING_MODEL"},
		{"icme.ollama_embedding_digest", "KNIRV_OLLAMA_EMBEDDING_DIGEST"},
	}
	out := make([]string, 0, len(keys))
	for _, key := range keys {
		if !viper.IsSet(key.yaml) {
			continue
		}
		out = append(out, fmt.Sprintf("%s=%v", key.env, viper.Get(key.yaml)))
	}
	return out
}

func backendCommandArgs(configFile string, autoStartModels, autoStartPipeline, autoStartDirect, autoStartDirectJitter, autoStartLlama bool, llamaSocket string) []string {
	args := make([]string, 0, 6)
	if configFile != "" {
		args = append(args, "--config", configFile)
	}
	if autoStartModels {
		args = append(args, "-models")
	}
	if autoStartPipeline {
		args = append(args, "-pipeline")
	}
	if autoStartDirect {
		args = append(args, "-direct")
		if autoStartDirectJitter {
			args = append(args, "-direct-jitter")
		}
	}
	if autoStartLlama {
		args = append(args, "-llama", "-llama-socket", llamaSocket)
	}
	return args
}

func mustAppDataDir() string {
	if dir, err := getAppDataDir(); err == nil {
		return dir
	}
	return filepath.Join(os.TempDir(), "knirvserver", "data")
}

// stopBackend stops the unified backend service
func (app *ServerApp) stopBackend() {
	// The gateway token file lives only while this launcher's backend runs.
	if runDir, err := runDirFn(); err == nil {
		defer func() {
			if err := removeGatewayTunnelTokenFile(runDir); err != nil {
				log.Printf("WARN: gateway tunnel token dir not removed on stop: %v", err)
			}
		}()
	}
	if app.backendCmd != nil && app.backendCmd.Process != nil {
		pid := app.backendCmd.Process.Pid
		log.Printf("Stopping unified backend (PID: %d)", pid)
		if runDir, err := runDirFn(); err == nil {
			defer pidstop.ForgetNamed(runDir, backendRecord, pid)
		}

		// Send SIGTERM for graceful shutdown
		if err := app.backendCmd.Process.Signal(syscall.SIGTERM); err != nil {
			log.Printf("Failed to signal backend PID %d: %v — force killing", pid, err)
			app.backendCmd.Process.Kill()
			app.backendCmd.Wait() // reap the zombie
			return
		}

		// Wait with a timeout, then escalate to SIGKILL.
		// Without this timeout a stuck backend would block shutdown forever.
		done := make(chan error, 1)
		go func() { done <- app.backendCmd.Wait() }()
		select {
		case err := <-done:
			if err != nil {
				log.Printf("Backend PID %d stopped: %v", pid, err)
			} else {
				log.Printf("Backend PID %d stopped gracefully", pid)
			}
		case <-time.After(30 * time.Second):
			log.Printf("Backend PID %d did not stop within 30s — sending SIGKILL", pid)
			app.backendCmd.Process.Kill()
			// Wait briefly for the goroutine to reap the zombie.
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				log.Printf("Warning: backend PID %d Wait() did not complete after Kill() — zombie possible", pid)
			}
			log.Printf("Backend PID %d force killed", pid)
		}
	}
}

// uloraDataDir is ulorad's data directory under the app data dir. It is the same
// path KNIRVGRAPH resolves from KNIRV_APP_DATA_DIR/ulora, where ulorad writes its
// auth_token file, so both sides agree without a copy step.
func uloraDataDir(appDataDir string) string {
	return filepath.Join(appDataDir, "ulora")
}

// uloraServiceEnv is the environment the launcher gives ulorad: the bearer token,
// its socket, its data directory and its binary path, all under appDataDir. The
// launcher builds the backend env from it, and tests pin the ULORA_DATA_DIR line.
func uloraServiceEnv(appDataDir, authToken string) []string {
	return []string{
		fmt.Sprintf("ULORA_AUTH_TOKEN=%s", authToken),
		fmt.Sprintf("ULORA_SOCKET_PATH=%s", filepath.Join(appDataDir, "sockets", "ulora.sock")),
		fmt.Sprintf("ULORA_DATA_DIR=%s", uloraDataDir(appDataDir)),
		fmt.Sprintf("ULORA_BINARY_PATH=%s", filepath.Join(appDataDir, "bin", "ulorad")),
	}
}

// startULoRA extracts the embedded ulorad (pkg/knirvulora) and starts it before
// backend_server so downstream services can use its socket from their first request.
func (app *ServerApp) startULoRA() error {
	appDataDir, err := getAppDataDir()
	if err != nil {
		return fmt.Errorf("resolve ulora app data directory: %w", err)
	}
	binPath, err := knirvulora.ExtractEmbeddedBinary(filepath.Join(appDataDir, "bin"))
	if err != nil {
		return fmt.Errorf("extract ulorad: %w", err)
	}
	app.uloraManager = knirvulora.NewManager(knirvulora.ManagerConfig{
		BinaryPath: binPath,
		SocketPath: filepath.Join(appDataDir, "sockets", "ulora.sock"),
		DataDir:    uloraDataDir(appDataDir),
		AuthToken:  app.internalAuthToken,
	})
	return app.uloraManager.Start(context.Background())
}

// validateProductionCredentials ensures that either root.key (root node) or
// boot.key (bootnode) is present and valid before the server starts in production
// mode. Returns a non-nil error with a specific, actionable message on failure.
//
// Root node: root.key must exist; warns if ORACLE_KEY_PASSWORD is unset.
// Bootnode: boot.key must decrypt successfully; JWTSecret, CloudflareAPIToken,
// and CloudflareZoneID must be non-empty.
func validateProductionCredentials() error {
	rootKeyPath := bootkey.FindRootKey()
	bootKeyExists := bootkey.Exists()

	if rootKeyPath == "" && !bootKeyExists {
		searched := make([]string, 0, 20)
		for _, p := range bootkey.RootKeyCandidatePaths() {
			searched = append(searched, "  root.key: "+p)
		}
		for _, p := range bootkey.CandidatePaths() {
			searched = append(searched, "  boot.key: "+p)
		}
		return fmt.Errorf(
			"production mode requires root.key (root node) or boot.key (bootnode).\n"+
				"Neither was found in any of these locations:\n%s\n\n"+
				"Options:\n"+
				"  • Root node:  place root.key in one of the locations above\n"+
				"  • Bootnode:   place boot.key in one of the locations above and set BOOT_KEY_PASSWORD\n"+
				"  • Testnet:    omit -prod/-dev to bypass credential checks (testnet is the default)\n"+
				"  • Override:   set ORACLE_KEY_PATH or KNIRV_BOOT_KEY_PATH env vars",
			strings.Join(searched, "\n"),
		)
	}

	if rootKeyPath != "" {
		if os.Getenv("ORACLE_KEY_PASSWORD") == "" {
			log.Printf("[KEY] WARNING: root.key found at %s but ORACLE_KEY_PASSWORD is not set", rootKeyPath)
			log.Printf("[KEY]          The oracle service will start degraded — set ORACLE_KEY_PASSWORD to enable it")
		} else {
			log.Printf("[KEY] Root node credentials: root.key at %s", rootKeyPath)
		}
		return nil
	}

	// Bootnode validation.
	if os.Getenv("BOOT_KEY_PASSWORD") == "" {
		return fmt.Errorf(
			"boot.key found but BOOT_KEY_PASSWORD is not set.\n" +
				"Set BOOT_KEY_PASSWORD to the decryption password for boot.key.\n" +
				"The server cannot start in production mode without decrypted credentials.",
		)
	}

	content, err := bootkey.Load()
	if err != nil {
		return fmt.Errorf(
			"boot.key decryption failed: %w\n"+
				"Verify BOOT_KEY_PASSWORD is correct for this boot.key file",
			err,
		)
	}

	var missing []string
	if content.JWTSecret == "" {
		missing = append(missing, "JWTSecret (field 10)")
	}
	if content.CloudflareAPIToken == "" {
		missing = append(missing, "CloudflareAPIToken (field 18)")
	}
	if content.CloudflareZoneID == "" {
		missing = append(missing, "CloudflareZoneID (field 19)")
	}
	if content.CloudflareAccountID == "" {
		missing = append(missing, "CloudflareAccountID (field 20)")
	}
	if len(missing) > 0 {
		return fmt.Errorf(
			"boot.key is missing required fields: %s\n"+
				"Re-provision boot.key using the KNIRV onboarding CLI.\n"+
				"All required fields must be populated before the server can start in production mode.",
			strings.Join(missing, ", "),
		)
	}

	log.Printf("[KEY] Bootnode credentials valid (registration_id=%s)", content.RegistrationID)
	return nil
}

// Start starts the KNIRV-SERVER application
func (app *ServerApp) Start() (err error) {
	// Any failure below stops whatever already started, through the same ordered path as a
	// normal exit (Stop), before the error reaches main. Nothing is stopped on success.
	defer func() {
		if err != nil {
			app.stopAfterFailedStart(err)
		}
	}()

	if err := ensureMainHTTPPortFree(app.config.Port); err != nil {
		return err
	}

	if err := app.startAgentControl(); err != nil {
		return err
	}

	// Validate credentials before any service starts. Fail fast in production.
	if !app.config.Testnet {
		if err := validateProductionCredentials(); err != nil {
			return fmt.Errorf("credential validation failed: %w", err)
		}
	}

	// Provision TLS certificate from Cloudflare Origin CA when running in production
	// with boot.key credentials. Safe no-op when credentials are absent (dev/testnet).
	if !app.config.Testnet {
		if bootContent, _ := bootkey.Load(); bootContent != nil {
			certFile := viper.GetString("security.tls_cert_file")
			keyFile := viper.GetString("security.tls_key_file")
			if certFile == "" {
				certFile = tlsprovider.DefaultCertFile
			}
			if keyFile == "" {
				keyFile = tlsprovider.DefaultKeyFile
			}
			tlsCtx, tlsCancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer tlsCancel()
			if err := tlsprovider.EnsureCertificate(tlsCtx, bootContent.CloudflareAPIToken, bootContent.CloudflareZoneID, certFile, keyFile); err != nil {
				log.Printf("[TLS] WARNING: certificate provisioning failed: %v", err)
				log.Printf("[TLS] Server will continue without TLS — configure a reverse proxy or fix credentials")
			} else {
				// Background goroutine renews the cert before it expires.
				// Uses the same context lifecycle as the server; cancelled on Stop().
				tlsprovider.StartAutoRenew(context.Background(), bootContent.CloudflareAPIToken, bootContent.CloudflareZoneID, certFile, keyFile, 0)
			}
		}
	}

	baoCtx, baoCancel := context.WithTimeout(context.Background(), 2*time.Minute)
	if err := app.startOpenBao(baoCtx); err != nil {
		if mode, _ := secretsBackendMode(); mode == "bao" {
			baoCancel()
			return fmt.Errorf("%s=bao: OpenBao did not start (fail closed): %w", secretsBackendEnv, err)
		}
		log.Printf("WARN: OpenBao was not started: %v", err)
	}
	baoCancel()

	production := strings.EqualFold(strings.TrimSpace(app.config.NetworkMode), "production")
	requiredServices := []struct {
		name  string
		start func(context.Context) error
	}{
		{"IPFS", app.startIPFS},
		{"Xion", app.startXion},
	}
	for _, service := range requiredServices {
		if err := service.start(context.Background()); err != nil {
			if err := handleBootStartFailure(service.name, err, production); err != nil {
				return err
			}
		}
	}

	if err := app.startULoRA(); err != nil {
		return err
	}

	// KNIRVGRAPH runs before backend_server, which is told not to start its own
	// copy (graphOwnershipEnv). A failure is logged and the launcher keeps going.
	app.startKNIRVGraphOptional()

	// Local inference: exports the MiniCPM variables for HEAD, then starts its
	// supervisor in the background. Must precede startBackend (children inherit env).
	app.startLocalInference()

	// Start backend (spawns KNIRVORACLE among other services). A cold backend
	// gets one clean retry after a full readiness timeout.
	if err := app.startBackendWithRetries(); err != nil {
		return err
	}

	// Transaction Chain starts only after KNIRVORACLE is confirmed healthy,
	// since Oracle must fund every Transaction Chain wallet's provisional
	// balance pool (see startTransactionChain / fundRootKeyHolderWallet).
	if err := app.startTransactionChain(context.Background()); err != nil {
		return err
	}

	// Validation Chain is initialized last, after KNIRVORACLE has had a
	// chance to start and establish its tunnel endpoint through
	// KNIRVGATEWAY — its checkpoint runtime registers with KNIRVORACLE on
	// first run, and doing that before Oracle's tunnel is reachable just
	// wastes the first attempt (see startValidationChain).
	if err := app.startValidationChain(context.Background()); err != nil {
		return err
	}

	// Authority records (Task 2b.1): observe mode only, never fatal. Started after
	// the Validation Chain so its Oracle registration has the same chance to succeed.
	if err := app.startAuthority(context.Background()); err != nil {
		log.Printf("Warning: authority service was not started: %v", err)
	}

	// KNIRVMONITOR starts last: it only probes the other embedded services,
	// nothing depends on it, and a failure to start it must never block the
	// rest of KNIRVSERVER from coming up.
	if err := app.startMonitor(context.Background()); err != nil {
		log.Printf("Warning: KNIRVMONITOR was not started: %v", err)
	}

	// Root tx-chain registry record (root tx-chain design rev 2): a ROOT node
	// publishes its signed root-tx-chain RegistryRecord to REGISTRY.KNIRV.NETWORK.
	// Non-root nodes publish nothing. Runs in the background with bounded retries
	// so a stalled or unreachable Worker cannot block startup; it is never fatal.
	// The key is read from process memory only.
	if app.rootPrivateKeyHex != "" {
		go app.maybePublishRootRegistry(context.Background(), app.rootPrivateKeyHex)
		// Startup fingerprint comparison of root.key against KNIRVORACLE's trusted key.
		// Logs 8-hex fingerprints only; never blocks or fails startup.
		go checkRootKeyFingerprintWhenReady(context.Background(), oracleGatewayURL(app.config), app.rootPrivateKeyHex)
	}

	// KNIRVGATEWAY owns bootnode discovery registration.  It advertises the
	// externally reachable P2P endpoint (resolved public IP, P2P port, and
	// public tunnel hostname).  Do not also register from the launcher: this
	// process only owns the internal HTTP listener (usually 0.0.0.0:8090),
	// which is neither a public node address nor a P2P endpoint.  A second
	// registration here overwrote/competed with the gateway record and, behind
	// Cloudflare Tunnel, was rejected because the bind address is private.
	log.Printf("Network discovery registration is managed by KNIRVGATEWAY")

	// Create HTTP server
	// WriteTimeout is 0 (disabled) so SSE and long-lived streaming responses are
	// not killed by the server. ReadTimeout still guards against slow-loris attacks.
	app.server = &http.Server{
		Addr: fmt.Sprintf("%s:%d", app.config.Host, app.config.Port),
		// Only /health and /version are public on TCP; the rest is served on the
		// internal app socket behind KNIRVGATEWAY (see publicTCPHandler).
		Handler:     publicTCPHandler(app.router),
		ReadTimeout: 15 * time.Second,
		IdleTimeout: 120 * time.Second,
	}

	// Start server in goroutine
	go func() {
		log.Printf("Starting KNIRV-SERVER on %s:%d", app.config.Host, app.config.Port)
		if err := app.server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("Failed to start server: %v", err)
		}
	}()

	// DEC-2 boot-node enrollment server: an internal Unix-domain socket, never registered
	// on the public HTTP listener (Rule 2). KNIRVGATEWAY proxies POST /enroll/{step} to
	// this socket (ENROLL_SOCKET_PATH, passed by backend_server). Enabled via
	// KNIRV_ENROLL_SOCKET. Non-fatal: a failure here is logged and never blocks startup.
	go app.startEnrollSocket(context.Background())
	// KNIRVSERVER's native proof API and proof ledger: internal Unix sockets only,
	// proxied by KNIRVGATEWAY (KNIRVPROOF_SOCKET_PATH / GIT_SOCKET_PATH).
	go app.startKnirvRouteSockets(context.Background())

	// Wait for server to be ready
	time.Sleep(2 * time.Second)

	// backend_server (already running) starts the model harness: Colibri first, with
	// llama.cpp only after a Colibri failure. The MiniCPM server starts once that has
	// settled (see local_inference.go). Its failure is isolated from KNIRVSERVER.

	return nil
}

// stopAfterFailedStart stops everything a failed Start already began. It runs Stop, the
// same ordered shutdown a normal exit uses, once. Stop bounds its orderly steps with their
// own timeouts (for example the backend gets 30s of SIGTERM before SIGKILL, OpenBao 10s,
// KNIRVMONITOR 15s, agent control 30s), then reaps leftover descendants for 5s. Every step
// is nil-safe, so a failure before anything started stops nothing. The caller still returns
// the original startup error.
func (app *ServerApp) stopAfterFailedStart(cause error) {
	log.Printf("Startup failed (%v); stopping the services already started", cause)
	if err := app.Stop(); err != nil {
		log.Printf("WARN: shutdown after failed startup: %v", err)
	}
}

// Stop stops the KNIRV-SERVER application
func (app *ServerApp) Stop() error {
	// Remember everything that descends from this process (backend_server and the
	// daemons it started, ulorad, llama-server, ...). Each service has an orderly
	// stop below; the final sweep ends whatever those missed or timed out on.
	descendants := descendantPIDs(os.Getpid())

	// Stop HTTP server
	if app.server != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		if err := app.server.Shutdown(ctx); err != nil {
			log.Printf("Server shutdown error: %v", err)
		}
	}

	// Stop backend
	app.stopBackend()
	app.stopLocalInference()
	if app.uloraManager != nil {
		if err := app.uloraManager.Stop(); err != nil {
			log.Printf("Warning: stopping ulorad: %v", err)
		}
	}
	// backend_server has stopped, so nothing is still using the graph socket.
	app.stopKNIRVGraph()
	stopManagedProcess("Xion", app.xionCmd)
	stopManagedProcess("IPFS", app.ipfsCmd)

	// Stop the embedded Validation Chain / Transaction Chain subprocesses.
	if err := embedded.GetManager().Shutdown(); err != nil {
		log.Printf("Warning: embedded chain shutdown error: %v", err)
	}
	// Stop the embedded KNIRVMONITOR subprocess.
	app.stopMonitor()

	// Stop agent control plane and all running agents.
	app.stopAgentControl()
	if err := app.stopOpenBao(); err != nil {
		log.Printf("WARN: OpenBao shutdown failed: %v", err)
	}

	// Backstop: end any descendant that survived its orderly stop (a service that
	// timed out, a backend that was SIGKILLed with children of its own, ...).
	descendants = mergePIDs(descendants, descendantPIDs(os.Getpid()))
	if n := reapDescendants(descendants, 5*time.Second); n > 0 {
		log.Printf("Shutdown: %d process(es) had to be killed after their orderly stop", n)
	}

	// Clean up temp directory
	if app.tempDir != "" {
		os.RemoveAll(app.tempDir)
	}

	return nil
}

// loadSharedEnv loads the shared .env file from the working directory into the process
// environment, then scrubs KNIRV_BAO_TOKEN again (Q87 fix3). gotenv.Load re-adds any
// KNIRV_BAO_TOKEN found in .env after the init scrub has run, so the scrub runs after the
// load and removes it. Precedence matches the base code: an ambient token captured at
// process start (init) wins over a .env value, and .env supplies the token only when the
// ambient one was absent or blank. Every env-file loader in the launcher graph must go
// through this helper.
func loadSharedEnv() {
	ambient := baoAdminToken()
	// A blank ambient KNIRV_INTERNAL_AUTH_TOKEN (set but empty or whitespace) must not
	// shadow a real value in .env: gotenv.Load never overrides a variable that is present.
	// Remove only that blank entry before the load; a non-blank ambient value still wins.
	if raw, ok := os.LookupEnv(internalAuthTokenEnv); ok && strings.TrimSpace(raw) == "" {
		_ = os.Unsetenv(internalAuthTokenEnv)
	}
	_ = gotenv.Load()
	scrubBaoAdminTokenAtStartup()
	normalizeInternalAuthTokenEnv()
	if strings.TrimSpace(ambient) != "" {
		launcherBaoAdminToken = ambient
	}
}

// loadConfig loads configuration from file and environment
func loadConfig() (*Config, error) {
	// Load the shared environment before resolving the network mode or reading
	// encrypted node keys. Existing process environment values always win.
	// In particular, this makes ORACLE_KEY_PASSWORD / BOOT_KEY_PASSWORD
	// available in clean testnet launches just as they are in production.
	loadSharedEnv()
	// ORACLE_KEY_PASSWORD_FILE is resolved after .env is loaded. The password it names is
	// placed back in this process's environment for the children that read it.
	if err := resolveOracleKeyPasswordFile(); err != nil {
		return nil, err
	}

	// Parse command line flags
	var (
		configFile   = flag.String("config", "", "Path to configuration file")
		prodFlag     = flag.Bool("prod", false, "Run in production mode")
		devFlag      = flag.Bool("dev", false, "Run in development mode")
		entFlag      = flag.Bool("ent", false, "Run as an enterprise node (uses enterprise-{UserIDTag}.{domain}, domain from the config file, default knirv.com)")
		userIDTag    = flag.String("user-id-tag", "", "User identity tag for devnet or enterprise public hostname")
		modelsFlag   = flag.Bool("models", false, "Start the KNIRVMODELS ASIC driver (hasher-host/hasher-server deployment) during server initialization")
		pipelineFlag = flag.Bool("pipeline", false, "Start the KNIRVMODELS data pipeline during server initialization")
		directFlag   = flag.Bool("direct", false, "Skip CGMiner and drive the ASIC directly over raw USB (requires -models)")
		jitterFlag   = flag.Bool("direct-jitter", false, "Allow ASIC jitter hashing when -direct is enabled")
		noLlamaFlag  = flag.Bool("no-llama", false, "Do not start local inference: the model harness (Colibri first, llama.cpp on failure) or the MiniCPM vision server. On by default")
		port         = flag.Int("port", 0, "Server port (overrides config)")
		host         = flag.String("host", "", "Server host (overrides config)")
	)
	flag.Parse()

	selectedClasses := 0
	for _, selected := range []bool{*prodFlag, *devFlag, *entFlag} {
		if selected {
			selectedClasses++
		}
	}
	if selectedClasses > 1 {
		log.Fatal("Choose exactly one deployment class: -prod, -dev, or -ent")
	}
	enterpriseEnv := strings.EqualFold(strings.TrimSpace(os.Getenv("KNIRV_ENTERPRISE")), "true") || os.Getenv("KNIRV_ENTERPRISE") == "1"

	// Deployment class defaults to testnet. -prod / -dev / -ent override it; when
	// neither is passed, KNIRV_ENV or KNIRV_NETWORK_MODE may still select
	// production, development, or enterprise. This mode is propagated to sub-processes
	// via KNIRV_NETWORK_MODE (see startBackend) so they follow the same
	// convention instead of resolving their own network mode independently.
	networkMode := "testnet"
	switch {
	case *prodFlag:
		networkMode = "production"
	case *devFlag:
		networkMode = "development"
	case *entFlag || enterpriseEnv:
		networkMode = "enterprise"
	case os.Getenv("KNIRV_ENV") != "":
		networkMode = os.Getenv("KNIRV_ENV")
		log.Printf("Using environment from KNIRV_ENV: %s", networkMode)
	case os.Getenv("KNIRV_NETWORK_MODE") != "":
		networkMode = os.Getenv("KNIRV_NETWORK_MODE")
	}

	// Set config file if provided
	if *configFile != "" {
		viper.SetConfigFile(*configFile)
	} else {
		// Enterprise is a distinct deployment class, but currently shares the
		// hardened production configuration baseline. Its identity remains
		// "enterprise" in Config and all child-process environment variables.
		configName := networkMode
		if networkMode == "enterprise" {
			configName = "production"
		}
		viper.SetConfigName(configName)
		viper.SetConfigType("yaml")

		// Add canonical config directory first (highest priority)
		if configDir, err := getExtractedConfigDir(); err == nil {
			viper.AddConfigPath(configDir)
		}

		// Add local paths as fallback
		viper.AddConfigPath("./config")
		viper.AddConfigPath(".")
	}

	// Set default values
	viper.SetDefault("host", "0.0.0.0")
	viper.SetDefault("port", 8090)
	viper.SetDefault("backend_port", 8082)
	if appDataDir, err := getAppDataDir(); err == nil {
		viper.SetDefault("backend_socket", filepath.Join(appDataDir, "sockets", "backend.sock"))
	}
	viper.SetDefault("gateway_port", 8080)
	viper.SetDefault("log_level", "info")
	viper.SetDefault("domain", defaultPublicDomain)
	// A root node always needs the node-local signer for its registry record.
	// Keep OpenBao on for configurations that predate the secrets section; an
	// explicit KNIRV_SECRETS_BACKEND=file remains the operator opt-out.
	viper.SetDefault("secrets.openbao.enabled", true)
	viper.SetDefault("llama.enabled", true)
	viper.SetDefault("llama.parallel", 1)
	viper.SetDefault("testnet", networkMode == "testnet")
	viper.SetDefault("proof_max_object_bytes", int64(64<<20))
	viper.SetDefault("proof_validator_id", "")
	viper.SetDefault("proof_replica_dirs", []string{})
	if appDataDir, err := getAppDataDir(); err == nil {
		viper.SetDefault("proof_ledger_dir", filepath.Join(appDataDir, "proof-ledger"))
		viper.SetDefault("proof_chain_socket", filepath.Join(appDataDir, "sockets", "chain.sock"))
	}
	if networkMode == "production" || networkMode == "enterprise" {
		viper.SetDefault("proof_required_replicas", 3)
	} else {
		viper.SetDefault("proof_required_replicas", 1)
	}

	// Enable environment variable support
	viper.AutomaticEnv()
	viper.SetEnvPrefix("NEXUS")

	// Try to read config file
	if err := viper.ReadInConfig(); err != nil {
		if _, ok := err.(viper.ConfigFileNotFoundError); !ok {
			return nil, fmt.Errorf("error reading config file: %w", err)
		}
		log.Println("No config file found, using defaults and environment variables")
	}

	var config Config
	if err := viper.Unmarshal(&config); err != nil {
		return nil, fmt.Errorf("error unmarshaling config: %w", err)
	}
	if replicaDirs := strings.TrimSpace(os.Getenv("KNIRV_PROOF_REPLICA_DIRS")); replicaDirs != "" {
		config.ProofReplicaDirs = strings.Split(replicaDirs, string(os.PathListSeparator))
	}

	// Initialize BackendSocket if empty
	if config.BackendSocket == "" {
		if appDataDir, err := getAppDataDir(); err == nil {
			config.BackendSocket = filepath.Join(appDataDir, "sockets", "backend.sock")
		}
	}
	// KNIRVGATEWAY is TCP-only on GatewayPort — it no longer listens on a Unix
	// socket, so GatewaySocket stays empty unless explicitly configured, and
	// socketProxyTransport() falls back to http.DefaultTransport (real TCP).
	if config.GatewaySocket == "" {
		config.GatewaySocket = viper.GetString("gateway.socket_path")
	}
	if config.GatewayPort == 0 {
		config.GatewayPort = viper.GetInt("gateway.port")
		if config.GatewayPort == 0 {
			config.GatewayPort = 8080
		}
	}
	// Network mode and Testnet are derived from -prod/-dev/-ent (or their env
	// fallbacks) above, not from the config YAML, so they always win here.
	config.NetworkMode = networkMode
	config.Testnet = networkMode == "testnet"
	config.AutoStartModels = *modelsFlag
	config.AutoStartPipeline = *pipelineFlag
	config.AutoStartDirect = *directFlag
	config.AutoStartDirectJitter = *directFlag && *jitterFlag
	// Local inference is on by default. -no-llama, or llama.enabled: false in the config,
	// turns it off.
	config.AutoStartLlama = config.Llama.Enabled && !*noLlamaFlag
	config.Enterprise = networkMode == "enterprise"
	config.UserIDTag = strings.TrimSpace(*userIDTag)
	if config.UserIDTag == "" {
		config.UserIDTag = strings.TrimSpace(os.Getenv("KNIRV_USER_ID_TAG"))
	}

	// Override with command line flags
	if *port != 0 {
		config.Port = *port
	}
	if *host != "" {
		config.Host = *host
	}

	return &config, nil
}

// Run starts the complete KNIRV-SERVER lifecycle. The startup order is
// intentionally defined by ServerApp.Start and must remain unchanged.
func Run(assets Assets) {
	embeddedFiles = assets.Frontend
	backendBinary = assets.BackendBinary
	configFiles = assets.ConfigFiles
	Version = assets.Version
	BuildTime = assets.BuildTime
	GitCommit = assets.GitCommit

	// Key discovery is implemented by the SDK WASM core. Install the exact core
	// carried by this distribution before any root.key / boot.key lookup can
	// invoke it, rather than relying on a matching SDK release already existing
	// at releases.knirv.com.
	appDataDir, err := getAppDataDir()
	if err != nil {
		log.Fatalf("Failed to locate application data directory for SDK core: %v", err)
	}
	if err := embeddedbao.InstallSDKCore(appDataDir); err != nil {
		log.Fatalf("Failed to install embedded SDK core: %v", err)
	}

	// Print version information
	fmt.Printf("KNIRV-SERVER v%s (built %s, commit %s)\n", Version, BuildTime, GitCommit)

	// Extract embedded config files to app data directory
	if err := extractConfigFiles(); err != nil {
		log.Printf("Warning: Failed to extract config files: %v", err)
	}

	// Load configuration
	config, err := loadConfig()
	if err != nil {
		log.Fatalf("Failed to load config: %v", err)
	}

	// Log testnet mode if enabled
	if config.Testnet {
		log.Println("🧪 Starting KNIRV-SERVER in testnet mode")
	}

	// Create application
	app, err := NewServerApp(config)
	if err != nil {
		log.Fatalf("Failed to create application: %v", err)
	}

	// Initialize and start the updater (if enabled)
	selfPath, _ := os.Executable()

	// Load GitHub token from environment for security
	githubToken := os.Getenv("DEFAULT_GITHUB_TOKEN")

	upd := updater.New(updater.Config{
		Enabled:       viper.GetBool("updater.enabled"),
		PollInterval:  viper.GetDuration("updater.poll_interval"),
		GitHubRepo:    viper.GetString("updater.github_repo"),
		GitHubToken:   githubToken,
		AssetName:     "knirv-server",
		CurrentCommit: GitCommit,
		BinaryPath:    selfPath,
		ReexecEnv:     launcherReexecEnv,
	})
	app.upd = upd
	go upd.Start()

	// Setup signal handling
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)

	// Start application
	if err := app.Start(); err != nil {
		log.Fatalf("Failed to start application: %v", err)
	}

	// Wait for shutdown signal
	select {
	case <-sigChan:
	}
	log.Println("Shutting down... (press Ctrl+C again to force)")

	// A second signal skips the orderly stop: kill everything we started and exit.
	go func() {
		<-sigChan
		log.Println("Forced shutdown: killing all child processes")
		reapDescendants(descendantPIDs(os.Getpid()), 2*time.Second)
		os.Exit(1)
	}()

	if err := app.Stop(); err != nil {
		log.Printf("Error during shutdown: %v", err)
	}

	log.Println("KNIRV-SERVER stopped")
}

// startEnrollSocket brings up the DEC-2 boot-node enrollment server on an internal
// Unix-domain socket (Rule 2 — never on the public HTTP listener). KNIRVGATEWAY proxies
// the public POST /enroll/{step} route to this socket. It is enabled only when
// KNIRV_ENROLL_SOCKET is
// set; KNIRV_ENROLL_ROOT_PUBKEY and KNIRV_ENROLL_OPERATOR supply the trusted root
// identity the enrollment must match. Failures are logged and never block startup.
func (app *ServerApp) startEnrollSocket(ctx context.Context) {
	socketPath := os.Getenv("KNIRV_ENROLL_SOCKET")
	if socketPath == "" {
		return
	}
	rootPubKey := os.Getenv("KNIRV_ENROLL_ROOT_PUBKEY")
	operator := os.Getenv("KNIRV_ENROLL_OPERATOR")
	if rootPubKey == "" || operator == "" {
		log.Printf("enrollment socket disabled: KNIRV_ENROLL_ROOT_PUBKEY and KNIRV_ENROLL_OPERATOR are required")
		return
	}
	dataDir, err := getAppDataDir()
	if err != nil {
		log.Printf("enrollment socket disabled: %v", err)
		return
	}
	store := enroll.NewNonceStore(dataDir)

	registrationPath := strings.TrimSpace(os.Getenv("KNIRV_ENROLL_REGISTRATIONS"))
	if registrationPath == "" {
		registrationPath = filepath.Join(dataDir, "bootnode_approved_registrations.json")
	}
	expectedChainID := strings.TrimSpace(os.Getenv("KNIRV_ENROLL_CHAIN_ID"))
	admitter := newBackendEnrollmentAdmitter(app.config.BackendSocket, app.internalAuthToken)

	if expectedChainID == "" {
		log.Printf("enrollment socket disabled: KNIRV_ENROLL_CHAIN_ID is required for server-issued challenges")
		return
	}
	registrations := enroll.NewFileRegistrationStore(registrationPath)
	issuer := enroll.NewIssuer(registrations, expectedChainID, enroll.DefaultIssuanceTTL)
	srv := enroll.NewServer(enroll.SDKVerifier{}, store, rootPubKey, operator, zap.L()).
		ConfigureAdmission(expectedChainID, registrations, admitter).
		WithIssuer(issuer)
	log.Printf("enrollment admission enabled: chain=%q registrations=%s backend_socket=%s", expectedChainID, registrationPath, app.config.BackendSocket)
	if err := srv.ServeUnix(ctx, socketPath); err != nil && ctx.Err() == nil {
		log.Printf("enrollment socket stopped: %v", err)
	}
}

// knirvProofSocketPath and gitSocketPath are the internal Unix sockets for the
// native proof API (/api/v1/knirv/*) and the proof ledger (/git/*). They sit beside
// the backend socket, as monitor.sock does. KNIRVGATEWAY is passed the same paths
// (backend_server builds its gateway config from the same directory).
// An empty BackendSocket yields "" (not a path under "."), so the socket is skipped
// rather than created in the working directory.
func (app *ServerApp) knirvProofSocketPath() string {
	return app.socketInSocketsDir("knirvproof.sock")
}

func (app *ServerApp) gitSocketPath() string {
	return app.socketInSocketsDir("git.sock")
}

func (app *ServerApp) socketInSocketsDir(name string) string {
	if app.config.BackendSocket == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(app.config.BackendSocket), name)
}

// startKnirvRouteSockets serves the proof API and the proof ledger on internal Unix
// sockets (mode 0600, the owner's user only). Neither is ever bound to TCP. A failure
// is logged and does not block startup. The gateway then answers 502 for those routes.
func (app *ServerApp) startKnirvRouteSockets(ctx context.Context) {
	serve := func(name, socketPath string, handler http.Handler) {
		if handler == nil || socketPath == "" {
			log.Printf("%s socket not started: route or socket path missing", name)
			return
		}
		if err := os.MkdirAll(filepath.Dir(socketPath), 0o700); err != nil {
			log.Printf("%s socket not started: %v", name, err)
			return
		}
		// Clear a stale socket from a previous run. Remove only if the path is a
		// socket; any other file there makes Listen fail instead of being deleted.
		if fi, statErr := os.Lstat(socketPath); statErr == nil && fi.Mode()&os.ModeSocket != 0 {
			_ = os.Remove(socketPath)
		}
		ln, err := net.Listen("unix", socketPath)
		if err != nil {
			log.Printf("%s socket not started: %v", name, err)
			return
		}
		if err := os.Chmod(socketPath, 0o600); err != nil {
			_ = ln.Close()
			log.Printf("%s socket not started: chmod: %v", name, err)
			return
		}
		srv := &http.Server{Handler: handler}
		go func() {
			<-ctx.Done()
			_ = srv.Close()
		}()
		log.Printf("%s served on internal Unix socket %s", name, socketPath)
		if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed && ctx.Err() == nil {
			log.Printf("%s socket stopped: %v", name, err)
		}
	}
	// Each handler is a *gin.Engine; a nil engine is passed as a nil interface so
	// serve can detect it.
	var proof http.Handler
	if app.proofRoutes != nil {
		proof = app.proofRoutes
	}
	var git http.Handler
	if app.proofLedgerRoutes != nil {
		git = app.proofLedgerRoutes
	}
	// serve blocks until shutdown, so each listener gets its own goroutine.
	go serve("KNIRVPROOF", app.knirvProofSocketPath(), proof)
	go serve("GIT", app.gitSocketPath(), git)
	// The full router on an internal socket: KNIRVGATEWAY forwards the web app,
	// /api/*, /tunnel and /ws here. It is never bound to TCP.
	go serve("KNIRVSERVER app", app.knirvServerAppSocketPath(), app.router)
}
