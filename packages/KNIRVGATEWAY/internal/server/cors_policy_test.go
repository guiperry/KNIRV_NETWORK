package server

import "testing"

func TestGatewayAPICORSRuleConfigFallback(t *testing.T) {
	t.Setenv(gatewayCORSOriginsEnv, "")
	rule := gatewayAPICORSRule([]string{"https://cfg.test"})
	if !rule.AllowOrigin("https://cfg.test") {
		t.Errorf("configured origin not allowed when env is unset")
	}
	if rule.AllowOrigin("HTTPS://CFG.TEST") {
		t.Errorf("origin match must be exact and case-sensitive")
	}
	if rule.AllowOrigin("https://other.test") {
		t.Errorf("unlisted origin allowed")
	}
	if !rule.AllowCredentials {
		t.Errorf("credentials must be granted when the configured allowlist is non-empty")
	}
}

func TestGatewayAPICORSRuleEnvOverridesConfig(t *testing.T) {
	t.Setenv(gatewayCORSOriginsEnv, "https://env.test")
	rule := gatewayAPICORSRule([]string{"https://cfg.test"})
	if !rule.AllowOrigin("https://env.test") {
		t.Errorf("env origin not allowed")
	}
	if rule.AllowOrigin("https://cfg.test") {
		t.Errorf("config origin still allowed though env override is set")
	}
}

func TestGatewayAPICORSRuleEmptyDeniesAndNoCredentials(t *testing.T) {
	t.Setenv(gatewayCORSOriginsEnv, "")
	rule := gatewayAPICORSRule(nil)
	if rule.AllowOrigin("https://cfg.test") {
		t.Errorf("origin allowed with empty allowlist")
	}
	if rule.AllowCredentials {
		t.Errorf("credentials granted with empty allowlist")
	}
}

func TestGatewayProbeCORSRuleNeverCredentialed(t *testing.T) {
	rule := gatewayProbeCORSRule()
	if rule.AllowCredentials {
		t.Errorf("probe policy must never allow credentials")
	}
	if rule.AllowOrigin("") {
		t.Errorf("probe policy allowed an empty origin")
	}
	if !rule.AllowOrigin("https://probe.test") {
		t.Errorf("probe policy denied a browser probe origin")
	}
}

func TestGatewayIsCORSProbePath(t *testing.T) {
	for _, p := range []string{"/health"} {
		if !gatewayIsCORSProbePath(p) {
			t.Errorf("%s should use the probe policy", p)
		}
	}
	for _, p := range []string{"/", "/health/", "/healthz", "/api/v1/health", "/Health", "/version", "/version/x", ""} {
		if gatewayIsCORSProbePath(p) {
			t.Errorf("%q must use the API policy, not the probe policy", p)
		}
	}
}

func TestGatewayHealthBody(t *testing.T) {
	full := map[string]interface{}{
		"status": "healthy",
		"dht":    map[string]interface{}{"peer_id": "peer-literal"},
	}
	unprivileged := gatewayHealthBody(full, false)
	if len(unprivileged) != 1 || unprivileged["status"] != "ok" {
		t.Errorf("unprivileged body = %v, want status only", unprivileged)
	}
	if _, ok := unprivileged["dht"]; ok {
		t.Errorf("unprivileged body leaks dht status")
	}
	privileged := gatewayHealthBody(full, true)
	if _, ok := privileged["dht"]; !ok || len(privileged) != len(full) {
		t.Errorf("privileged body = %v, want full body", privileged)
	}
}
