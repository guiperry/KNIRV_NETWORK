package server

// gatewayCORSRule is one CORS policy: which origins may read responses and
// whether those responses may carry credentials. It is built by the pure
// functions below so the policy can be tested without the full gateway.
type gatewayCORSRule struct {
	AllowOrigin      func(origin string) bool
	AllowCredentials bool
}

// gatewayAPICORSRule is the policy for API routes. The origin allowlist is
// KNIRV_GATEWAY_CORS_ORIGINS when set, otherwise the configured list. Responses
// carry credentials only when that allowlist is non-empty.
func gatewayAPICORSRule(configured []string) gatewayCORSRule {
	origins := gatewayCORSOriginsFromEnv(configured)
	return gatewayCORSRule{
		AllowOrigin:      func(origin string) bool { return gatewayCORSOriginAllowed(origin, origins) },
		AllowCredentials: len(origins) > 0,
	}
}

// gatewayProbeCORSRule is the separate policy for the /health probe. Browser
// probes call it cross-origin, so any non-empty origin is answered, but
// credentials are never granted. The body is reduced to status for callers
// without the internal token or an admin JWT, by gatewayHealthBody.
func gatewayProbeCORSRule() gatewayCORSRule {
	return gatewayCORSRule{
		AllowOrigin:      func(origin string) bool { return origin != "" },
		AllowCredentials: false,
	}
}

// gatewayIsCORSProbePath reports whether path is served by the probe policy.
// Only /health is listed: the gateway has no /version route (F-V3). Matching is
// exact: sub-paths and case variants use the API policy.
func gatewayIsCORSProbePath(path string) bool {
	return path == "/health"
}

// gatewayHealthBody returns the /health body. Only privileged callers (the
// gateway's internal token or an admin JWT, see healthCallerPrivileged) get the
// full body. Everyone else gets status only: the full body holds the DHT peer
// ID, self multiaddrs and peer count, and the probe policy lets any origin read
// the response. Launcher, monitor and manager probes check the HTTP status only.
func gatewayHealthBody(full map[string]interface{}, privileged bool) map[string]interface{} {
	if privileged {
		return full
	}
	return map[string]interface{}{"status": "ok"}
}
