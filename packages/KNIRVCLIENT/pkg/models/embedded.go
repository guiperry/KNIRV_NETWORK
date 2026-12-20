package models

import (
	"bytes"
	"compress/gzip"
	"embed"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// The release build (make client-models) writes the gzip-compressed daemon to
// bin/knirvmodels. The pattern matches the .keep placeholder too, so a client
// built without the daemon still compiles; ExtractEmbeddedBinary then reports that
// the daemon is missing.
//
//go:embed all:bin
var embeddedFS embed.FS

const embeddedBinaryPath = "bin/knirvmodels"

// loadEmbeddedBinary returns the embedded gzip daemon, or an error saying how to build it.
func loadEmbeddedBinary() ([]byte, error) {
	data, err := embeddedFS.ReadFile(embeddedBinaryPath)
	if err != nil || len(data) == 0 {
		return nil, fmt.Errorf("KNIRVMODELS is not embedded in this build; run make client-models in KNIRV_NETWORK/packages/KNIRVCLIENT")
	}
	return data, nil
}

func defaultBinaryDir() (string, error) {
	if override := strings.TrimSpace(os.Getenv("KNIRV_MODELS_BINARY_DIR")); override != "" {
		return override, nil
	}
	if appDataDir := strings.TrimSpace(os.Getenv("KNIRV_APP_DATA_DIR")); appDataDir != "" {
		return filepath.Join(appDataDir, "bin"), nil
	}
	if err := os.MkdirAll("/var/lib/knirvserver/bin", 0755); err == nil {
		return "/var/lib/knirvserver/bin", nil
	}
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("failed to resolve home directory: %w", err)
	}
	return filepath.Join(homeDir, ".local", "share", "knirvserver", "bin"), nil
}

func ensureDir(path string) error {
	if err := os.MkdirAll(path, 0755); err != nil {
		return fmt.Errorf("failed to create directory %s: %w", path, err)
	}
	return nil
}

func writeFileAtomically(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := ensureDir(dir); err != nil {
		return err
	}
	tmpFile, err := os.CreateTemp(dir, filepath.Base(path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("failed to create temp file for %s: %w", path, err)
	}
	tmpPath := tmpFile.Name()
	defer func() {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
	}()
	if _, err := tmpFile.Write(data); err != nil {
		return fmt.Errorf("failed to write temp file for %s: %w", path, err)
	}
	if err := tmpFile.Chmod(perm); err != nil {
		return fmt.Errorf("failed to chmod temp file for %s: %w", path, err)
	}
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("failed to close temp file for %s: %w", path, err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("failed to replace %s atomically: %w", path, err)
	}
	return nil
}

// decompressEmbedded decompresses a gzip-compressed embedded binary.
// Returns the raw bytes unchanged if the data is not gzip-compressed.
func decompressEmbedded(data []byte) ([]byte, error) {
	if len(data) < 2 || data[0] != 0x1f || data[1] != 0x8b {
		return data, nil
	}
	r, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("failed to create gzip reader: %w", err)
	}
	defer r.Close()
	decompressed, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("failed to decompress embedded binary: %w", err)
	}
	return decompressed, nil
}

func ExtractEmbeddedBinary(destDir string) (string, error) {
	return ExtractEmbeddedBinaryAs(destDir, "knirvmodels")
}

// ExtractEmbeddedBinaryAs extracts the embedded binary under another file name. The
// model-serving instance uses one so the ASIC-driver manager's `pkill -x knirvmodels`
// of a stale daemon can never kill it.
func ExtractEmbeddedBinaryAs(destDir, name string) (string, error) {
	embeddedBinary, err := loadEmbeddedBinary()
	if err != nil {
		return "", err
	}
	decompressed, err := decompressEmbedded(embeddedBinary)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(destDir) == "" {
		var err error
		destDir, err = defaultBinaryDir()
		if err != nil {
			return "", err
		}
	}
	if err := ensureDir(destDir); err != nil {
		return "", err
	}
	destPath := filepath.Join(destDir, name)
	if err := os.RemoveAll(destPath); err != nil {
		return "", err
	}
	if err := writeFileAtomically(destPath, decompressed, 0755); err != nil {
		return "", err
	}
	return destPath, nil
}
