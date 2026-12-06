package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httputil"
	"strings"

	"github.com/gorilla/mux"
)

// /api/xion/rpc/* and /api/xion/rest/* front the loopback Xion RPC (26657) and
// REST (1317) listeners. Reads are open. Any request that sends a transaction
// needs a verified login (session or admin bearer, or the internal service
// token) and is rate limited per subject. The check fails closed: a request
// whose method cannot be proven read-only is treated as a send.
//
// Xion gRPC (9091) has no gateway route and stays on loopback.

const (
	xionAPIRPCPrefix  = "/api/xion/rpc"
	xionAPIRESTPrefix = "/api/xion/rest"

	// Legacy prefixes (FINDINGS H4): still served for compatibility, but
	// through the same send gate as /api/xion/*.
	xionLegacyRPCPrefix  = "/xion/rpc"
	xionLegacyRESTPrefix = "/xion/rest"

	xionSendLimitPerMinute = 30  // per verified subject
	xionReadLimitPerMinute = 300 // per peer address
	xionMaxBodyBytes       = 1 << 20

	xionRESTSimulatePath = "/cosmos/tx/v1beta1/simulate" // POST, does not broadcast
)

// xionRPCReadMethods are CometBFT RPC methods that only read chain state. Any
// other method, including every broadcast_tx_* variant, is a send.
var xionRPCReadMethods = map[string]bool{
	"abci_info": true, "abci_query": true, "block": true, "block_by_hash": true,
	"block_results": true, "block_search": true, "blockchain": true, "commit": true,
	"consensus_params": true, "consensus_state": true, "dump_consensus_state": true,
	"genesis": true, "genesis_chunked": true, "header": true, "header_by_hash": true,
	"health": true, "net_info": true, "num_unconfirmed_txs": true, "status": true,
	"tx": true, "tx_search": true, "unconfirmed_txs": true, "validators": true,
}

var errXionAmbiguousBody = errors.New("xion rpc body is ambiguous")

// xionRPCBodyIsRead reports whether a JSON-RPC body (object or batch) calls only
// read methods. Duplicate "method" keys in one object are refused, because
// different JSON parsers keep different ones.
func xionRPCBodyIsRead(body []byte) bool {
	var batch []json.RawMessage
	if err := json.Unmarshal(body, &batch); err != nil {
		batch = []json.RawMessage{body}
	}
	if len(batch) == 0 {
		return false
	}
	for _, raw := range batch {
		method, err := xionJSONMethod(raw)
		if err != nil || !xionRPCReadMethods[method] {
			return false
		}
	}
	return true
}

// xionJSONMethod returns the single top-level "method" string of one JSON-RPC
// object. It errors when the value is missing, not a string, or repeated.
func xionJSONMethod(raw []byte) (string, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return "", errXionAmbiguousBody
	}
	found := 0
	method := ""
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return "", errXionAmbiguousBody
		}
		key, ok := keyTok.(string)
		if !ok {
			return "", errXionAmbiguousBody
		}
		// encoding/json (and so the upstream CometBFT decoder) matches struct
		// keys case-insensitively, last match wins: "Method" or "METHOD" set
		// the method too. Count every case-folded spelling (FINDINGS H4).
		if strings.EqualFold(key, "method") {
			found++
			var v json.RawMessage
			if err := dec.Decode(&v); err != nil {
				return "", errXionAmbiguousBody
			}
			if err := json.Unmarshal(v, &method); err != nil {
				return "", errXionAmbiguousBody
			}
			continue
		}
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return "", errXionAmbiguousBody
		}
	}
	// Consume the closing brace, then require end of input. Data after the
	// first object (a second object, stray bytes) makes the body ambiguous.
	if end, err := dec.Token(); err != nil || end != json.Delim('}') {
		return "", errXionAmbiguousBody
	}
	if _, err := dec.Token(); err != io.EOF {
		return "", errXionAmbiguousBody
	}
	if found != 1 {
		return "", errXionAmbiguousBody
	}
	return method, nil
}

// xionRequestSends reports whether r sends a transaction. Bodies are read only
// for JSON-RPC POSTs; the caller restores them.
func xionRequestSends(r *http.Request, body []byte, prefix string) bool {
	path := strings.TrimPrefix(r.URL.Path, prefix)
	switch xionPrefixKind(prefix) {
	case xionAPIRPCPrefix:
		switch r.Method {
		case http.MethodGet, http.MethodHead:
			return !xionRPCReadMethods[strings.Trim(path, "/")]
		case http.MethodPost:
			if strings.Trim(path, "/") != "" {
				return true // URI-form POST is not a read we can classify
			}
			return !xionRPCBodyIsRead(body)
		default:
			return true
		}
	case xionAPIRESTPrefix:
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			return false
		case http.MethodPost:
			return path != xionRESTSimulatePath
		default:
			return true
		}
	}
	return true
}

// xionPrefixKind maps a mounted prefix to the policy it uses: the legacy
// /xion/rpc and /xion/rest prefixes use the /api/xion/rpc and /api/xion/rest
// policies.
func xionPrefixKind(prefix string) string {
	switch prefix {
	case xionLegacyRPCPrefix:
		return xionAPIRPCPrefix
	case xionLegacyRESTPrefix:
		return xionAPIRESTPrefix
	}
	return prefix
}

// xionGate applies the send/read policy in front of one upstream proxy.
func xionGate(prefix string, deps dhtAPIDeps, reads, sends *dhtRateLimiter, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", gatedCacheControl)
		r.Body = http.MaxBytesReader(w, r.Body, xionMaxBodyBytes)

		// Every body is read under the cap, so an oversized request is refused
		// here whatever the upstream would have done with it.
		var body []byte
		if r.Body != nil && r.Body != http.NoBody {
			b, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, `{"error":"request body too large or unreadable"}`, http.StatusRequestEntityTooLarge)
				return
			}
			body = b
			r.Body = io.NopCloser(bytes.NewReader(body))
			r.ContentLength = int64(len(body))
		}

		if xionRequestSends(r, body, prefix) {
			if deps.authorizer == nil {
				http.Error(w, `{"error":"Xion transaction sends are not configured"}`, http.StatusServiceUnavailable)
				return
			}
			subject, ok := dhtWriteSubject(r, deps)
			if !ok {
				w.Header().Add("Vary", "Authorization")
				http.Error(w, `{"error":"Xion transaction sends require a valid login"}`, http.StatusUnauthorized)
				return
			}
			if !sends.allow("xion-send|"+subject, xionSendLimitPerMinute) {
				w.Header().Set("Retry-After", "60")
				http.Error(w, `{"error":"rate limit exceeded"}`, http.StatusTooManyRequests)
				return
			}
		} else if !reads.allow("xion-read|"+dhtClientKey(r), xionReadLimitPerMinute) {
			w.Header().Set("Retry-After", "60")
			http.Error(w, `{"error":"rate limit exceeded"}`, http.StatusTooManyRequests)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// registerXionGatewayRoutes adds /api/xion/rpc/* and /api/xion/rest/* proxies to
// the loopback Xion upstreams, and the legacy /xion/rpc/* and /xion/rest/*
// prefixes behind the same gate and limiters (FINDINGS H4: they used to proxy
// to the same upstreams with no gate). Legacy reads keep working; legacy
// transaction sends now need a verified login like /api/xion/*.
func registerXionGatewayRoutes(r *mux.Router, rpcURL, restURL string, deps dhtAPIDeps) error {
	rpc, err := newHTTPProxy(rpcURL)
	if err != nil {
		return err
	}
	rest, err := newHTTPProxy(restURL)
	if err != nil {
		return err
	}
	reads := newDHTRateLimiter(nil)
	sends := newDHTRateLimiter(nil)
	registerXionPrefix(r, xionAPIRPCPrefix, rpc, deps, reads, sends)
	registerXionPrefix(r, xionAPIRESTPrefix, rest, deps, reads, sends)
	registerXionPrefix(r, xionLegacyRPCPrefix, rpc, deps, reads, sends)
	registerXionPrefix(r, xionLegacyRESTPrefix, rest, deps, reads, sends)
	return nil
}

func registerXionPrefix(r *mux.Router, prefix string, proxy *httputil.ReverseProxy, deps dhtAPIDeps, reads, sends *dhtRateLimiter) {
	handler := xionGate(prefix, deps, reads, sends, http.StripPrefix(prefix, proxy))
	r.PathPrefix(prefix + "/").Handler(handler)
}
