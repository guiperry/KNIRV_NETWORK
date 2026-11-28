package config

import "testing"

// TUNNEL_TOKEN_FILE is loaded verbatim; the file itself is checked when the
// tunnel starts (internal/cloudflare), not here.
func TestLoadReadsTunnelTokenFilePath(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("KNIRV_NETWORK_MODE", "testnet")
	t.Setenv("TUNNEL_TOKEN_FILE", "/run/secrets/knirv-tunnel.token")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.CloudflaredTokenFile != "/run/secrets/knirv-tunnel.token" {
		t.Fatalf("CloudflaredTokenFile = %q", cfg.CloudflaredTokenFile)
	}
}

func TestLoadTunnelTokenFileUnsetIsEmpty(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("KNIRV_NETWORK_MODE", "testnet")
	t.Setenv("TUNNEL_TOKEN_FILE", "")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.CloudflaredTokenFile != "" {
		t.Fatalf("CloudflaredTokenFile = %q, want empty", cfg.CloudflaredTokenFile)
	}
}
