// Package knirvbao provides the embedded OpenBao daemon and signing plugin.
// Process management belongs to the launcher, not this package.
package knirvbao

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
)

//go:embed bin/*
var binaries embed.FS

const (
	// SDKCoreVersion and SDKCoreDigest must match KNIRVSDK/go-package/internal/core/stamp.go.
	// The server carries this asset so startup never depends on the SDK release being
	// published before the server distribution is available.
	SDKCoreVersion = "0.2.2"
	SDKCoreDigest  = "593cbc8484cf0e610532caea5eefe40ed06001bfa4bdd74dd240e74377eb779f"
)

//go:embed assets/knirv_core.wasm
var sdkCore []byte

// BaoBinary returns the embedded daemon, or nil if it has not been built.
func BaoBinary() []byte {
	data, _ := binaries.ReadFile("bin/bao")
	return data
}

// PluginBinary returns the embedded signing plugin, or nil if not built.
func PluginBinary() []byte {
	data, _ := binaries.ReadFile("bin/openbao-plugin-secrets-knirv")
	return data
}

// PluginSHA256 is the digest used by OpenBao's declarative plugin catalog.
func PluginSHA256() string {
	data := PluginBinary()
	if len(data) == 0 {
		return ""
	}
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

// InstallSDKCore places the verified SDK core in the cache used by the Go SDK.
// It is intentionally called before key discovery: root.key and boot.key path
// resolution are implemented by that core, so allowing its first load to fall
// through to the release URL makes a freshly built server dependent on an
// already-published SDK artifact.
func InstallSDKCore(appDataDir string) error {
	if appDataDir == "" {
		return fmt.Errorf("SDK core cache: empty application data directory")
	}
	sum := sha256.Sum256(sdkCore)
	if got := hex.EncodeToString(sum[:]); got != SDKCoreDigest {
		return fmt.Errorf("SDK core cache: embedded digest %s does not match pinned digest %s", got, SDKCoreDigest)
	}

	cacheDir := os.Getenv("KNIRV_SDK_DATA_DIR")
	if cacheDir == "" {
		cacheDir = filepath.Join(appDataDir, "sdk")
		if err := os.Setenv("KNIRV_SDK_DATA_DIR", cacheDir); err != nil {
			return fmt.Errorf("SDK core cache: set data directory: %w", err)
		}
	}
	versionDir := filepath.Join(cacheDir, SDKCoreVersion)
	path := filepath.Join(versionDir, "knirv_core.wasm")
	if b, err := os.ReadFile(path); err == nil {
		existing := sha256.Sum256(b)
		if hex.EncodeToString(existing[:]) == SDKCoreDigest {
			return nil
		}
	}
	if err := os.MkdirAll(versionDir, 0o700); err != nil {
		return fmt.Errorf("SDK core cache: create %s: %w", versionDir, err)
	}
	tmp, err := os.CreateTemp(versionDir, ".knirv_core-*.tmp")
	if err != nil {
		return fmt.Errorf("SDK core cache: create temporary file: %w", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return fmt.Errorf("SDK core cache: set permissions: %w", err)
	}
	if _, err := tmp.Write(sdkCore); err != nil {
		tmp.Close()
		return fmt.Errorf("SDK core cache: write: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("SDK core cache: close: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("SDK core cache: install: %w", err)
	}
	return nil
}
