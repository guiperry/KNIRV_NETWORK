package tunnel

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/mux"
)

const (
	tunnelAPIRegisterLimitPerMinute = 5
	tunnelAPIExchangeLimitPerMinute = 10
	tunnelAPIReadLimitPerMinute     = 120
	tunnelAPIRateWindow             = time.Minute
	tunnelAPIRateMaxTrackedKeys     = 10000
	tunnelAPIMaxBodyBytes           = 1 << 20
)

type TunnelSessionAuthorizer interface {
	Authorize(context.Context, string) (string, error)
	Exchange(context.Context, string) (string, time.Time, error)
}

type BackendSessionAuthorizer struct {
	client *http.Client
}

func NewBackendSessionAuthorizer(socketPath string) *BackendSessionAuthorizer {
	socketPath = strings.TrimSpace(socketPath)
	if socketPath == "" {
		return &BackendSessionAuthorizer{}
	}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socketPath)
		},
	}
	return &BackendSessionAuthorizer{client: &http.Client{Transport: transport, Timeout: 5 * time.Second}}
}

func (a *BackendSessionAuthorizer) Authorize(ctx context.Context, authorization string) (string, error) {
	credential, err := tunnelBearerCredential(authorization)
	if err != nil {
		return "", err
	}
	if a == nil || a.client == nil {
		return "", errors.New("authorization service is not configured")
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://backend/api/auth/me", nil)
	if err != nil {
		return "", fmt.Errorf("authorization request: %w", err)
	}
	request.Header.Set("Authorization", "Bearer "+credential)
	response, err := a.client.Do(request)
	if err != nil {
		return "", fmt.Errorf("authorization service unavailable")
	}
	defer response.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(response.Body, 64<<10))
	if err != nil {
		return "", errors.New("authorization response unavailable")
	}
	if response.StatusCode != http.StatusOK {
		return "", errors.New("session authorization failed")
	}

	var meResp struct {
		UserID string `json:"user_id"`
	}
	if err := json.Unmarshal(payload, &meResp); err != nil {
		return "", errors.New("invalid authorization response")
	}
	userID := strings.TrimSpace(meResp.UserID)
	if userID == "" {
		return "", errors.New("authorization response has no subject")
	}
	return userID, nil
}

func (a *BackendSessionAuthorizer) Exchange(ctx context.Context, authorization string) (string, time.Time, error) {
	credential, err := tunnelBearerCredential(authorization)
	if err != nil {
		return "", time.Time{}, err
	}
	if a == nil || a.client == nil {
		return "", time.Time{}, errors.New("authorization service is not configured")
	}

	payload, err := json.Marshal(map[string]string{"token": credential})
	if err != nil {
		return "", time.Time{}, errors.New("token exchange request unavailable")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://backend/api/auth/refresh", bytes.NewReader(payload))
	if err != nil {
		return "", time.Time{}, fmt.Errorf("token exchange request: %w", err)
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := a.client.Do(request)
	if err != nil {
		return "", time.Time{}, errors.New("token exchange service unavailable")
	}
	defer response.Body.Close()
	responseBytes, err := io.ReadAll(io.LimitReader(response.Body, 64<<10))
	if err != nil {
		return "", time.Time{}, errors.New("token exchange response unavailable")
	}
	if response.StatusCode != http.StatusOK {
		return "", time.Time{}, errors.New("token exchange failed")
	}

	var refreshResp struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if err := json.Unmarshal(responseBytes, &refreshResp); err != nil {
		return "", time.Time{}, errors.New("invalid token exchange response")
	}
	if strings.TrimSpace(refreshResp.Token) == "" {
		return "", time.Time{}, errors.New("token exchange response has no token")
	}
	return refreshResp.Token, refreshResp.ExpiresAt, nil
}

type APIDeps struct {
	SessionAuthorizer TunnelSessionAuthorizer
	IsAdmin           func(*http.Request) bool
	Now               func() time.Time
}

type tunnelAPIRateLimiter struct {
	mu        sync.Mutex
	now       func() time.Time
	windows   map[string]tunnelAPIWindow
	lastSweep time.Time
}

type tunnelAPIWindow struct {
	start time.Time
	count int
}

func newTunnelAPIRateLimiter(now func() time.Time) *tunnelAPIRateLimiter {
	if now == nil {
		now = time.Now
	}
	return &tunnelAPIRateLimiter{now: now, windows: make(map[string]tunnelAPIWindow)}
}

func (l *tunnelAPIRateLimiter) sweepExpiredLocked(now time.Time) {
	if !l.lastSweep.IsZero() && now.Sub(l.lastSweep) < tunnelAPIRateWindow {
		return
	}
	l.lastSweep = now
	for key, window := range l.windows {
		if now.Sub(window.start) >= tunnelAPIRateWindow {
			delete(l.windows, key)
		}
	}
}

func (l *tunnelAPIRateLimiter) allow(key string, limit int) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now()
	window, ok := l.windows[key]
	if !ok && len(l.windows) >= tunnelAPIRateMaxTrackedKeys {
		l.sweepExpiredLocked(now)
		if len(l.windows) >= tunnelAPIRateMaxTrackedKeys {
			return false
		}
	}
	if !ok || now.Sub(window.start) >= tunnelAPIRateWindow {
		window = tunnelAPIWindow{start: now}
	}
	allowed := window.count < limit
	if allowed {
		window.count++
	}
	l.windows[key] = window
	return allowed
}

func tunnelSubjectDigest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:8])
}

func tunnelBearerCredential(authorization string) (string, error) {
	parts := strings.Fields(strings.TrimSpace(authorization))
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") || strings.TrimSpace(parts[1]) == "" {
		return "", errors.New("missing or invalid bearer token")
	}
	return parts[1], nil
}

func tunnelClientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func tunnelAPIError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Add("Vary", "Authorization")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": message})
}

func tunnelRateLimitError(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "60")
	tunnelAPIError(w, http.StatusTooManyRequests, "rate limit exceeded")
}

func decodeTunnelRequest(w http.ResponseWriter, r *http.Request, dst any) bool {
	if err := json.NewDecoder(r.Body).Decode(dst); err != nil {
		tunnelAPIError(w, http.StatusBadRequest, "invalid request body")
		return false
	}
	return true
}

func (s *Handler) RegisterAPIRoutes(r *mux.Router, deps APIDeps) {
	if deps.Now == nil {
		deps.Now = time.Now
	}
	if deps.SessionAuthorizer == nil {
		deps.SessionAuthorizer = NewBackendSessionAuthorizer(s.config.BackendSocketPath)
	}
	limiter := newTunnelAPIRateLimiter(deps.Now)

	r.HandleFunc("/api/registry/register", s.withTunnelSession(deps, limiter, tunnelAPIRegisterLimitPerMinute, s.handleRegister)).Methods("POST")
	r.HandleFunc("/api/tunnel/register", s.withTunnelSession(deps, limiter, tunnelAPIRegisterLimitPerMinute, s.handleTunnelRegister(deps))).Methods("POST")
	r.HandleFunc("/api/tunnel/token/exchange", s.withTunnelSession(deps, limiter, tunnelAPIExchangeLimitPerMinute, s.handleTunnelTokenExchange(deps))).Methods("POST")
	r.HandleFunc("/api/tunnel/status", s.withTunnelAdmin(deps, limiter, s.handleTunnelStatus)).Methods("GET")
	r.HandleFunc("/api/tunnel/nodes", s.withTunnelAdmin(deps, limiter, s.handleTunnelNodes)).Methods("GET")
	r.PathPrefix("/api/tunnel").HandlerFunc(tunnelUnmatched)
}

func (s *Handler) withTunnelSession(deps APIDeps, limiter *tunnelAPIRateLimiter, limit int, next func(http.ResponseWriter, *http.Request, string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		authorization := strings.TrimSpace(r.Header.Get("Authorization"))
		if authorization == "" {
			tunnelAPIError(w, http.StatusUnauthorized, "bearer token required")
			return
		}
		if deps.SessionAuthorizer == nil {
			tunnelAPIError(w, http.StatusServiceUnavailable, "session authorization not configured")
			return
		}
		userID, err := deps.SessionAuthorizer.Authorize(r.Context(), authorization)
		if err != nil || strings.TrimSpace(userID) == "" {
			tunnelAPIError(w, http.StatusUnauthorized, "invalid or expired session")
			return
		}
		userID = strings.TrimSpace(userID)
		if !limiter.allow("session|"+tunnelSubjectDigest(userID), limit) {
			tunnelRateLimitError(w)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, tunnelAPIMaxBodyBytes)
		next(w, r, userID)
	}
}

func (s *Handler) withTunnelAdmin(deps APIDeps, limiter *tunnelAPIRateLimiter, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if deps.IsAdmin == nil {
			tunnelAPIError(w, http.StatusServiceUnavailable, "admin authorization not configured")
			return
		}
		if !deps.IsAdmin(r) {
			tunnelAPIError(w, http.StatusUnauthorized, "admin JWT required")
			return
		}
		key := "admin|" + tunnelSubjectDigest(strings.TrimSpace(r.Header.Get("Authorization")))
		if !limiter.allow(key, tunnelAPIReadLimitPerMinute) {
			tunnelRateLimitError(w)
			return
		}
		next(w, r)
	}
}

func (s *Handler) handleTunnelRegister(deps APIDeps) func(http.ResponseWriter, *http.Request, string) {
	return func(w http.ResponseWriter, r *http.Request, userID string) {
		var request struct {
			DevID           string `json:"devId"`
			PeerID          string `json:"peerId"`
			ChainID         string `json:"chainId"`
			NodeType        string `json:"nodeType"`
			Type            string `json:"type"`
			InternalIP      string `json:"internalIP"`
			InternalP2PPort int    `json:"internalP2PPort"`
		}
		if !decodeTunnelRequest(w, r, &request) {
			return
		}

		devID := strings.TrimSpace(request.DevID)
		peerID := strings.TrimSpace(request.PeerID)
		if devID == "" {
			devID = peerID
		}
		if peerID != "" && devID != peerID {
			tunnelAPIError(w, http.StatusBadRequest, "devId and peerId must match")
			return
		}
		if devID == "" || strings.TrimSpace(request.InternalIP) == "" || request.InternalP2PPort <= 0 || request.InternalP2PPort > 65535 {
			tunnelAPIError(w, http.StatusBadRequest, "devId, internalIP and internalP2PPort are required")
			return
		}
		if userID != devID {
			tunnelAPIError(w, http.StatusForbidden, "session subject does not match device")
			return
		}

		nodeType := strings.TrimSpace(request.NodeType)
		if nodeType == "" {
			nodeType = strings.TrimSpace(request.Type)
		}
		if nodeType == "" {
			nodeType = "dev"
		}

		if _, claimed := s.registryManager.RegisterNodeViaTunnelAPI(devID, strings.TrimSpace(request.ChainID), strings.TrimSpace(request.InternalIP), request.InternalP2PPort, nodeType, s.config.ServerPublicHost, s.config.PublicRelayPort); !claimed {
			tunnelAPIError(w, http.StatusForbidden, "chainId already registered to another device")
			return
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"session_id":   devID,
			"control_hint": s.tunnelControlHint(),
			"relay_token":  "",
		})
	}
}

func (s *Handler) handleTunnelTokenExchange(deps APIDeps) func(http.ResponseWriter, *http.Request, string) {
	return func(w http.ResponseWriter, r *http.Request, userID string) {
		var request struct {
			Token   string `json:"token"`
			Refresh string `json:"refresh"`
			DevID   string `json:"devId"`
			PeerID  string `json:"peerId"`
		}
		if !decodeTunnelRequest(w, r, &request) {
			return
		}

		identity := strings.TrimSpace(request.DevID)
		peerID := strings.TrimSpace(request.PeerID)
		if identity == "" {
			identity = peerID
		}
		if peerID != "" && identity != peerID {
			tunnelAPIError(w, http.StatusBadRequest, "devId and peerId must match")
			return
		}
		if identity != "" && identity != userID {
			tunnelAPIError(w, http.StatusForbidden, "session subject does not match device")
			return
		}

		authorization := strings.TrimSpace(r.Header.Get("Authorization"))
		if authorization == "" {
			credential := strings.TrimSpace(request.Token)
			if credential == "" {
				credential = strings.TrimSpace(request.Refresh)
			}
			if credential == "" {
				tunnelAPIError(w, http.StatusUnauthorized, "bearer token required")
				return
			}
			authorization = "Bearer " + credential
		}

		controlToken, expiresAt, err := deps.SessionAuthorizer.Exchange(r.Context(), authorization)
		if err != nil || strings.TrimSpace(controlToken) == "" {
			tunnelAPIError(w, http.StatusUnauthorized, "token exchange failed")
			return
		}
		controlToken = strings.TrimSpace(controlToken)
		exchangedUser, err := deps.SessionAuthorizer.Authorize(r.Context(), "Bearer "+controlToken)
		if err != nil || strings.TrimSpace(exchangedUser) != userID {
			tunnelAPIError(w, http.StatusUnauthorized, "exchanged token subject mismatch")
			return
		}

		response := map[string]any{
			"session_id":    userID,
			"control_hint":  s.tunnelControlHint(),
			"control_token": controlToken,
		}
		if !expiresAt.IsZero() {
			response["expires_at"] = expiresAt.Format(time.RFC3339)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(response)
	}
}

func (s *Handler) handleTunnelStatus(w http.ResponseWriter, r *http.Request) {
	uptimeMs := time.Since(s.startTime).Milliseconds()
	days := uptimeMs / (1000 * 60 * 60 * 24)
	hours := (uptimeMs % (1000 * 60 * 60 * 24)) / (1000 * 60 * 60)
	minutes := (uptimeMs % (1000 * 60 * 60)) / (1000 * 60)
	seconds := (uptimeMs % (1000 * 60)) / 1000

	connectionRegistryMu.RLock()
	activeConnections := 0
	registeredConnections := len(connectionRegistry)
	for _, info := range connectionRegistry {
		if time.Since(info.LastSeen) < 60*time.Minute {
			activeConnections++
		}
	}
	connectionRegistryMu.RUnlock()

	var memory runtime.MemStats
	runtime.ReadMemStats(&memory)

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":                 "online",
		"uptime":                 fmt.Sprintf("%dd %dh %dm %ds", days, hours, minutes, seconds),
		"uptime_ms":              uptimeMs,
		"connections":            activeConnections,
		"registered_connections": registeredConnections,
		"memoryStats": map[string]uint64{
			"rss":        memory.Sys,
			"heap_total": memory.HeapSys,
			"heap_used":  memory.HeapAlloc,
		},
		"control_hint": s.tunnelControlHint(),
	})
}

func (s *Handler) handleTunnelNodes(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(s.registryManager.GetAllNodes())
}

func (s *Handler) tunnelControlHint() string {
	host := strings.TrimSpace(s.config.ServerPublicHost)
	if host == "" {
		host = "127.0.0.1"
	}
	return fmt.Sprintf("tcp://%s:%d", host, s.config.ControlListenerPort)
}

var tunnelAPIKnownPaths = map[string]bool{
	"/api/tunnel/register":       true,
	"/api/tunnel/token/exchange": true,
	"/api/tunnel/status":         true,
	"/api/tunnel/nodes":          true,
}

func tunnelUnmatched(w http.ResponseWriter, r *http.Request) {
	if tunnelAPIKnownPaths[r.URL.Path] {
		tunnelAPIError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	tunnelAPIError(w, http.StatusNotFound, "not found")
}
