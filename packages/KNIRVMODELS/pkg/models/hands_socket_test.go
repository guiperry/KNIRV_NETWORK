package models

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

// serveOnUnixSocket serves mux on a Unix-domain socket, the same kind of listener
// the daemon uses, and returns a client that dials that socket plus the base URL
// to pair with it. The socket lives in a short directory so its path stays under
// the sun_path limit.
func serveOnUnixSocket(t *testing.T, mux http.Handler) (*http.Client, string) {
	t.Helper()
	dir, err := os.MkdirTemp("", "hs")
	if err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "h.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", sock)
		},
	}}
	t.Cleanup(client.CloseIdleConnections)
	return client, "http://knirvmodels"
}
