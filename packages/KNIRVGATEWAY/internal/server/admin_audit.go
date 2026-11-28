package server

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"go.uber.org/zap"
)

// Audit log for the admin-gated KNIRVCHAIN write routes (chainAdminWriteExact and
// chainAdminWritePrefixes). One structured line per request is written after the
// admin gate decides, for allowed and rejected requests alike. The line never
// carries tokens, Authorization/Cookie/X-KNIRV-* values, query strings or bodies.

const (
	adminAuditOutcomeAllowed               = "allowed"
	adminAuditOutcomeDeniedUnauthenticated = "denied_unauthenticated"
	adminAuditOutcomeDeniedNotAdmin        = "denied_not_admin"
	adminAuditOutcomeUpstreamError         = "upstream_error"
	// adminAuditOutcomeDeniedBlocked is written for a request the gateway answers 404
	// because it targets a blocked or /internal/* chain route. The chain is never reached.
	adminAuditOutcomeDeniedBlocked = "denied_blocked"
	// adminAuditOutcomeDeniedBlockedSuppressed is the summary line for denied_blocked
	// attempts to one route that the rate limit (admin_audit_limit.go) did not log. It
	// carries suppressed_count and interval_start, and no remote or subject.
	adminAuditOutcomeDeniedBlockedSuppressed = "denied_blocked_suppressed"

	// adminAuditInternalRoute names the /internal/* family in the audit line. It is a
	// fixed string, never the raw path.
	adminAuditInternalRoute = "/internal/*"

	adminAuditMessage     = "chain_admin_audit"
	adminAuditMaxSubject  = 128
	adminAuditMaxRoute    = 128
	adminAuditMaxMethod   = 16
	adminAuditMaxAddr     = 64
	adminAuditEllipsis    = "..."
	adminAuditEmptyMarker = "-"
)

// chainAdminWriteEntry returns the chainAdminWriteExact key or chainAdminWritePrefixes
// base that the admin gate matches for r. It is the audited route name: it comes from
// the table, never from the raw request path. It must agree with
// isChainStateChangingGated; admin_audit_test.go pins that with a drift test.
func chainAdminWriteEntry(r *http.Request) (string, bool) {
	// The PoAuD routes are gated for every method (see isChainPoAuDGated), so they
	// are audited for every method too.
	if isChainPoAuDGated(r, nil) {
		return chainWriteGateKey(r), true
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return "", false
	}
	p := chainWriteGateKey(r)
	if chainAdminWriteExact[p] {
		return p, true
	}
	for _, base := range chainAdminWritePrefixes {
		if p == base || strings.HasPrefix(p, base+"/") {
			return base, true
		}
	}
	return "", false
}

// chainBlockedRouteName returns the audit route name for a request that the blocked
// matchers answer 404: the /internal/* family, or the chainBlockedPaths entry it
// normalises to. The name is never taken from the raw path. It must agree with
// isChainInternalRequest and isChainBlockedRequest.
func chainBlockedRouteName(r *http.Request) (string, bool) {
	if isChainInternalRequest(r, nil) {
		return adminAuditInternalRoute, true
	}
	if key := chainWriteGateKey(r); chainBlockedPaths[key] {
		return key, true
	}
	return "", false
}

// auditChainBlocked answers 404 for a blocked or /internal/* chain request. It writes one
// chain_admin_audit line per attempt, outcome denied_blocked, status 404, but only within
// the per-route rate limit (admin_audit_limit.go). Attempts over the limit are counted and
// written as one denied_blocked_suppressed summary per route per interval. The chain is
// never called. A request that reaches here without a table match is still answered 404,
// but its line carries the empty-route marker.
func auditChainBlocked(logger *zap.Logger) http.HandlerFunc {
	return auditChainBlockedLimited(logger, newBlockedAuditLimiter(time.Now))
}

// auditChainBlockedLimited is auditChainBlocked with the limiter supplied, so tests can
// inject a clock. Only the denied_blocked lines pass through lim. Gated admin writes are
// audited by auditChainAdminWrite and are never limited.
func auditChainBlockedLimited(logger *zap.Logger, lim *blockedAuditLimiter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		route, ok := chainBlockedRouteName(r)
		if !ok {
			route = adminAuditEmptyMarker
		}
		logLine, sum := lim.admit(route)
		http.NotFound(w, r)
		if sum != nil {
			emitChainAdminAudit(logger, adminAuditEvent{
				route:           route,
				method:          adminAuditEmptyMarker,
				outcome:         adminAuditOutcomeDeniedBlockedSuppressed,
				remote:          adminAuditEmptyMarker,
				subject:         adminAuditEmptyMarker,
				started:         sum.now.UTC(),
				finished:        true,
				upstreamStatus:  http.StatusNotFound,
				suppressedCount: sum.count,
				intervalStart:   sum.since.UTC(),
			})
		}
		if !logLine {
			return
		}
		emitChainAdminAudit(logger, adminAuditEvent{
			route:          route,
			method:         r.Method,
			outcome:        adminAuditOutcomeDeniedBlocked,
			remote:         gatewayRemoteHost(r.RemoteAddr),
			subject:        adminAuditSubject(r),
			started:        time.Now().UTC(),
			finished:       true,
			upstreamStatus: http.StatusNotFound,
		})
	}
}

// adminAuditGate is the admin gate shape (requireAdminJWT). The audit wrapper takes the
// real gate as a parameter, so the decision is made by the same code as before and
// the audit only observes it.
type adminAuditGate func(next http.HandlerFunc) http.HandlerFunc

// adminAuditWriter records the status the gate or the upstream writes. It forwards
// Flush and exposes Unwrap so ReverseProxy keeps the optional interfaces it uses.
type adminAuditWriter struct {
	http.ResponseWriter
	status int
}

func (w *adminAuditWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *adminAuditWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *adminAuditWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *adminAuditWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// auditChainAdminWrite wraps the admin gate for one audited route. Requests that the
// table does not cover go straight to the gate without a log line. For covered
// requests the line is written after the gate and the upstream have finished.
func auditChainAdminWrite(logger *zap.Logger, gate adminAuditGate, next http.HandlerFunc) http.HandlerFunc {
	gated := func(w http.ResponseWriter, r *http.Request, admitted *bool) {
		gate(func(w2 http.ResponseWriter, r2 *http.Request) {
			*admitted = true
			next(w2, r2)
		})(w, r)
	}
	return func(w http.ResponseWriter, r *http.Request) {
		route, ok := chainAdminWriteEntry(r)
		if !ok {
			var admitted bool
			gated(w, r, &admitted)
			return
		}
		ev := adminAuditEvent{
			route:    route,
			method:   r.Method,
			remote:   gatewayRemoteHost(r.RemoteAddr),
			subject:  adminAuditSubject(r),
			started:  time.Now().UTC(),
			finished: false,
		}
		aw := &adminAuditWriter{ResponseWriter: w}
		var admitted bool
		defer func() {
			// 0 means the wrapper saw no WriteHeader or Write (panic, hijacked 101,
			// client abort before the proxy wrote). It is logged as 0, not as 200.
			ev.upstreamStatus = aw.status
			ev.outcome = adminAuditOutcome(admitted, ev.finished, aw.status)
			emitChainAdminAudit(logger, ev)
		}()
		gate(func(w2 http.ResponseWriter, r2 *http.Request) {
			admitted = true
			next(w2, r2)
		})(aw, r)
		ev.finished = true
	}
}

// adminAuditOutcome maps the gate and upstream result to the four audit outcomes.
// Status 0 means nothing was written. A request the gate admitted and the upstream
// answered with 5xx, or that did not finish (panic), is upstream_error. Any other
// admitted request is allowed. A refused request is denied_not_admin only for 403.
// Every other refusal (401, 405, 503 from the gate) is denied_unauthenticated, and the
// status field says which one.
func adminAuditOutcome(admitted, finished bool, status int) string {
	if admitted {
		if !finished || status >= http.StatusInternalServerError {
			return adminAuditOutcomeUpstreamError
		}
		return adminAuditOutcomeAllowed
	}
	if status == http.StatusForbidden {
		return adminAuditOutcomeDeniedNotAdmin
	}
	return adminAuditOutcomeDeniedUnauthenticated
}

type adminAuditEvent struct {
	route          string
	method         string
	outcome        string
	remote         string
	subject        string
	started        time.Time
	finished       bool
	upstreamStatus int
	// suppressedCount and intervalStart are written only on a denied_blocked_suppressed
	// summary line.
	suppressedCount uint64
	intervalStart   time.Time
}

// adminAuditSubject returns the sub claim of the bearer token when its signature and
// expiry check out, else "". It is read for logging only and never used for a decision.
func adminAuditSubject(r *http.Request) string {
	secret := adminJWTSecret()
	if secret == "" {
		return ""
	}
	parts := strings.SplitN(strings.TrimSpace(r.Header.Get("Authorization")), " ", 2)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return ""
	}
	claims := &adminClaims{}
	token, err := jwt.ParseWithClaims(strings.TrimSpace(parts[1]), claims, func(t *jwt.Token) (interface{}, error) {
		if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("unexpected signing method")
		}
		return []byte(secret), nil
	}, jwt.WithValidMethods([]string{"HS256"}), jwt.WithExpirationRequired())
	if err != nil || !token.Valid {
		return ""
	}
	return claims.Subject
}

// emitChainAdminAudit writes the line. A nil logger writes nothing. A panic in the
// logger is recovered, so the audit can never change the response to the client.
func emitChainAdminAudit(logger *zap.Logger, ev adminAuditEvent) {
	if logger == nil {
		return
	}
	defer func() { _ = recover() }()
	fields := []zap.Field{
		zap.String("ts", ev.started.Format(time.RFC3339Nano)),
		zap.String("route", sanitizeAdminAuditField(ev.route, adminAuditMaxRoute)),
		zap.String("method", sanitizeAdminAuditField(ev.method, adminAuditMaxMethod)),
		zap.String("outcome", ev.outcome),
		zap.Int("status", ev.upstreamStatus),
		zap.String("subject", sanitizeAdminAuditField(ev.subject, adminAuditMaxSubject)),
		zap.String("remote_addr", sanitizeAdminAuditField(ev.remote, adminAuditMaxAddr)),
		zap.String("request_id", newAdminAuditRequestID()),
	}
	if ev.outcome == adminAuditOutcomeDeniedBlockedSuppressed {
		fields = append(fields,
			zap.Uint64("suppressed_count", ev.suppressedCount),
			zap.String("interval_start", ev.intervalStart.Format(time.RFC3339Nano)),
		)
	}
	if ev.outcome == adminAuditOutcomeAllowed {
		logger.Info(adminAuditMessage, fields...)
		return
	}
	logger.Warn(adminAuditMessage, fields...)
}

// sanitizeAdminAuditField makes one value safe for a one-line log field. Invalid UTF-8
// is replaced, control characters (including CR, LF and ESC) and U+2028/U+2029 are
// written as \uXXXX, and a backslash is doubled so escapes cannot be forged. The value
// is cut after max runes and an empty value becomes "-".
func sanitizeAdminAuditField(s string, max int) string {
	if s == "" {
		return adminAuditEmptyMarker
	}
	s = strings.ToValidUTF8(s, "�")
	var b strings.Builder
	n := 0
	for _, r := range s {
		if n >= max {
			b.WriteString(adminAuditEllipsis)
			break
		}
		switch {
		case r == '\\':
			b.WriteString(`\\`)
		case r < 0x20 || (r >= 0x7f && r <= 0x9f) || r == 0x2028 || r == 0x2029:
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			b.WriteRune(r)
		}
		n++
	}
	return b.String()
}

// newAdminAuditRequestID returns 8 random bytes in hex. It is generated per audited
// request, so a client header cannot choose it.
func newAdminAuditRequestID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return adminAuditEmptyMarker
	}
	return hex.EncodeToString(b[:])
}
