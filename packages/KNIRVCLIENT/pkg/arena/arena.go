// Package arena serves the KNIRVARENA web client from inside KNIRVCLIENT.
//
// This package is Go only. The Arena is TypeScript and lives in KNIRVARENA
// (KNIRVARENA_DIR, default ../KNIRVARENA). cmd/arenabuild builds it into
// dist/, and dist/ is embedded here, so a KNIRVARENA change reaches the client
// after a rebuild with nothing copied by hand.
package arena

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
)

// Port is the fixed loopback port for the Arena. Browser storage is scoped to
// the origin, so a fixed port keeps the Arena's storage across restarts.
const Port = 47102

// Addr is the loopback address the Arena listens on.
const Addr = "127.0.0.1:47102"

// Prefix is the Arena's Vite base path.
const Prefix = "/arena/"

// RuntimeConfigPath is the document the Arena reads at startup to learn which
// server it talks to (src/config/runtimeConfig.ts).
const RuntimeConfigPath = "/arena/runtime-config.json"

// RuntimeConfig is served at RuntimeConfigPath. It names this Client, so the
// embedded Arena resolves no remote testnet or mainnet server. Network "local"
// is the value the Arena's runtimeConfig accepts for this case.
type RuntimeConfig struct {
	Network   string `json:"network"`
	ServerURL string `json:"serverUrl"`
}

// selfRuntimeConfig points the Arena at the fixed loopback address of this Client.
func selfRuntimeConfig() RuntimeConfig {
	return RuntimeConfig{Network: "local", ServerURL: "http://" + Addr}
}

func writeRuntimeConfig(w http.ResponseWriter) {
	data, err := json.Marshal(selfRuntimeConfig())
	if err != nil {
		http.Error(w, "Arena runtime config unavailable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(data)
}

//go:embed all:dist
var distFS embed.FS

// Info describes the KNIRVARENA build. Build writes it to dist/build-info.json,
// and the Arena serves it at /arena/build-info.json.
type Info struct {
	Commit     string `json:"commit"`     // KNIRVARENA HEAD at build time
	PathCommit string `json:"pathCommit"` // last commit touching KNIRVARENA
	Dirty      bool   `json:"dirty"`      // uncommitted changes at build time
	BuiltAt    string `json:"builtAt"`    // RFC 3339, UTC
}

// Handler serves the embedded Arena under /arena/. Unknown paths under /arena/
// fall back to index.html so the Arena's client-side routes work.
func Handler() (http.Handler, error) {
	sub, err := fs.Sub(distFS, "dist")
	if err != nil {
		return nil, err
	}
	files := http.FileServer(http.FS(sub))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, Prefix) {
			http.NotFound(w, r)
			return
		}
		if r.URL.Path == RuntimeConfigPath {
			writeRuntimeConfig(w)
			return
		}
		if _, err := fs.Stat(sub, "index.html"); err != nil {
			http.Error(w, "The Arena bundle is not built into this client. Run make client-arena.", http.StatusServiceUnavailable)
			return
		}
		rel := strings.TrimPrefix(r.URL.Path, Prefix)
		if rel == "" {
			rel = "index.html"
		}
		if _, err := fs.Stat(sub, rel); err != nil {
			rel = "index.html"
		}
		w.Header().Set("Cache-Control", "no-store")
		if rel == "index.html" {
			// FileServer redirects /index.html to /, so write the page bytes directly.
			data, err := fs.ReadFile(sub, rel)
			if err != nil {
				http.Error(w, "Arena index is missing", http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write(data)
			return
		}
		r2 := r.Clone(r.Context())
		r2.URL.Path = "/" + rel
		files.ServeHTTP(w, r2)
	}), nil
}

// BuildInfo reads the build record embedded with the Arena bundle.
func BuildInfo() (Info, error) {
	var info Info
	data, err := fs.ReadFile(distFS, "dist/build-info.json")
	if err != nil {
		return info, fmt.Errorf("Arena build record missing: %w", err)
	}
	if err := json.Unmarshal(data, &info); err != nil {
		return info, fmt.Errorf("Arena build record unreadable: %w", err)
	}
	return info, nil
}

var server struct {
	sync.Mutex
	base     string       // http://127.0.0.1:47102 once started
	listener net.Listener // held so stopForTest can free Addr
}

// Start binds the Arena to Addr and serves it in the background, once.
// If the port is taken it returns an error. It never kills the holder.
func Start() (string, error) {
	server.Lock()
	defer server.Unlock()
	if server.base != "" {
		return server.base, nil
	}
	handler, err := Handler()
	if err != nil {
		return "", fmt.Errorf("load embedded Arena: %w", err)
	}
	listener, err := net.Listen("tcp", Addr)
	if err != nil {
		return "", fmt.Errorf("listen for Arena on %s: %w", Addr, err)
	}
	go func() { _ = http.Serve(listener, handler) }()
	server.listener = listener
	server.base = "http://" + Addr
	return server.base, nil
}

// stopForTest closes the listener on Addr and clears the cached base. Used
// by tests so later tests can bind the fixed port.
func stopForTest() {
	server.Lock()
	defer server.Unlock()
	if server.listener != nil {
		_ = server.listener.Close()
		server.listener = nil
	}
	server.base = ""
}

// URL returns the Arena URL for the Client. gateway is the Controller gateway
// origin and pairingID is the CLI pairing to join. Both are optional query
// parameters. Credentials are never placed in the URL.
func URL(gateway, pairingID string) (string, error) {
	base, err := Start()
	if err != nil {
		return "", err
	}
	q := url.Values{}
	if pairingID != "" {
		q.Set("pair", pairingID)
	}
	if gateway != "" {
		q.Set("gateway", gateway)
	}
	u := base + Prefix
	if enc := q.Encode(); enc != "" {
		u += "?" + enc
	}
	return u, nil
}
