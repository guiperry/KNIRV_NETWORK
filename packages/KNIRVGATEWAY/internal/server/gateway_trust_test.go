package server

import (
	"bytes"
	"encoding/hex"
	"strings"
	"testing"
)

func envOf(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

// TestResolveRootPubKeyEnvStrict: a valid env key is used; a malformed env key
// is an error and never falls back to the pin.
func TestResolveRootPubKeyEnvStrict(t *testing.T) {
	good := "02" + strings.Repeat("11", 32)
	raw, src, err := resolveRootPubKey("testnet", envOf(map[string]string{rootPubKeyEnv: good}))
	if err != nil || src != "env" || !bytes.Equal(raw, mustHex(t, good)) {
		t.Fatalf("valid env key: raw=%x src=%q err=%v", raw, src, err)
	}
	for _, bad := range []string{
		"02" + strings.Repeat("11", 31),
		"04" + strings.Repeat("11", 32),
		strings.Repeat("zz", 33),
	} {
		if _, _, err := resolveRootPubKey("testnet", envOf(map[string]string{rootPubKeyEnv: bad})); err == nil {
			t.Fatalf("malformed env key accepted: %q", bad)
		}
	}
}

// TestResolveRootPubKeyNoneWithoutEnvOrPin: with nothing set and no pin, the
// source is "none" and the key is nil (the relay then refuses, v3.4).
func TestResolveRootPubKeyNoneWithoutEnvOrPin(t *testing.T) {
	raw, src, err := resolveRootPubKey("testnet", envOf(nil))
	if err != nil || raw != nil || src != "none" {
		t.Fatalf("want none: raw=%x src=%q err=%v", raw, src, err)
	}
}

// TestRootPubKeyEnvNeverLogsKeyBytes: the parse error text carries no key bytes.
func TestRootPubKeyErrorCarriesNoKeyBytes(t *testing.T) {
	secret := strings.Repeat("ab", 33)
	_, err := parseRootPubKeyHex("05" + secret[2:])
	if err == nil || strings.Contains(err.Error(), secret[2:]) {
		t.Fatalf("error leaks input: %v", err)
	}
}

func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
