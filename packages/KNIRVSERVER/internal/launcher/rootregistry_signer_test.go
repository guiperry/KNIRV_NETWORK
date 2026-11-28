package launcher

import (
	"context"
	"encoding/hex"
	"strings"
	"testing"

	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
)

// legacyRootSignerForTest builds the legacy in-process signer from a fixed test key.
func legacyRootSignerForTest(t *testing.T) knirvsigning.RemoteSigner {
	t.Helper()
	priv, err := hex.DecodeString("0101010101010101010101010101010101010101010101010101010101010101")
	if err != nil {
		t.Fatal(err)
	}
	s, err := knirvsigning.NewLocalSigner(priv)
	if err != nil {
		t.Fatalf("legacy signer: %v", err)
	}
	return s
}

// TestRootRegistrySignerFailsClosedWithoutBao: with no OpenBao manager the root
// registry signer must fail closed; there is no legacy-local fallback.
func TestRootRegistrySignerFailsClosedWithoutBao(t *testing.T) {
	owner := legacyRootSignerForTest(t)
	buf := captureRootSignerLog(t)
	app := &ServerApp{}
	got, source, err := app.rootRegistrySigner(context.Background(), owner)
	if err == nil {
		t.Fatal("rootRegistrySigner returned nil with no OpenBao manager; fail closed required")
	}
	if got != nil || source == "legacy-local" {
		t.Fatalf("signer=%v source=%q; neither may be a legacy fallback", got, source)
	}
	if !strings.Contains(err.Error(), "OpenBao manager not configured") {
		t.Fatalf("reason not surfaced: %v", err)
	}
	if !strings.Contains(buf.String(), "fail closed") || strings.Contains(buf.String(), "legacy-local fallback") {
		t.Fatalf("log must say fail closed, not fallback: %q", buf.String())
	}
}

// TestRootRegistrySignerNilApp covers a nil receiver (defensive: launcher paths may
// run before the app is fully wired) and must also fail closed.
func TestRootRegistrySignerNilApp(t *testing.T) {
	owner := legacyRootSignerForTest(t)
	var app *ServerApp
	got, source, err := app.rootRegistrySigner(context.Background(), owner)
	if err == nil || got != nil || source == "legacy-local" {
		t.Fatalf("nil app: err=%v signer=%v source=%q", err, got, source)
	}
}
