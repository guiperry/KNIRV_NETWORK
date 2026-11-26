package server

import (
	"net/http"
	"strings"
)

// gatedCacheControl is the Cache-Control value on every privilege-gated response.
const gatedCacheControl = "no-store"

// gatedVaryHeaders are the request headers a gated response depends on. The
// privileged body and the redacted or refused body of one route differ by these,
// so any cache that stores a gated response must key it on them.
var gatedVaryHeaders = []string{"Authorization", "X-KNIRV-Internal-Token"}

// withGatedCacheHeaders is the one helper every privilege-gated route is wrapped
// in (/health, /dht/cache-status, /p2p/peers, /p2p/self-addrs, /p2p/peer-id,
// /api/chain/info, /api/chain/devs and /devs). Privileged and redacted responses
// alike are marked `Cache-Control: no-store` and varied on the caller's
// credentials, so a shared cache can neither keep a privileged body nor serve a
// redacted or refused one to a privileged caller.
func withGatedCacheHeaders(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		gw := &gatedCacheWriter{ResponseWriter: w}
		gw.mark()
		h(gw, r)
	}
}

// gatedCacheWriter re-applies the gated headers when the handler commits the
// response. Upstream headers are copied into the response by the chain proxy and
// by the /api/chain/info filter, and they can carry their own Cache-Control or
// Vary, so the final values are set at commit time as well as on entry.
type gatedCacheWriter struct {
	http.ResponseWriter
}

func (g *gatedCacheWriter) mark() {
	h := g.ResponseWriter.Header()
	h.Set("Cache-Control", gatedCacheControl)
	for _, name := range gatedVaryHeaders {
		if !varyHasToken(h, name) {
			h.Add("Vary", name)
		}
	}
}

func (g *gatedCacheWriter) WriteHeader(code int) {
	g.mark()
	g.ResponseWriter.WriteHeader(code)
}

func (g *gatedCacheWriter) Write(p []byte) (int, error) {
	g.mark()
	return g.ResponseWriter.Write(p)
}

// Unwrap lets http.ResponseController reach the underlying writer, so the chain
// proxy can still flush through the wrapper.
func (g *gatedCacheWriter) Unwrap() http.ResponseWriter {
	return g.ResponseWriter
}

// varyHasToken reports whether the Vary header already names token, in any of
// its header lines or comma-separated values, ignoring case.
func varyHasToken(h http.Header, token string) bool {
	for _, line := range h.Values("Vary") {
		for _, t := range strings.Split(line, ",") {
			if strings.EqualFold(strings.TrimSpace(t), token) {
				return true
			}
		}
	}
	return false
}
