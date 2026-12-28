package server

import (
	"net/http"

	"github.com/gorilla/mux"
)

// Paths owned by the Cortex service's release feed. They match
// releasefeed.RoutePath and releasefeed.ExportRoutePath in KNIRVSERVER.
const (
	cortexFeedPath   = "/api/v1/knirv/cortex/release-feed"
	cortexExportPath = "/api/v1/knirv/cortex/release-feed/export"
	cortexPrefix     = "/api/v1/knirv/cortex/"
)

// registerCortexSocketRoutes exposes the Cortex release feed through the gateway.
// It must be registered before registerKnirvSocketRoutes, because gorilla/mux
// matches routes in registration order and /api/v1/knirv/ would otherwise send
// the feed to the proof socket.
//
//   - the two exact feed paths go to cortexSocket (KNIRVCORTEX_SOCKET_PATH), path
//     unchanged, and the client's Authorization header is forwarded as-is. The
//     Cortex service checks the owner session token (OQ-53 option B); the gateway
//     does not interpret it. Only these two paths carry the header.
//   - any other path under /api/v1/knirv/cortex/ is answered 404, so it cannot
//     fall through to the proof socket.
//
// An empty socket path answers the same 404 set without any proxy.
func registerCortexSocketRoutes(r *mux.Router, cortexSocket string) {
	if cortexSocket == "" {
		r.PathPrefix(cortexPrefix).HandlerFunc(http.NotFound)
		return
	}
	feed := newSocketProxy(cortexSocket, "http://knirvcortex")
	r.Path(cortexFeedPath).Handler(feed)
	r.Path(cortexExportPath).Handler(feed)
	r.PathPrefix(cortexPrefix).HandlerFunc(http.NotFound)
}
