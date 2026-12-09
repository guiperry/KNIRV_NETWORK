package launcher

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// GitHub publishes the official Kubo and Xion release archives.  Downloads are
// accepted only when the release API supplies GitHub's SHA-256 asset digest.
const githubReleaseAPI = "https://api.github.com/repos/"

type githubRelease struct {
	TagName string               `json:"tag_name"`
	Assets  []githubReleaseAsset `json:"assets"`
}

type githubReleaseAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
	Digest             string `json:"digest"`
}

var releaseHTTPClient = &http.Client{Timeout: 2 * time.Minute}

// resolveOfficialBinary uses an explicitly configured binary or PATH first. If
// neither is present, it installs the latest official GitHub release beneath
// the app data directory. The installed path is checked before network access,
// so normal restarts never download again.
func resolveOfficialBinary(ctx context.Context, envVar, binary, repository string) (string, error) {
	if configured := strings.TrimSpace(os.Getenv(envVar)); configured != "" {
		return configured, nil
	}
	if resolved, err := execLookPath(binary); err == nil {
		return resolved, nil
	}
	appData, err := getAppDataDir()
	if err != nil {
		return "", err
	}
	installed := filepath.Join(appData, "bin", binary)
	if info, err := os.Stat(installed); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
		return installed, nil
	}
	if err := installOfficialReleaseBinary(ctx, repository, binary, installed); err != nil {
		return "", err
	}
	return installed, nil
}

var execLookPath = func(name string) (string, error) { return exec.LookPath(name) }

func installOfficialReleaseBinary(ctx context.Context, repository, binary, destination string) error {
	apiURL := githubReleaseAPI + repository + "/releases/latest"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	if err != nil {
		return fmt.Errorf("create %s release request: %w", binary, err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := releaseHTTPClient.Do(req)
	if err != nil {
		return fmt.Errorf("fetch latest official %s release: %w", binary, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("fetch latest official %s release: HTTP %d", binary, resp.StatusCode)
	}
	var release githubRelease
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&release); err != nil {
		return fmt.Errorf("decode latest official %s release: %w", binary, err)
	}
	asset, err := selectReleaseAsset(release.Assets, binary)
	if err != nil {
		return fmt.Errorf("latest %s release %q: %w", binary, release.TagName, err)
	}
	want, err := sha256Digest(asset.Digest)
	if err != nil {
		return fmt.Errorf("latest %s release %q: %w", binary, release.TagName, err)
	}

	req, err = http.NewRequestWithContext(ctx, http.MethodGet, asset.BrowserDownloadURL, nil)
	if err != nil {
		return fmt.Errorf("create %s archive request: %w", binary, err)
	}
	resp, err = releaseHTTPClient.Do(req)
	if err != nil {
		return fmt.Errorf("download official %s archive: %w", binary, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download official %s archive: HTTP %d", binary, resp.StatusCode)
	}
	if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
		return fmt.Errorf("create %s install directory: %w", binary, err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(destination), "."+binary+"-*")
	if err != nil {
		return fmt.Errorf("create %s install file: %w", binary, err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	hash := sha256.New()
	archive := io.LimitReader(io.TeeReader(resp.Body, hash), 1<<30)
	if err := extractReleaseBinary(archive, binary, tmp); err != nil {
		tmp.Close()
		return err
	}
	// gzip/tar readers may stop once the binary entry is found. Drain the raw
	// response so the digest covers the complete release asset, not a prefix.
	if _, err := io.Copy(io.Discard, archive); err != nil {
		tmp.Close()
		return fmt.Errorf("read official %s archive: %w", binary, err)
	}
	if err := tmp.Chmod(0o755); err != nil {
		tmp.Close()
		return fmt.Errorf("mark %s executable: %w", binary, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close %s install file: %w", binary, err)
	}
	if got := hash.Sum(nil); !equalBytes(got, want) {
		return fmt.Errorf("official %s archive checksum mismatch", binary)
	}
	if err := os.Rename(tmpName, destination); err != nil {
		return fmt.Errorf("install %s: %w", binary, err)
	}
	log.Printf("Installed official %s release %s at %s", binary, release.TagName, destination)
	return nil
}

func selectReleaseAsset(assets []githubReleaseAsset, binary string) (githubReleaseAsset, error) {
	osName, arch := runtime.GOOS, runtime.GOARCH
	for _, asset := range assets {
		name := strings.ToLower(asset.Name)
		if strings.HasSuffix(name, ".tar.gz") && strings.Contains(name, strings.ToLower(binary)) && strings.Contains(name, osName) && strings.Contains(name, arch) && asset.BrowserDownloadURL != "" {
			return asset, nil
		}
	}
	return githubReleaseAsset{}, fmt.Errorf("no signed %s archive for %s/%s", binary, osName, arch)
}

func sha256Digest(digest string) ([]byte, error) {
	value := strings.TrimPrefix(strings.TrimSpace(digest), "sha256:")
	if len(value) != sha256.Size*2 || !strings.HasPrefix(strings.TrimSpace(digest), "sha256:") {
		return nil, fmt.Errorf("release asset has no SHA-256 digest")
	}
	decoded, err := hex.DecodeString(value)
	if err != nil {
		return nil, fmt.Errorf("release asset has invalid SHA-256 digest")
	}
	return decoded, nil
}

func extractReleaseBinary(archive io.Reader, binary string, out io.Writer) error {
	gz, err := gzip.NewReader(archive)
	if err != nil {
		return fmt.Errorf("open official %s archive: %w", binary, err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("read official %s archive: %w", binary, err)
		}
		if h.Typeflag != tar.TypeReg || filepath.Base(h.Name) != binary {
			continue
		}
		if h.Size < 1 || h.Size > 512<<20 {
			return fmt.Errorf("official %s binary has invalid size", binary)
		}
		if _, err := io.Copy(out, io.LimitReader(tr, h.Size)); err != nil {
			return fmt.Errorf("extract official %s binary: %w", binary, err)
		}
		return nil
	}
	return fmt.Errorf("official archive does not contain %s", binary)
}

func equalBytes(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	var different byte
	for i := range a {
		different |= a[i] ^ b[i]
	}
	return different == 0
}
