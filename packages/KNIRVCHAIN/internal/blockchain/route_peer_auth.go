package blockchain

// Peer gate, Stage A (see reports/DIRECT_ChainRead.md, "Peer-gate design").
//
// When KNIRV_INTERNAL_AUTH_TOKEN is set on a node:
//   - POST /add_reflection requires the X-KNIRV-Internal-Token header.
//   - POST /block and POST /transaction require X-KNIRV-Peer-Auth, the
//     lowercase hex HMAC-SHA256(token, raw request body), checked before the
//     body is decoded.
//   - Outbound HTTP broadcasts (BroadcastBlock / BroadcastTransaction) set the
//     same X-KNIRV-Peer-Auth header over the exact bytes they send.
//
// When the token is unset, behaviour is unchanged (a single WARN is logged the
// first time a gated route is hit) except for the body-size cap, which applies
// in both modes.
//
// Every peer must run the same token before it is set on any node. Mixed fleets
// are unsafe: nodes without the token accept unsigned traffic, and nodes with
// the token reject unsigned peers.

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"

	"KNIRVCHAIN/internal/netguard"
)

const (
	internalAuthTokenEnv = "KNIRV_INTERNAL_AUTH_TOKEN"
	internalTokenHeader  = "X-KNIRV-Internal-Token"
	peerAuthHeader       = "X-KNIRV-Peer-Auth"

	// maxPeerBlockBodyBytes caps POST /block bodies. The chain has no enforced
	// block-size consensus limit (MaxBlockSize in interfaces.go is config only).
	// The cap is an operational ceiling: 16 times the largest per-request
	// admission body in this package (validation_proof.go, 4 MiB), so a block
	// that batches several admitted protocol transactions fits, while a
	// streamed multi-GB body is refused.
	maxPeerBlockBodyBytes int64 = 64 << 20

	// maxPeerTxBodyBytes caps POST /transaction bodies at 4 MiB, the largest
	// single-request admission cap in this package (validation_proof.go:140).
	maxPeerTxBodyBytes int64 = 4 << 20
)

// One WARN per process per message class: peer traffic routes and PoAu-D
// management routes each log their own unset WARN, so a management-route hit
// does not silence the peer WARN and vice versa.
var (
	peerTokenUnsetWarnOnce sync.Once
	mgmtTokenUnsetWarnOnce sync.Once
)

// configuredInternalAuthToken returns the trimmed KNIRV_INTERNAL_AUTH_TOKEN, or
// "" when unset.
func configuredInternalAuthToken() string {
	return strings.TrimSpace(os.Getenv(internalAuthTokenEnv))
}

// warnIfInternalTokenUnset logs one WARN per process and class when the gate is
// off. Routes under "poaud/" are management routes (refused with 503 while the
// token is unset); every other route is a peer route that accepts unauthenticated
// traffic. The token value is never logged.
func warnIfInternalTokenUnset(route string) {
	if configuredInternalAuthToken() != "" {
		return
	}
	// A future management route outside the "poaud/" prefix would be logged as a peer route (log text only; the refusal is in internalTokenRequired).
	if strings.HasPrefix(route, "poaud/") {
		mgmtTokenUnsetWarnOnce.Do(func() {
			log.Printf("WARN: %s is unset; management route refused: internal auth token not configured (route %s)", internalAuthTokenEnv, route)
		})
		return
	}
	peerTokenUnsetWarnOnce.Do(func() {
		log.Printf("WARN: %s is unset; %s accepts unauthenticated peer traffic (set the same token on every peer)", internalAuthTokenEnv, route)
	})
}

// internalTokenMatches reports whether the request's X-KNIRV-Internal-Token
// header equals the configured token, compared in constant time.
func internalTokenMatches(r *http.Request, expected string) bool {
	provided := strings.TrimSpace(r.Header.Get(internalTokenHeader))
	return subtle.ConstantTimeCompare([]byte(expected), []byte(provided)) == 1
}

// peerSignature returns the lowercase hex HMAC-SHA256 of body under token.
func peerSignature(token string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(token))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

// verifyPeerSignature checks the X-KNIRV-Peer-Auth value against the raw body.
// hmac.Equal compares in constant time. Malformed hex is a plain mismatch.
func verifyPeerSignature(token string, body []byte, sigHex string) bool {
	got, err := hex.DecodeString(strings.TrimSpace(sigHex))
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(token))
	mac.Write(body)
	return hmac.Equal(got, mac.Sum(nil))
}

// readCappedBody reads the whole request body up to limit bytes. The returned
// error is *http.MaxBytesError when the cap is exceeded.
func readCappedBody(w http.ResponseWriter, r *http.Request, limit int64) ([]byte, error) {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	return io.ReadAll(r.Body)
}

// reflectionsSnapshot returns a copy of Reflections taken under the reflections
// lock, so callers can range over it without racing handleAddReflection.
func (bc *BlockchainStruct) reflectionsSnapshot() map[string]bool {
	bc.reflectionsMu.RLock()
	defer bc.reflectionsMu.RUnlock()
	out := make(map[string]bool, len(bc.Reflections))
	for k, v := range bc.Reflections {
		out[k] = v
	}
	return out
}

// setReflectionLocked stores addr as active under the reflections lock. It
// exists so the HTTP handler's write matches the locked reads.
func (bc *BlockchainStruct) setReflectionLocked(addr string) {
	bc.setReflectionActiveLocked(addr, true)
}

// setReflectionActiveLocked sets addr's active flag under the reflections lock.
// DialAndUpdateReflections uses it to mark a peer inactive (false) as well as
// active (true), so every Reflections write goes through one locked path.
func (bc *BlockchainStruct) setReflectionActiveLocked(addr string, active bool) {
	bc.reflectionsMu.Lock()
	defer bc.reflectionsMu.Unlock()
	if bc.Reflections == nil {
		bc.Reflections = make(map[string]bool)
	}
	bc.Reflections[addr] = active
}

// bodyReadErrorStatus maps a readCappedBody error to a status code.
func bodyReadErrorStatus(err error) int {
	if _, ok := err.(*http.MaxBytesError); ok {
		return http.StatusRequestEntityTooLarge
	}
	return http.StatusBadRequest
}

// decodeJSONFromBytes decodes the first JSON value in body, matching the old
// json.NewDecoder(r.Body) behaviour (trailing data is ignored).
func decodeJSONFromBytes(body []byte, v interface{}) error {
	return json.NewDecoder(bytes.NewReader(body)).Decode(v)
}

// internalTokenRequired gates the four state-changing PoAu-D management routes:
// POST /poaud/enable, /poaud/disable, /poaud/network-authors/add and
// /poaud/network-authors/remove. It fails closed: with the token unset the
// request is refused with 503 and nothing is changed. With the token set, a
// missing or wrong X-KNIRV-Internal-Token gets 401. It returns true when the
// handler must stop; the response has already been written. It logs the
// one-time unset WARN for route. Only these four routes use it; the peer routes
// (add_reflection, block, transaction) keep their own inline checks in
// blockchain_server.go and fail open when the token is unset.
func internalTokenRequired(w http.ResponseWriter, r *http.Request, route string) bool {
	warnIfInternalTokenUnset(route)
	tok := configuredInternalAuthToken()
	if tok == "" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		json.NewEncoder(w).Encode(map[string]string{"error": "internal auth token not configured"})
		return true
	}
	if !internalTokenMatches(r, tok) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return true
	}
	return false
}

// clientWriteRefused fails closed for write routes on a Client-role child:
// with KNIRV_INTERNAL_AUTH_TOKEN unset it answers 503 and returns true. Peer
// roles are untouched (fail-open, see the file header). When the token is set,
// the existing peer gates decide.
func clientWriteRefused(w http.ResponseWriter, clientRole bool, route string) bool {
	if !clientRole || configuredInternalAuthToken() != "" {
		return false
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusServiceUnavailable)
	json.NewEncoder(w).Encode(map[string]string{
		"error": "internal auth token not configured on client role",
		"route": route,
	})
	return true
}

// validateReflectionAddress accepts only an http(s) URL or a host:port pair.
// It refuses empty input, control characters, userinfo, non-http schemes,
// invalid or zero ports, and link-local (169.254.0.0/16, fe80::/10) and
// unspecified (0.0.0.0, ::) hosts. Private ranges are allowed, since peers
// are legitimately on private networks. Hostnames are not resolved here; the
// dial path (netguard.SafeReflectionDialContext) checks every resolved address again.
// Any non-ASCII byte is refused (NBSP, U+3002 ideographic full stop and
// zero-width space all look like separators or dots to people and resolvers),
// as are ASCII control characters, tab, newline and space.
func validateReflectionAddress(addr string) error {
	if strings.TrimSpace(addr) == "" {
		return fmt.Errorf("address is empty")
	}
	for i := 0; i < len(addr); i++ {
		c := addr[i]
		switch {
		case c >= 0x80:
			return fmt.Errorf("address contains a non-ASCII byte at byte %d", i)
		case c <= 0x20 || c == 0x7f:
			return fmt.Errorf("address contains a control or whitespace character at byte %d", i)
		}
	}

	if strings.Contains(addr, "://") {
		u, err := url.Parse(addr)
		if err != nil {
			return fmt.Errorf("address is not a valid URL: %v", err)
		}
		if u.Scheme != "http" && u.Scheme != "https" {
			return fmt.Errorf("address scheme %q is not http or https", u.Scheme)
		}
		if u.User != nil {
			return fmt.Errorf("address must not contain user information")
		}
		if p := u.Port(); p != "" {
			if err := checkReflectionPort(p); err != nil {
				return err
			}
		}
		return checkReflectionHost(u.Hostname())
	}

	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("address must be an http(s) URL or host:port: %v", err)
	}
	if err := checkReflectionPort(port); err != nil {
		return err
	}
	return checkReflectionHost(host)
}

// checkReflectionPort requires a decimal port in 1..65535.
func checkReflectionPort(p string) error {
	n, err := strconv.ParseUint(p, 10, 16)
	if err != nil || n == 0 {
		return fmt.Errorf("address port %q is not in 1-65535", p)
	}
	return nil
}

// checkReflectionHost refuses empty hosts, hosts with URL or userinfo
// delimiters, unspecified and link-local IP addresses, and numeric hostnames
// that resolvers would read as an IP (e.g. "2852039166", "169.254.1").
func checkReflectionHost(host string) error {
	if host == "" {
		return fmt.Errorf("address has no host")
	}
	for i := 0; i < len(host); i++ {
		if c := host[i]; c >= 0x80 || c <= 0x20 || c == 0x7f {
			return fmt.Errorf("address host contains a non-ASCII, control or whitespace byte at %d", i)
		}
	}
	if strings.ContainsAny(host, "@/\\?# ") {
		return fmt.Errorf("address host %q contains a delimiter that is not allowed", host)
	}
	h := strings.TrimSuffix(host, ".")
	ipText := h
	if i := strings.IndexByte(ipText, '%'); i >= 0 { // IPv6 zone, e.g. fe80::1%eth0
		ipText = ipText[:i]
	}
	if ip := net.ParseIP(ipText); ip != nil {
		if r := netguard.ReflectionIPRefusal(ip); r != "" {
			return fmt.Errorf("address %s is %s", host, r)
		}
		return nil
	}
	// Not a canonical IP. Refuse a last label that a resolver would read as a
	// numeric (inet_aton-style) IPv4 address, so that link-local forms cannot
	// slip through as hostnames.
	last := h
	if i := strings.LastIndexByte(h, '.'); i >= 0 {
		last = h[i+1:]
	}
	if last != "" && (isAllDigits(last) || strings.HasPrefix(strings.ToLower(last), "0x")) {
		return fmt.Errorf("address host %q is a numeric form; use dotted IPv4 or a name", host)
	}
	return nil
}

func isAllDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return s != ""
}
