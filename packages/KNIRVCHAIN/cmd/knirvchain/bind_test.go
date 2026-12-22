package main

import (
	"testing"
)

func TestT660_ResolveChainBindAddr_DefaultLoopback(t *testing.T) {
	t.Setenv(chainBindEnv, "")
	t.Setenv(chainAllowNonLoopbackEnv, "")
	got, err := resolveChainBindAddr(8545)
	if err != nil || got != "127.0.0.1:8545" {
		t.Fatalf("got %q err %v, want 127.0.0.1:8545", got, err)
	}
}

func TestT660_ResolveChainBindAddr_RefusesNonLoopbackWithoutOverride(t *testing.T) {
	t.Setenv(chainBindEnv, "0.0.0.0")
	t.Setenv(chainAllowNonLoopbackEnv, "")
	if _, err := resolveChainBindAddr(8545); err == nil {
		t.Fatal("expected refusal for 0.0.0.0 without override")
	}
}

func TestT660_ResolveChainBindAddr_NonLoopbackWithOverride(t *testing.T) {
	t.Setenv(chainBindEnv, "10.0.0.5")
	t.Setenv(chainAllowNonLoopbackEnv, "1")
	got, err := resolveChainBindAddr(8545)
	if err != nil || got != "10.0.0.5:8545" {
		t.Fatalf("got %q err %v", got, err)
	}
}

func TestT660_ResolveChainBindAddr_PortRange(t *testing.T) {
	t.Setenv(chainBindEnv, "")
	for _, bad := range []uint64{0, 65536, 1 << 32, ^uint64(0)} {
		if _, err := resolveChainBindAddr(bad); err == nil {
			t.Fatalf("port %d: expected range error", bad)
		}
	}
	if got, err := resolveChainBindAddr(65535); err != nil || got != "127.0.0.1:65535" {
		t.Fatalf("port 65535: got %q err %v", got, err)
	}
}
