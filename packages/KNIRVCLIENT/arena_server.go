package main

// arena_server.go serves the KNIRVARENA web client from inside the desktop
// client. The Arena bundle is built by `make client-arena` into arena/dist and
// embedded here. The server listens on loopback only and starts on first use.
// It serves the Arena at /arena/ with the same paths as the standalone KNIRVSERVER
// build (the Arena's Vite base is /arena/). Pairing and relay behaviour are
// unchanged: the page reads ?pair= and talks to the gateway itself.

import (
	"embed"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
)

//go:embed all:arena/dist
var arenaDist embed.FS

const arenaPrefix = "/arena/"

var arenaServer struct {
	sync.Mutex
	base string // http://127.0.0.1:<port>
}

// arenaHandler serves the embedded Arena under /arena/. Unknown paths under
// /arena/ fall back to index.html so the Arena's client-side routes work.
func arenaHandler() (http.Handler, error) {
	sub, err := fs.Sub(arenaDist, "arena/dist")
	if err != nil {
		return nil, err
	}
	files := http.FileServer(http.FS(sub))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, arenaPrefix) {
			http.NotFound(w, r)
			return
		}
		rel := strings.TrimPrefix(r.URL.Path, arenaPrefix)
		if rel == "" {
			rel = "index.html"
		}
		if _, err := fs.Stat(sub, rel); err != nil {
			if _, indexErr := fs.Stat(sub, "index.html"); indexErr != nil {
				http.Error(w, "The Arena bundle is not built into this client. Run make client-arena.", http.StatusServiceUnavailable)
				return
			}
			rel = "index.html"
		}
		w.Header().Set("Cache-Control", "no-store")
		if rel == "index.html" {
			// FileServer redirects /index.html to /, so serve the page bytes directly.
			data, err := fs.ReadFile(sub, "index.html")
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

// ensureArenaServer starts the loopback Arena server once and returns its base URL.
func ensureArenaServer() (string, error) {
	arenaServer.Lock()
	defer arenaServer.Unlock()
	if arenaServer.base != "" {
		return arenaServer.base, nil
	}
	handler, err := arenaHandler()
	if err != nil {
		return "", fmt.Errorf("load embedded Arena: %w", err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", fmt.Errorf("listen for Arena: %w", err)
	}
	go func() { _ = http.Serve(listener, handler) }()
	arenaServer.base = "http://" + listener.Addr().String()
	return arenaServer.base, nil
}

// arenaURL builds the Arena URL for the Client. gateway is the Controller gateway
// origin and pairingID is the CLI pairing to join, if one is known. Both are
// optional query parameters. Credentials are never placed in the URL.
func arenaURL(gateway, pairingID string) (string, error) {
	base, err := ensureArenaServer()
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
	u := base + arenaPrefix
	if enc := q.Encode(); enc != "" {
		u += "?" + enc
	}
	return u, nil
}
