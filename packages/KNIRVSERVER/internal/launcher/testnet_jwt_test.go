package launcher

import (
	"bytes"
	"log"
	"os"
	"strings"
	"testing"
)

func TestTestnetJWTEnvRejectsFallbackWithoutExplicitOptIn(t *testing.T) {
	canary := testSecret(t)[:launcherJWTMinSecretBytes-1]
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(previous) })

	_, err := testnetJWTEnv(canary, "", "", "")
	if err == nil || !strings.Contains(err.Error(), testnetEphemeralJWTEnv) {
		t.Fatalf("short testnet JWT error = %v, want explicit opt-in guidance", err)
	}
	if strings.Contains(logs.String(), canary) || strings.Contains(err.Error(), canary) {
		t.Fatal("testnet JWT canary appeared in logs or error")
	}
	if entries, readErr := os.ReadDir(t.TempDir()); readErr != nil || len(entries) != 0 {
		t.Fatalf("testnet JWT resolution wrote files: entries=%d err=%v", len(entries), readErr)
	}
}

func TestTestnetJWTEnvUsesConfiguredSecretOrEphemeralOptIn(t *testing.T) {
	configured := testSecret(t)
	entries, err := testnetJWTEnv(configured, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || entries[0] != "KNIRV_SECURITY_JWT_SECRET="+configured || entries[1] != "KNIRV_JWT_SECRET="+configured {
		t.Fatal("configured testnet JWT was not propagated exactly")
	}

	ephemeral, err := testnetJWTEnv("", "", "", "1")
	if err != nil {
		t.Fatal(err)
	}
	if len(ephemeral) != 2 || ephemeral[0] != strings.Replace(ephemeral[1], "KNIRV_JWT_SECRET=", "KNIRV_SECURITY_JWT_SECRET=", 1) {
		t.Fatal("ephemeral JWT entries are not paired")
	}
	secret := strings.TrimPrefix(ephemeral[1], "KNIRV_JWT_SECRET=")
	if len(secret) < launcherJWTMinSecretBytes || secret == configured {
		t.Fatal("ephemeral JWT is not a fresh strong secret")
	}
	if _, err := testnetJWTEnv("", "", "", "true"); err == nil {
		t.Fatal("only the exact opt-in value 1 may enable an ephemeral JWT")
	}
}
