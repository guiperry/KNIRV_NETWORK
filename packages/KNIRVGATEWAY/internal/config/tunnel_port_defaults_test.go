package config

import "testing"

func TestTunnelPortDefaultsMatchLauncher(t *testing.T) {
	t.Setenv("KNIRV_NETWORK_MODE", "testnet")
	t.Setenv("TUNNEL_REGISTRY_CONTROL_PORT", "")
	t.Setenv("TUNNEL_REGISTRY_PUBLIC_RELAY_PORT", "")
	t.Setenv("TUNNEL_REGISTRY_STUN_PORT", "")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.TunnelRegistryControlPort != 13003 {
		t.Errorf("control default = %d, want 13003", cfg.TunnelRegistryControlPort)
	}
	if cfg.TunnelRegistryRelayPort != 13004 {
		t.Errorf("relay default = %d, want 13004", cfg.TunnelRegistryRelayPort)
	}
	if cfg.TunnelRegistrySTUNPort != 13005 {
		t.Errorf("STUN default = %d, want 13005", cfg.TunnelRegistrySTUNPort)
	}
}
