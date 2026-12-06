package routes

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/knirvcorp/knirvoracle/internal/oracle"
	"go.uber.org/zap"
)

// The operator routes accept the launcher-generated KNIRV_INTERNAL_AUTH_TOKEN, or
// the optional KNIRV_VERIFIER_REGISTRATION_TOKEN, and fail closed (403) when
// neither is configured or the supplied value matches neither.
func TestOperatorTokenAcceptsInternalOrOptionalToken(t *testing.T) {
	r := NewOracleRoutes(newTestOracleWithMode(t, oracle.ModeActive), zap.NewNop())
	mux := http.NewServeMux()
	r.RegisterInternalRoutes(mux)

	// verifiers/register (formerly an inline check) and authority/resolve share the gate.
	paths := []string{"/oracle/v3/verifiers/register", "/oracle/v3/authority/resolve"}
	post := func(path, token string) int {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		mux.ServeHTTP(rec, req)
		return rec.Code
	}

	for _, path := range paths {
		t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "")
		t.Setenv("KNIRV_VERIFIER_REGISTRATION_TOKEN", "")
		for _, tok := range []string{"", "anything"} {
			if c := post(path, tok); c != http.StatusForbidden {
				t.Fatalf("%s: nothing configured, token %q: %d, want 403", path, tok, c)
			}
		}

		// Only the launcher-generated internal token is set.
		t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "internal-tok")
		if c := post(path, "wrong"); c != http.StatusForbidden {
			t.Fatalf("%s: wrong token with internal set: %d, want 403", path, c)
		}
		if c := post(path, ""); c != http.StatusForbidden {
			t.Fatalf("%s: no token with internal set: %d, want 403", path, c)
		}
		if c := post(path, "internal-tok"); c == http.StatusForbidden {
			t.Fatalf("%s: internal token refused", path)
		}

		// Both set: either is accepted, others are not.
		t.Setenv("KNIRV_VERIFIER_REGISTRATION_TOKEN", "extra-tok")
		for _, tok := range []string{"internal-tok", "extra-tok"} {
			if c := post(path, tok); c == http.StatusForbidden {
				t.Fatalf("%s: accepted token %q refused", path, tok)
			}
		}
		if c := post(path, "wrong"); c != http.StatusForbidden {
			t.Fatalf("%s: wrong token with both set: %d, want 403", path, c)
		}

		// Only the optional token set (legacy setup) still works.
		t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "")
		if c := post(path, "extra-tok"); c == http.StatusForbidden {
			t.Fatalf("%s: optional token refused when internal unset", path)
		}
		if c := post(path, "internal-tok"); c != http.StatusForbidden {
			t.Fatalf("%s: stale internal token accepted when internal unset", path)
		}
	}
}

func TestOperatorTokenMatchesRejectsEmpty(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "  ")
	t.Setenv("KNIRV_VERIFIER_REGISTRATION_TOKEN", "")
	if operatorTokenMatches("") {
		t.Fatal("empty supplied value matched an unconfigured token")
	}
}
