package server

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/gorilla/mux"
)

// chainDevsEmptyBody is the answer an unprivileged caller gets for /devs. It is
// the same empty JSON array the no-chain fallback returns, so the WebGUI's
// BlockchainContext (which fetches /devs on every page load) keeps working.
const chainDevsEmptyBody = "[]\n"

// chainReflectionsEmptyBody is the answer an unprivileged caller gets for
// /reflections: an empty JSON object, the shape KNIRVCHAIN returns for the map.
const chainReflectionsEmptyBody = "{}\n"

// isChainReadMethod reports whether a method is one of the read methods the
// peer-list gates cover. Other methods keep their existing passthrough.
func isChainReadMethod(method string) bool {
	return method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions
}

// chainRouteFirstSegment returns the first path segment of an /api/chain-relative
// (or flat) request path, normalised the way the chain's mux resolves it: decoded,
// cleaned and lower-cased. Any spelling whose first segment starts with the route
// name is matched, so suffixes (`devs;x`, `devs.`, `devs/%20`) cannot slip past.
func chainRouteFirstSegment(r *http.Request) string {
	p := strings.TrimPrefix(chainSubpathNormalised(r), "/")
	first, _, _ := strings.Cut(p, "/")
	return first
}

// isChainDevsRequest reports whether an /api/chain/* or flat request targets the
// chain's /devs route, for any spelling whose first segment starts with "devs".
// Only the read methods are matched.
func isChainDevsRequest(r *http.Request, _ *mux.RouteMatch) bool {
	return isChainReadMethod(r.Method) && strings.HasPrefix(chainRouteFirstSegment(r), "devs")
}

// isChainReflectionsRequest reports whether an /api/chain/* request targets the
// chain's /reflections route, for any spelling whose first segment starts with
// "reflections". Only the read methods are matched.
func isChainReflectionsRequest(r *http.Request, _ *mux.RouteMatch) bool {
	return isChainReadMethod(r.Method) && strings.HasPrefix(chainRouteFirstSegment(r), "reflections")
}

// chainDevsGate serves GET /devs (and /api/chain/devs). /devs lists other peers' libp2p
// IDs and multiaddrs, so only privileged callers reach the chain. Every other caller
// gets `200 []` and the chain is never contacted. Both spellings use this one helper.
func chainDevsGate(chain http.Handler, internalToken string) http.HandlerFunc {
	return chainPeerListGate(chain, internalToken, chainDevsEmptyBody)
}

// chainReflectionsGate serves GET /api/chain/reflections. The reflections map is the
// list of peer endpoint URLs KNIRVCHAIN dials, so only privileged callers reach the
// chain. Every other caller gets `200 {}` and the chain is never contacted.
func chainReflectionsGate(chain http.Handler, internalToken string) http.HandlerFunc {
	return chainPeerListGate(chain, internalToken, chainReflectionsEmptyBody)
}

// chainPeerListGate is the one gate behind /devs and /reflections. Privileged callers
// (the internal token or an admin JWT, the same check /health uses) are proxied
// unchanged. Every other read caller gets emptyBody as application/json with a
// 200 status, and the chain is not called. HEAD gets the headers without a body.
func chainPeerListGate(chain http.Handler, internalToken, emptyBody string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !isChainReadMethod(r.Method) || healthCallerPrivileged(r, internalToken) {
			chain.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", strconv.Itoa(len(emptyBody)))
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write([]byte(emptyBody))
		}
	}
}
