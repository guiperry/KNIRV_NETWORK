package config

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMergeEnvUpdateKeepsRedactedValues(t *testing.T) {
	current := map[string]string{"API_KEY": "secret-1", "REGION": "eu"}
	got := mergeEnvUpdate(current, map[string]interface{}{
		"API_KEY": redactedEnvValue, // round-tripped mask: keep stored value
		"REGION":  "us",
		"NEW":     redactedEnvValue, // mask with nothing stored: dropped
		"TOKEN":   "t2",
	})
	if got["API_KEY"] != "secret-1" {
		t.Fatalf("API_KEY = %v, want stored value", got["API_KEY"])
	}
	if got["REGION"] != "us" || got["TOKEN"] != "t2" {
		t.Fatalf("plain updates lost: %v", got)
	}
	if _, ok := got["NEW"]; ok {
		t.Fatal("mask written as a value for an unknown name")
	}
}

func TestRedactConfigMasksEnvironmentWithoutMutatingStore(t *testing.T) {
	cfg := &MCPServerConfig{ServerID: "srv", Environment: map[string]string{"API_KEY": "secret-1"}}
	view := redactConfig(cfg)
	if view.Environment["API_KEY"] != redactedEnvValue {
		t.Fatalf("view value = %q, want mask", view.Environment["API_KEY"])
	}
	if cfg.Environment["API_KEY"] != "secret-1" {
		t.Fatal("redaction changed the stored config")
	}
}

func TestEnvNamePattern(t *testing.T) {
	for _, ok := range []string{"A", "API_KEY", "_x9"} {
		if !envNamePattern.MatchString(ok) {
			t.Errorf("%q rejected", ok)
		}
	}
	for _, bad := range []string{"", "9A", "A-B", "A B", strings.Repeat("A", 129)} {
		if envNamePattern.MatchString(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestSetEnvRejectsBadInputBeforeLookup(t *testing.T) {
	// No registry is attached: these requests must fail before any lookup.
	s := &MCPConfigService{}
	cases := map[string]string{
		"not an object": "[1]",
		"bad name":      `{"bad-name":"v"}`,
		"non-string":    `{"KEY":1}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPut, "/api/v1/mcp/servers/srv/env", strings.NewReader(body))
			s.SetEnvHandler(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400", rec.Code)
			}
		})
	}
}
