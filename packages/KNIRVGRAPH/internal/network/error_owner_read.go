package network

import (
	"net/http"
	"strings"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/locator"
)

// ownerCortexHeader carries the owner Cortex id a trusted forwarder (the
// backend, acting for a verified session) reads on behalf of. It is the same
// header the idea routes use.
const ownerCortexHeader = "X-KNIRV-Cortex-ID"

// ownerScopedErrors decides how GET /errors treats the owner header. It returns
// the nodes to serve and true when the request is an owner-scoped read.
//
// The header is honored only on a request that carries a valid internal service
// token (internalTokenOK compares in constant time). On any other request the
// header is ignored and removed, and the caller gets the public listing. When
// the token is valid and the header is present, the answer is the owner-scoped
// listing, never the full internal listing: an empty, malformed or unknown owner
// reads public nodes only. Nodes are source-cut like every non-internal read.
func (rpc *RPCServer) ownerScopedErrors(r *http.Request) ([]*locator.ErrorNode, bool) {
	values, present := r.Header[http.CanonicalHeaderKey(ownerCortexHeader)]
	if !present {
		return nil, false
	}
	if !internalTokenOK(r) {
		r.Header.Del(ownerCortexHeader)
		return nil, false
	}
	owner := ""
	if len(values) == 1 {
		owner = strings.TrimSpace(values[0])
	}
	return locator.PublicErrorNodes(rpc.nrvSystem.OwnerVisibleErrorNodes(owner)), true
}
