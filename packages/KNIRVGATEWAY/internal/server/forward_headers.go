package server

import (
	"context"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
)

// gatewayCORSOriginsEnv overrides the CORS origin allowlist. Comma-separated,
// exact-match origins such as https://app.example.com.
const gatewayCORSOriginsEnv = "KNIRV_GATEWAY_CORS_ORIGINS"

// ctxKey is the private context key type for values the gateway itself sets on
// outbound proxy requests. Inbound client headers can never populate it.
type ctxKey int

const gatewayInternalTokenCtxKey ctxKey = iota

// withGatewayInternalToken returns a child context carrying the gateway's own
// internal token for the backend it proxies to.
func withGatewayInternalToken(ctx context.Context, token string) context.Context {
	return context.WithValue(ctx, gatewayInternalTokenCtxKey, token)
}

// gatewayInternalTokenFrom reads the gateway-set internal token, if any.
func gatewayInternalTokenFrom(ctx context.Context) (string, bool) {
	if ctx == nil {
		return "", false
	}
	tok, ok := ctx.Value(gatewayInternalTokenCtxKey).(string)
	return tok, ok
}

// gatewayForwardMarkerCtxKey marks a request the gateway itself forwards to the
// KNIRVSERVER app socket. Like the internal token it lives in the context, so a
// client cannot set it by sending a header.
const gatewayForwardMarkerCtxKey ctxKey = gatewayInternalTokenCtxKey + 1

// withGatewayForwardMarker returns a child context carrying the gateway's
// app-forward marker.
func withGatewayForwardMarker(ctx context.Context) context.Context {
	return context.WithValue(ctx, gatewayForwardMarkerCtxKey, true)
}

// gatewayForwardMarkerFrom reports whether the gateway set the app-forward marker.
func gatewayForwardMarkerFrom(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	on, _ := ctx.Value(gatewayForwardMarkerCtxKey).(bool)
	return on
}

// stripInboundIdentityHeaders removes every client-supplied header a backend
// could mistake for identity or forwarding metadata: X-KNIRV-*, X-Forwarded-*,
// Forwarded and X-Real-IP. Matching is case-insensitive.
//
// X-Forwarded-Proto and X-Forwarded-Host are stripped too (F-V4, pinned by
// TestSanitizeForwardedProtoHost). A TLS-terminating proxy in front of the
// gateway therefore does not pass its scheme or host to backends: they see the
// gateway's own view. A backend that builds redirects from X-Forwarded-Proto
// must not rely on it.
func stripInboundIdentityHeaders(h http.Header) {
	for k := range h {
		lk := strings.ToLower(k)
		if strings.HasPrefix(lk, "x-knirv-") ||
			strings.HasPrefix(lk, "x-forwarded-") ||
			lk == "forwarded" ||
			lk == "x-real-ip" {
			delete(h, k)
		}
	}
}

// gatewayBoundWalletCtxKey carries the session's bound wallet (from
// /api/auth/me) to the KNIRVCHAIN mint proxy. Context only, like the token.
const gatewayBoundWalletCtxKey ctxKey = gatewayForwardMarkerCtxKey + 1

// withGatewayBoundWallet returns a child context carrying the bound wallet.
func withGatewayBoundWallet(ctx context.Context, wallet string) context.Context {
	return context.WithValue(ctx, gatewayBoundWalletCtxKey, wallet)
}

// gatewayBoundWalletFrom reads the gateway-set bound wallet, if any.
func gatewayBoundWalletFrom(ctx context.Context) (string, bool) {
	if ctx == nil {
		return "", false
	}
	wallet, ok := ctx.Value(gatewayBoundWalletCtxKey).(string)
	return wallet, ok
}

// gatewayRemoteHost returns the host part of a TCP RemoteAddr. Unix-socket,
// empty or unparseable peers return "" so no forwarding header is written.
func gatewayRemoteHost(remoteAddr string) string {
	if remoteAddr == "" || strings.HasPrefix(remoteAddr, "@") || strings.HasPrefix(remoteAddr, "/") {
		return ""
	}
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return ""
	}
	return host
}

// sanitizeForwardedRequest rewrites the outbound request so that identity and
// forwarding headers come only from the gateway: inbound copies are stripped,
// X-Forwarded-For and X-Real-IP are set from the peer address, and the
// internal token and the app-forward marker are set only from the gateway-owned
// request context.
func sanitizeForwardedRequest(out *http.Request, remoteAddr string) {
	if out.Header == nil {
		out.Header = make(http.Header)
	}
	stripInboundIdentityHeaders(out.Header)
	if host := gatewayRemoteHost(remoteAddr); host != "" {
		out.Header.Set("X-Forwarded-For", host)
		out.Header.Set("X-Real-IP", host)
	}
	if tok, ok := gatewayInternalTokenFrom(out.Context()); ok && tok != "" {
		out.Header.Set("X-KNIRV-Internal-Token", tok)
	}
	if gatewayForwardMarkerFrom(out.Context()) {
		out.Header.Set(KnirvServerAppForwardHeader, "1")
	}
	if wallet, ok := gatewayBoundWalletFrom(out.Context()); ok && wallet != "" {
		out.Header.Set("X-KNIRV-Bound-Wallet", wallet)
	}
}

// gatewayRewrite returns the ReverseProxy Rewrite func shared by every gateway
// upstream proxy, socket and HTTP alike. It points the outbound request at
// target (joining the target path as NewSingleHostReverseProxy does), keeps the
// client Host, and runs sanitizeForwardedRequest so no inbound identity or
// forwarding header reaches a backend. Rewrite (not Director) is used so the
// stdlib does not append its own X-Forwarded-For.
func gatewayRewrite(target *url.URL) func(*httputil.ProxyRequest) {
	return func(pr *httputil.ProxyRequest) {
		pr.SetURL(target)
		pr.Out.Host = pr.In.Host
		sanitizeForwardedRequest(pr.Out, pr.In.RemoteAddr)
	}
}

// chainCredentialHeaders are the client credentials KNIRVCHAIN must never see.
// KNIRVCHAIN authenticates gateway callers with X-KNIRV-Internal-Token and
// peers with X-KNIRV-Peer-Auth, never with a session JWT or a cookie, so a
// forwarded admin bearer token is a credential it has no use for.
var chainCredentialHeaders = []string{"Authorization", "Cookie", "Proxy-Authorization"}

// stripChainCredentialHeaders removes the client's credential headers from an
// outbound chain-socket request. It runs after sanitizeForwardedRequest, which
// has already set the gateway's own internal token from the request context,
// so that token is left in place.
func stripChainCredentialHeaders(h http.Header) {
	// Sweep every key case-insensitively: net/http canonicalises names on the
	// wire, but an in-process map key such as "cookie" would slip past Del.
	for k := range h {
		for _, c := range chainCredentialHeaders {
			if strings.EqualFold(k, c) {
				delete(h, k)
				break
			}
		}
	}
}

// newChainSocketProxy is newSocketProxy for the KNIRVCHAIN socket. Every request
// it forwards loses the client's Authorization, Cookie and Proxy-Authorization
// headers. The other socket proxies keep them: backend_server needs the session
// JWT.
func newChainSocketProxy(socketPath, targetBase string) *httputil.ReverseProxy {
	proxy := newSocketProxy(socketPath, targetBase)
	rewrite := proxy.Rewrite
	proxy.Rewrite = func(pr *httputil.ProxyRequest) {
		rewrite(pr)
		stripChainCredentialHeaders(pr.Out.Header)
	}
	return proxy
}

// gatewayCORSOriginAllowed reports whether origin exactly matches an entry in
// allow. The match is case-sensitive. An empty origin or an empty allowlist
// never matches.
func gatewayCORSOriginAllowed(origin string, allow []string) bool {
	if origin == "" {
		return false
	}
	for _, a := range allow {
		if a != "" && origin == a {
			return true
		}
	}
	return false
}

// parseOriginList splits a comma-separated origin list, trimming blanks.
func parseOriginList(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// gatewayCORSOriginsFromEnv returns the origins named by
// KNIRV_GATEWAY_CORS_ORIGINS when set, otherwise fallback.
func gatewayCORSOriginsFromEnv(fallback []string) []string {
	if raw := strings.TrimSpace(os.Getenv(gatewayCORSOriginsEnv)); raw != "" {
		return parseOriginList(raw)
	}
	return fallback
}

// gatewayAdminMethodAllowed is the method gate for requireAdminJWT. Any other
// method is rejected with 405 before token checks run.
func gatewayAdminMethodAllowed(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodOptions:
		return true
	default:
		return false
	}
}
