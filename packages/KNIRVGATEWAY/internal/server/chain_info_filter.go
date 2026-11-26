package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/gorilla/mux"
)

// chainInfoPublicFields is the allowlist of KNIRVCHAIN /info fields that an
// unprivileged caller may see. Every other field is dropped, including fields a
// later chain release adds. dev_id (the libp2p peer ID) and multiaddrs (listen
// and self addresses) are network topology. connections is a live peer count
// and is topology too.
var chainInfoPublicFields = map[string]bool{
	"http_port": true,
	"p2p_port":  true,
	"chain_id":  true,
	"version":   true,
}

// maxChainInfoBody bounds the upstream /info body that the filter will buffer.
// A larger body is never forwarded: the caller gets a generic 502.
const maxChainInfoBody = 64 << 10

// chainInfoPeerMarkers are lowercase substrings that mark a non-JSON or error
// body as carrying peer data. A body containing one is replaced with a generic
// 502 rather than forwarded.
var chainInfoPeerMarkers = []string{`"dev_id"`, `"multiaddrs"`, "/ip4/", "/ip6/", "/dns4/", "/dns6/", "/p2p/"}

// isChainInfoRequest reports whether an /api/chain/* request targets the chain's
// /info route, for any spelling that normalises to it (trailing slash, dot
// segments, doubled slashes, encoded slashes, case).
func isChainInfoRequest(r *http.Request, _ *mux.RouteMatch) bool {
	return chainSubpathNormalised(r) == "/info"
}

// chainInfoFilter serves GET /api/chain/info. Privileged callers (the internal
// token or an admin JWT, the same check /health uses) get the chain's response
// unchanged. Every other caller gets the allowlisted fields only.
func chainInfoFilter(chain http.Handler, internalToken string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if healthCallerPrivileged(r, internalToken) {
			chain.ServeHTTP(w, r)
			return
		}
		buf := &bufferedChainResponse{header: make(http.Header)}
		chain.ServeHTTP(buf, r)
		buf.writeRedacted(w)
	}
}

// bufferedChainResponse holds the chain's response so the filter can inspect it
// before anything reaches the client.
type bufferedChainResponse struct {
	header   http.Header
	status   int
	body     bytes.Buffer
	overflow bool
}

func (b *bufferedChainResponse) Header() http.Header { return b.header }

func (b *bufferedChainResponse) WriteHeader(code int) {
	if b.status == 0 {
		b.status = code
	}
}

func (b *bufferedChainResponse) Write(p []byte) (int, error) {
	if b.status == 0 {
		b.status = http.StatusOK
	}
	if b.body.Len()+len(p) > maxChainInfoBody {
		b.overflow = true
		return len(p), nil
	}
	return b.body.Write(p)
}

// writeRedacted sends the buffered response to the unprivileged caller.
//   - 2xx: the body must be a JSON object. Only allowlisted keys are kept.
//     Anything else (not JSON, not an object, oversize) becomes a generic 502.
//   - non-2xx: the status and body pass through only when the body carries no
//     peer data. Otherwise it becomes a generic 502.
func (b *bufferedChainResponse) writeRedacted(w http.ResponseWriter) {
	status := b.status
	if status == 0 {
		status = http.StatusOK
	}
	if b.overflow {
		writeChainInfoUnavailable(w)
		return
	}
	body := b.body.Bytes()
	if status >= 200 && status < 300 {
		filtered, err := redactChainInfoJSON(body)
		if err != nil {
			writeChainInfoUnavailable(w)
			return
		}
		body = filtered
	} else if chainInfoHasPeerData(body) || b.header.Get("Content-Encoding") != "" {
		// An encoded body (gzip, br, ...) is opaque to the marker scan, so it is
		// never forwarded on a non-2xx response.
		writeChainInfoUnavailable(w)
		return
	}
	copyChainInfoHeaders(w.Header(), b.header)
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

var errChainInfoShape = errors.New("chain /info body is not a JSON object")

// redactChainInfoJSON returns a JSON object holding only the allowlisted fields.
// An allowlisted key keeps its value only when the value is a scalar (string,
// number or bool). An object, array or null value under an allowlisted key is
// dropped, so a later chain release cannot smuggle peer data through a key that
// is allowed by name.
func redactChainInfoJSON(body []byte) ([]byte, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil || fields == nil {
		return nil, errChainInfoShape
	}
	out := make(map[string]json.RawMessage, len(chainInfoPublicFields))
	for k, v := range fields {
		if chainInfoPublicFields[k] && isChainInfoScalar(v) {
			out[k] = v
		}
	}
	return json.Marshal(out)
}

// isChainInfoScalar reports whether a raw JSON value is a string, number or bool.
// Anything else (object, array, null, or an empty value) is not a scalar.
func isChainInfoScalar(v json.RawMessage) bool {
	t := bytes.TrimSpace(v)
	if len(t) == 0 {
		return false
	}
	switch c := t[0]; {
	case c == '"', c == 't', c == 'f', c == '-', c >= '0' && c <= '9':
		return true
	default:
		return false
	}
}

// chainInfoHasPeerData reports whether body contains a peer-data marker.
func chainInfoHasPeerData(body []byte) bool {
	lower := strings.ToLower(string(body))
	for _, m := range chainInfoPeerMarkers {
		if strings.Contains(lower, m) {
			return true
		}
	}
	return false
}

// copyChainInfoHeaders copies the upstream headers. Content-Length is left out
// because the caller sets it to the length of the body it actually sends.
func copyChainInfoHeaders(dst, src http.Header) {
	for k, vs := range src {
		if strings.EqualFold(k, "Content-Length") {
			continue
		}
		dst[k] = append([]string(nil), vs...)
	}
}

// writeChainInfoUnavailable is the generic answer when the chain's /info body
// cannot be shown safely. It never echoes the upstream body.
func writeChainInfoUnavailable(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadGateway)
	_, _ = w.Write([]byte(`{"error":"chain info unavailable"}` + "\n"))
}
