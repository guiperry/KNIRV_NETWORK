package config

import "testing"

// The gateway trims the configured internal token at load, the same way
// KNIRVCHAIN trims its copy, so both sides compare the same bytes.
func TestLoadTrimsInternalAuthToken(t *testing.T) {
	// Run in an empty directory so Load() finds no .env files to read.
	t.Chdir(t.TempDir())
	// Testnet mode: production would require SESSION_SECRET.
	t.Setenv("KNIRV_NETWORK_MODE", "testnet")
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "  tok-abc \n")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.InternalAuthToken != "tok-abc" {
		t.Fatalf("InternalAuthToken = %q, want trimmed %q", cfg.InternalAuthToken, "tok-abc")
	}
}

func TestLoadWhitespaceOnlyInternalAuthTokenIsUnset(t *testing.T) {
	t.Chdir(t.TempDir())
	// Testnet mode: production would require SESSION_SECRET.
	t.Setenv("KNIRV_NETWORK_MODE", "testnet")
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "   ")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.InternalAuthToken != "" {
		t.Fatalf("whitespace-only token must load as unset, got %q", cfg.InternalAuthToken)
	}
}
