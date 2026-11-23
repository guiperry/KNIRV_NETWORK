package knirvbao

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

func TestEmbeddedBinaries(t *testing.T) {
	if len(BaoBinary()) == 0 {
		t.Fatal("OpenBao binary missing; run make knirvbao-build")
	}
	plugin := PluginBinary()
	if len(plugin) == 0 {
		t.Fatal("signing plugin missing; run make knirvbao-build")
	}
	digest := sha256.Sum256(plugin)
	if PluginSHA256() != hex.EncodeToString(digest[:]) {
		t.Fatal("plugin digest differs from embedded bytes")
	}
}

func TestInstallSDKCoreSeedsPinnedCore(t *testing.T) {
	cache := filepath.Join(t.TempDir(), "sdk-cache")
	t.Setenv("KNIRV_SDK_DATA_DIR", cache)
	if err := InstallSDKCore(t.TempDir()); err != nil {
		t.Fatalf("InstallSDKCore: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(cache, SDKCoreVersion, "knirv_core.wasm"))
	if err != nil {
		t.Fatalf("read installed core: %v", err)
	}
	sum := sha256.Sum256(b)
	if got := hex.EncodeToString(sum[:]); got != SDKCoreDigest {
		t.Fatalf("installed digest = %s, want %s", got, SDKCoreDigest)
	}
}
