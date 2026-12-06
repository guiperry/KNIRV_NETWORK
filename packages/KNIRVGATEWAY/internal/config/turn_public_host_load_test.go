package config

import "testing"

func TestValidatorLoadRefusesTurnPublicHostWithScheme(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("KNIRV_NETWORK_MODE", "testnet")
	t.Setenv("TURN_PUBLIC_HOST", "https://turn.example")
	if _, err := Load(); err == nil {
		t.Fatal("Load accepted TURN_PUBLIC_HOST with a scheme")
	}
}

func TestValidatorLoadTurnPublicHostTrimmed(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("KNIRV_NETWORK_MODE", "testnet")
	t.Setenv("TURN_PUBLIC_HOST", "  turn.knirv.example  ")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.TurnPublicHost != "turn.knirv.example" {
		t.Fatalf("TurnPublicHost = %q", cfg.TurnPublicHost)
	}
}
