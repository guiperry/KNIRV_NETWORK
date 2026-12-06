package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/turnserver"
	"github.com/gorilla/mux"
)

// POST /api/turn/credentials mints short-lived TURN credentials (owner Q373).
//
// Callers are enrolled devices (backend session JWT) or operators (admin JWT).
// Anything else is refused with 401. The shared TURN secret stays in gateway
// memory: the response carries only the derived password, which the TURN server
// accepts until the expiry in the username.
//
// Rate limits (owner Q367):
//   - Verified identity: the account id (user_id) that backend /api/auth/me
//     returns for the bearer token. Every token of one account shares one
//     bucket, and no bucket is keyed on a digest of the Authorization header.
//     All admin tokens share one "admin" bucket.
//   - Unauthenticated attempts: failed attempts (missing or rejected token) are
//     counted per peer address. Once an address has used its failure budget,
//     further requests from it are refused before any backend call.

const (
	turnCredentialsRateLimitPerMinute    = 10 // per verified identity
	turnCredentialsFailureLimitPerMinute = 20 // failed attempts per peer address
	turnCredentialsDefaultTTLSeconds     = 600
	turnCredentialsMaxTTLSeconds         = 3600
	turnCredentialsMaxBodyBytes          = 4096
	turnCredentialsAdminSubject          = "admin"
)

// turnIdentifier validates a bearer token against the backend session check and
// returns the verified account id. It returns errInvalidSession when the token
// is rejected, and any other error when the check itself could not be made.
type turnIdentifier func(ctx context.Context, authorization string) (string, error)

// turnCredentialDeps are the inputs the credential route needs. Explicit so the
// contract tests can use synthetic fixtures.
type turnCredentialDeps struct {
	secret     string // TURN shared secret; empty fails closed with 503
	publicHost string // TURN_PUBLIC_HOST; empty falls back to the Host header
	udpPort    int
	tcpPort    int
	identify   turnIdentifier   // nil fails closed with 503
	now        func() time.Time // nil means time.Now
}

// turnLimiters holds the two limiter tables. They are separate so a flood of
// failed attempts from many addresses cannot fill the table that identity
// buckets live in.
type turnLimiters struct {
	identity *dhtRateLimiter
	failures *dhtRateLimiter
}

func newTurnLimiters(now func() time.Time) turnLimiters {
	return turnLimiters{identity: newDHTRateLimiter(now), failures: newDHTRateLimiter(now)}
}

type turnCredentialRequest struct {
	TTLSeconds *int `json:"ttl_seconds"`
}

type turnCredentialResponse struct {
	URLs       []string `json:"urls"`
	Username   string   `json:"username"`
	Credential string   `json:"credential"`
	ExpiresAt  string   `json:"expires_at"`
}

// newTurnSessionIdentifier checks the bearer token with backend /api/auth/me
// over the backend Unix socket and returns the account's user_id. It returns nil
// when no socket is configured.
func newTurnSessionIdentifier(socketPath string) turnIdentifier {
	if strings.TrimSpace(socketPath) == "" {
		return nil
	}
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socketPath)
	}}
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	return func(ctx context.Context, authorization string) (string, error) {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://backend/api/auth/me", nil)
		if err != nil {
			return "", err
		}
		request.Header.Set("Authorization", authorization)
		response, err := client.Do(request)
		if err != nil {
			return "", fmt.Errorf("authorization service unavailable: %w", err)
		}
		defer response.Body.Close()
		if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden {
			_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 64<<10))
			return "", errInvalidSession
		}
		if response.StatusCode != http.StatusOK {
			_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 64<<10))
			return "", fmt.Errorf("authorization service returned %d", response.StatusCode)
		}
		var me struct {
			UserID string `json:"user_id"`
		}
		if err := json.NewDecoder(io.LimitReader(response.Body, 64<<10)).Decode(&me); err != nil {
			return "", fmt.Errorf("authorization service returned an unreadable identity: %w", err)
		}
		userID := strings.TrimSpace(me.UserID)
		if userID == "" {
			return "", errInvalidSession
		}
		return userID, nil
	}
}

// turnPeerKey returns the failure-budget key for the TCP peer. IPv4 peers are
// keyed by address. IPv6 peers are keyed by their /64 prefix, because a single
// host commonly owns a whole /64 and would otherwise get a fresh key per address,
// exhausting the bounded failure table with one attacker.
func turnPeerKey(r *http.Request) string {
	ip := net.ParseIP(dhtClientIP(r))
	if ip == nil {
		return dhtClientIP(r)
	}
	if v4 := ip.To4(); v4 != nil {
		return v4.String()
	}
	masked := ip.Mask(net.CIDRMask(64, 128))
	return masked.String() + "/64"
}

// turnFailureBlocked reports whether key has already used its failure budget in
// the current window. It does not count the current request.
func turnFailureBlocked(l *dhtRateLimiter, key string, limit int) bool {
	return l.blocked(key, limit)
}

func turnRateLimited(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "60")
	http.Error(w, `{"error":"rate limit exceeded"}`, http.StatusTooManyRequests)
}

func turnUnauthorized(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", gatedCacheControl)
	w.Header().Add("Vary", "Authorization")
	http.Error(w, `{"error":"TURN credentials require an enrolled device or an admin token"}`, http.StatusUnauthorized)
}

// withTurnCredentials authenticates the caller, applies the per-identity rate
// limit, and then runs the mint handler.
func withTurnCredentials(deps turnCredentialDeps, lim turnLimiters, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if deps.identify == nil {
			w.Header().Set("Cache-Control", "no-store")
			http.Error(w, `{"error":"TURN credentials not configured"}`, http.StatusServiceUnavailable)
			return
		}
		failKey := "turn|" + turnPeerKey(r)
		// FINDINGS L1: reserve a failure slot atomically BEFORE the credential
		// is evaluated, so concurrent guesses cannot all pass a check-then-count
		// gap. The slot is refunded when the credential is valid or the
		// identity service is unavailable; a failed guess keeps it.
		if !lim.failures.allow(failKey, turnCredentialsFailureLimitPerMinute) {
			turnRateLimited(w)
			return
		}
		authorization := strings.TrimSpace(r.Header.Get("Authorization"))
		if authorization == "" {
			turnUnauthorized(w)
			return
		}

		subject := turnCredentialsAdminSubject
		if status, _ := verifyAdminBearer(r); status != 0 {
			userID, err := deps.identify(r.Context(), authorization)
			if err == nil && strings.TrimSpace(userID) == "" {
				err = errInvalidSession // no verified account: never key a bucket on ""
			}
			if err != nil {
				if !errors.Is(err, errInvalidSession) {
					lim.failures.release(failKey)
					w.Header().Set("Cache-Control", "no-store")
					http.Error(w, `{"error":"authorization service unavailable"}`, http.StatusServiceUnavailable)
					return
				}
				turnUnauthorized(w)
				return
			}
			subject = "user:" + strings.TrimSpace(userID)
		}
		lim.failures.release(failKey)

		if !lim.identity.allow("turn|"+subject, turnCredentialsRateLimitPerMinute) {
			turnRateLimited(w)
			return
		}
		next(w, r)
	}
}

func (deps turnCredentialDeps) clock() time.Time {
	if deps.now != nil {
		return deps.now()
	}
	return time.Now()
}

// turnCredentialHost returns the host part of the request's Host header. It is
// used only when TURN_PUBLIC_HOST is unset.
func turnCredentialHost(r *http.Request) string {
	host := strings.TrimSpace(r.Host)
	if h, _, err := net.SplitHostPort(host); err == nil {
		return h
	}
	return host
}

func (deps turnCredentialDeps) handler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if deps.secret == "" {
			http.Error(w, `{"error":"TURN credentials not configured"}`, http.StatusServiceUnavailable)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, turnCredentialsMaxBodyBytes)
		var req turnCredentialRequest
		if r.Body != nil && r.ContentLength != 0 {
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, `{"error":"invalid JSON body"}`, http.StatusBadRequest)
				return
			}
		}
		ttl := turnCredentialsDefaultTTLSeconds
		if req.TTLSeconds != nil {
			ttl = *req.TTLSeconds
		}
		if ttl <= 0 || ttl > turnCredentialsMaxTTLSeconds {
			http.Error(w, `{"error":"ttl_seconds must be between 1 and 3600"}`, http.StatusBadRequest)
			return
		}

		idBytes := make([]byte, 8)
		if _, err := rand.Read(idBytes); err != nil {
			http.Error(w, `{"error":"could not generate credential id"}`, http.StatusInternalServerError)
			return
		}
		expires := deps.clock().Add(time.Duration(ttl) * time.Second).UTC()
		username := turnserver.EphemeralUsername(expires, hex.EncodeToString(idBytes))
		host := deps.publicHost
		if host == "" {
			host = turnCredentialHost(r)
		}

		resp := turnCredentialResponse{
			URLs: []string{
				"turn:" + host + ":" + strconv.Itoa(deps.udpPort) + "?transport=udp",
				"turn:" + host + ":" + strconv.Itoa(deps.tcpPort) + "?transport=tcp",
			},
			Username:   username,
			Credential: turnserver.EphemeralPassword(deps.secret, username),
			ExpiresAt:  expires.Format(time.RFC3339),
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}
}

// registerTurnCredentialRoute adds POST /api/turn/credentials. It is only called
// when the TURN server is enabled, so the secret it needs exists.
func (s *Server) registerTurnCredentialRoute(r *mux.Router) {
	deps := turnCredentialDeps{
		secret:     s.config.TurnServerAuthSecret,
		publicHost: s.config.TurnPublicHost,
		udpPort:    s.config.TurnServerUDPPort,
		tcpPort:    s.config.TurnServerTCPPort,
		identify:   newTurnSessionIdentifier(s.config.BackendSocketPath),
	}
	limiters := newTurnLimiters(nil)
	r.HandleFunc("/api/turn/credentials", withTurnCredentials(deps, limiters, deps.handler())).Methods("POST")
}
