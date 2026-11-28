package config

import (
	"strings"
	"testing"
)

// identityEnv clears the environment variables that select the network mode,
// chain ID and client-only flag, so each test starts from the code defaults.
// Load() also reads .env files, so each test runs in an empty temp directory.
func identityEnv(t *testing.T) {
	t.Helper()
	t.Chdir(t.TempDir())
	t.Setenv("KNIRV_NETWORK_MODE", "")
	t.Setenv("KNIRV_TESTNET", "")
	t.Setenv("KNIRV_CHAIN_ID", "")
	t.Setenv("CHAIN_NODE_ROLE", "")
	t.Setenv("CHAIN_CLIENT_ONLY", "")
	t.Setenv("CHAIN_IS_BOOTNODE", "")
	// Production requires these; supplying them keeps the default-mode tests
	// about identity rather than secret presence.
	t.Setenv("SESSION_SECRET", "identity-test-session-secret")
	t.Setenv("TURN_SERVER_ENABLED", "false")
}

func TestDefaultChainIDWithoutModeIsMainnet(t *testing.T) {
	identityEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.ChainID != ChainIDMainnet {
		t.Fatalf("default ChainID = %q, want production %q", cfg.ChainID, ChainIDMainnet)
	}
}

func TestDefaultChainIDTestnetIsTestnetOne(t *testing.T) {
	identityEnv(t)
	t.Setenv("KNIRV_NETWORK_MODE", "testnet")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.ChainID != "knirv-testnet-1" {
		t.Fatalf("testnet ChainID = %q, want knirv-testnet-1", cfg.ChainID)
	}
}

func TestDefaultChainIDLegacyModeKeepsLegacyValue(t *testing.T) {
	identityEnv(t)
	t.Setenv("KNIRV_NETWORK_MODE", "development")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.ChainID != "knirv-1" {
		t.Fatalf("development ChainID = %q, want unchanged legacy knirv-1", cfg.ChainID)
	}
}

func TestChainIDAliasesAreCanonicalizedOnLoad(t *testing.T) {
	for _, alias := range []string{"knirv-server-testnet", "testnet", " testnet "} {
		identityEnv(t)
		t.Setenv("KNIRV_NETWORK_MODE", "testnet")
		t.Setenv("KNIRV_CHAIN_ID", alias)
		cfg, err := Load()
		if err != nil {
			t.Fatalf("Load(%q): %v", alias, err)
		}
		if cfg.ChainID != "knirv-testnet-1" {
			t.Fatalf("KNIRV_CHAIN_ID=%q loaded as %q, want knirv-testnet-1", alias, cfg.ChainID)
		}
	}
}

func TestExplicitProductionChainIDIsNotRemapped(t *testing.T) {
	identityEnv(t)
	t.Setenv("KNIRV_CHAIN_ID", "knirv-1")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.ChainID != "knirv-1" {
		t.Fatalf("explicit knirv-1 loaded as %q; only the testnet aliases are rewritten", cfg.ChainID)
	}
}

func TestCanonicalChainIDTable(t *testing.T) {
	cases := map[string]string{
		"knirv-server-testnet": "knirv-testnet-1",
		"testnet":              "knirv-testnet-1",
		"knirv-testnet-1":      "knirv-testnet-1",
		"knirv-mainnet":        "knirv-mainnet",
		"knirv-1":              "knirv-1",
		"knirvoracle-1":        "knirvoracle-1",
	}
	for in, want := range cases {
		if got := CanonicalChainID(in); got != want {
			t.Errorf("CanonicalChainID(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRootDefaultsToNotClientOnly(t *testing.T) {
	identityEnv(t)
	t.Setenv("CHAIN_NODE_ROLE", "Root")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.ChainClientOnly {
		t.Fatal("Root with CHAIN_CLIENT_ONLY unset must default to ClientOnly=false")
	}
}

func TestRootExplicitClientOnlyTrueIsRefused(t *testing.T) {
	identityEnv(t)
	t.Setenv("CHAIN_NODE_ROLE", "Root")
	t.Setenv("CHAIN_CLIENT_ONLY", "true")
	cfg, err := Load()
	if err == nil {
		t.Fatalf("Load accepted Root with CHAIN_CLIENT_ONLY=true (ClientOnly=%v); want refusal", cfg.ChainClientOnly)
	}
	if !strings.Contains(err.Error(), "CHAIN_NODE_ROLE=Root") {
		t.Fatalf("refusal message does not name the conflict: %v", err)
	}
}

func TestRootExplicitClientOnlyFalseIsAccepted(t *testing.T) {
	identityEnv(t)
	t.Setenv("CHAIN_NODE_ROLE", "Root")
	t.Setenv("CHAIN_CLIENT_ONLY", "false")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.ChainClientOnly {
		t.Fatal("explicit CHAIN_CLIENT_ONLY=false on Root must stay false")
	}
}

func TestClientDefaultsToClientOnly(t *testing.T) {
	identityEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.ChainClientOnly {
		t.Fatal("default Client role must keep ClientOnly=true")
	}
}

// TestValidatorRootRoleCaseAndSpacing: the Root refusal must not be bypassed
// by role spelling (case, surrounding spaces) or by a non-canonical true
// spelling of CHAIN_CLIENT_ONLY.
func TestValidatorRootRoleCaseAndSpacing(t *testing.T) {
	roles := []string{"Root", "root", "ROOT", " Root ", "\troot\t"}
	trues := []string{"true", "TRUE", "True", " true ", "1", "yes", "YES", "on", "ON"}
	for _, role := range roles {
		for _, v := range trues {
			identityEnv(t)
			t.Setenv("CHAIN_NODE_ROLE", role)
			t.Setenv("CHAIN_CLIENT_ONLY", v)
			if _, err := Load(); err == nil {
				t.Errorf("role %q with CHAIN_CLIENT_ONLY=%q was accepted; want refusal", role, v)
			}
		}
		for _, v := range []string{"false", "FALSE", "0", "no", "Off"} {
			identityEnv(t)
			t.Setenv("CHAIN_NODE_ROLE", role)
			t.Setenv("CHAIN_CLIENT_ONLY", v)
			cfg, err := Load()
			if err != nil {
				t.Fatalf("role %q with CHAIN_CLIENT_ONLY=%q: Load: %v", role, v, err)
			}
			if cfg.ChainClientOnly {
				t.Errorf("role %q with CHAIN_CLIENT_ONLY=%q loaded ClientOnly=true", role, v)
			}
		}
	}
}

// TestClientOnlyOnSpellingIsTrue: on/ON is a recognised true spelling for a
// Client, so it loads ClientOnly=true rather than being refused.
func TestClientOnlyOnSpellingIsTrue(t *testing.T) {
	for _, v := range []string{"on", "ON"} {
		identityEnv(t)
		t.Setenv("CHAIN_CLIENT_ONLY", v)
		cfg, err := Load()
		if err != nil {
			t.Fatalf("CHAIN_CLIENT_ONLY=%q: Load: %v", v, err)
		}
		if !cfg.ChainClientOnly {
			t.Fatalf("CHAIN_CLIENT_ONLY=%q loaded ClientOnly=false; want true", v)
		}
	}
}

// TestClientOnlyUnrecognisedValueRefusedAtLoad: an unknown CHAIN_CLIENT_ONLY
// value is a load error for every role, and the message names the variable.
func TestClientOnlyUnrecognisedValueRefusedAtLoad(t *testing.T) {
	for _, role := range []string{"Root", "Client"} {
		identityEnv(t)
		t.Setenv("CHAIN_NODE_ROLE", role)
		t.Setenv("CHAIN_CLIENT_ONLY", "maybe")
		_, err := Load()
		if err == nil {
			t.Fatalf("role %q with CHAIN_CLIENT_ONLY=maybe loaded; want refusal", role)
		}
		if !strings.Contains(err.Error(), "CHAIN_CLIENT_ONLY") {
			t.Fatalf("refusal does not name CHAIN_CLIENT_ONLY: %v", err)
		}
	}
}

// TestClientOnlyWhitespaceOnlyRefused: a value that is only spaces is set but
// unrecognised, so it is refused rather than treated as unset.
func TestClientOnlyWhitespaceOnlyRefused(t *testing.T) {
	identityEnv(t)
	t.Setenv("CHAIN_CLIENT_ONLY", "   ")
	if _, err := Load(); err == nil {
		t.Fatal("whitespace-only CHAIN_CLIENT_ONLY loaded; want refusal")
	}
}

// TestOtherBoolEnvParsingUnchanged: getEnvBool is still the strict parser for
// other variables, so TRUE is not true there.
func TestOtherBoolEnvParsingUnchanged(t *testing.T) {
	t.Setenv("CHAIN_IS_BOOTNODE", "TRUE")
	if getEnvBool("CHAIN_IS_BOOTNODE", false) {
		t.Fatal("getEnvBool changed: TRUE parsed as true; only CHAIN_CLIENT_ONLY is case-insensitive")
	}
}
