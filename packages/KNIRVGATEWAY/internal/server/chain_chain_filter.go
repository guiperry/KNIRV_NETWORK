package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/gorilla/mux"
)

// maxChainBody bounds the upstream /chain body the filter will buffer. The chain
// response carries every block, so it is much larger than /info. A body over the
// limit is never forwarded to an unprivileged caller: they get a generic 502.
const maxChainBody = 64 << 20

// chainPeerFields are top-level keys of KNIRVCHAIN's /chain response that an
// unprivileged caller may not see. `reflections` is the map of peer endpoint URLs
// the chain dials. Matching is case-insensitive on the decoded key, so a
// `Reflections`, `REFLECTIONS` or unicode-escaped spelling is removed too.
var chainPeerFields = []string{"reflections"}

// isChainChainRequest reports whether an /api/chain/* request targets the chain's
// /chain route (the single segment `chain`), for any spelling that normalises to it.
// Only the read methods are matched; sub-routes such as /chain/head are not.
func isChainChainRequest(r *http.Request, _ *mux.RouteMatch) bool {
	if !isChainReadMethod(r.Method) {
		return false
	}
	p := strings.TrimPrefix(chainSubpathNormalised(r), "/")
	return p != "" && !strings.Contains(p, "/") && strings.HasPrefix(p, "chain")
}

// chainChainFilter serves GET /api/chain/chain. Privileged callers (the internal
// token or an admin JWT, the same check /health uses) get the chain's response
// unchanged. Every other caller gets the same JSON object with the peer fields
// removed. Chain identity fields (chain_address, chain_id) and the blocks and
// transaction pool stay in the response.
func chainChainFilter(chain http.Handler, internalToken string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !isChainReadMethod(r.Method) || healthCallerPrivileged(r, internalToken) {
			chain.ServeHTTP(w, r)
			return
		}
		// HEAD has no body from the chain, so the filter reads the body with GET and
		// answers HEAD with the headers of the filtered GET response.
		upstream := r
		if r.Method == http.MethodHead {
			upstream = r.Clone(r.Context())
			upstream.Method = http.MethodGet
		}
		buf := &chainBodyBuffer{header: make(http.Header)}
		chain.ServeHTTP(buf, upstream)
		buf.writeFiltered(w, redactChainPeerFields, r.Method != http.MethodHead)
	}
}

// chainBodyBuffer holds the chain's /chain response so the filter can inspect it
// before anything reaches the client. It stops buffering at maxChainBody.
type chainBodyBuffer struct {
	header   http.Header
	status   int
	body     bytes.Buffer
	overflow bool
}

func (b *chainBodyBuffer) Header() http.Header { return b.header }

func (b *chainBodyBuffer) WriteHeader(code int) {
	if b.status == 0 {
		b.status = code
	}
}

func (b *chainBodyBuffer) Write(p []byte) (int, error) {
	if b.status == 0 {
		b.status = http.StatusOK
	}
	if b.overflow {
		return len(p), nil
	}
	if b.body.Len()+len(p) > maxChainBody {
		b.overflow = true
		b.body.Reset()
		return len(p), nil
	}
	return b.body.Write(p)
}

// writeFiltered sends the buffered response to an unprivileged caller.
//   - 2xx: the body must be a JSON object. redact removes the peer fields. Anything
//     else (not JSON, not an object, encoded, oversize) becomes a generic 502.
//   - non-2xx: the status and body pass through only when the body carries no peer
//     data and is not encoded. Otherwise it becomes a generic 502.
func (b *chainBodyBuffer) writeFiltered(w http.ResponseWriter, redact func([]byte) ([]byte, error), writeBody bool) {
	status := b.status
	if status == 0 {
		status = http.StatusOK
	}
	encoded := b.header.Get("Content-Encoding") != ""
	if b.overflow || (encoded && status >= 200 && status < 300) {
		writeChainUnavailable(w)
		return
	}
	body := b.body.Bytes()
	if status >= 200 && status < 300 {
		filtered, err := redact(body)
		if err != nil {
			writeChainUnavailable(w)
			return
		}
		body = filtered
	} else if chainInfoHasPeerData(body) || encoded {
		writeChainUnavailable(w)
		return
	}
	copyChainInfoHeaders(w.Header(), b.header)
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	if writeBody {
		_, _ = w.Write(body)
	}
}

// redactChainPeerFields returns the JSON object with every chainPeerFields key
// removed (case-insensitive). All other keys and values are kept as they are.
func redactChainPeerFields(body []byte) ([]byte, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil || fields == nil {
		return nil, errChainInfoShape
	}
	for k := range fields {
		for _, peer := range chainPeerFields {
			if strings.EqualFold(k, peer) {
				delete(fields, k)
				break
			}
		}
	}
	return json.Marshal(fields)
}

// writeChainUnavailable is the generic answer when the chain's /chain body cannot
// be shown safely. It never echoes the upstream body.
func writeChainUnavailable(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadGateway)
	_, _ = w.Write([]byte(`{"error":"chain unavailable"}` + "\n"))
}
