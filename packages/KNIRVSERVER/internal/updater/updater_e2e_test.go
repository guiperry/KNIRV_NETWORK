package updater

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// End-to-end tests for checkAndApply. A fake GitHub server (httptest) serves the
// release listing, the binary, the .sha256 and the .sig. newTestUpdater routes
// every request, including the hardcoded api.github.com and github.com URLs, to
// that server, so nothing reaches the network. Keys are generated at test time.
//
// Safety: a fully successful run ends in syscall.Exec, which would replace the
// test process. The tests that need every gate to pass use a directory at
// BinaryPath and at BinaryPath+".prev". The rename steps then fail, and the run
// stops with "rename new binary" before any exec.

const (
	e2eDownloadPath = "/owner/repo/releases/download/v2.0.0/"
	e2eAssetBase    = "https://github.com" + e2eDownloadPath
)

// e2eRelease describes the fake release. An empty sig or checksum omits that asset.
type e2eRelease struct {
	binary         []byte
	sig            string // hex signature; empty omits the .sig asset
	checksum       string // hex sha256; empty omits the .sha256 asset
	checksumStatus int    // HTTP status for the .sha256 asset; 0 means 200
}

type e2eFixture struct {
	srv        *httptest.Server
	binaryHits atomic.Int32
}

func e2eKeypair(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	return pub, priv
}

// e2eSign signs the SHA-256 digest of content, as a release job would.
func e2eSign(priv ed25519.PrivateKey, content []byte) string {
	digest := sha256.Sum256(content)
	return hex.EncodeToString(ed25519.Sign(priv, digest[:]))
}

func e2eSHA256Hex(content []byte) string {
	digest := sha256.Sum256(content)
	return hex.EncodeToString(digest[:])
}

func newE2EFixture(t *testing.T, rel e2eRelease) *e2eFixture {
	t.Helper()
	fx := &e2eFixture{}
	fx.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/owner/repo/releases/latest":
			assets := []githubAsset{{Name: "knirv-server", BrowserDownloadURL: e2eAssetBase + "knirv-server"}}
			if rel.checksum != "" {
				assets = append(assets, githubAsset{Name: "knirv-server.sha256", BrowserDownloadURL: e2eAssetBase + "knirv-server.sha256"})
			}
			if rel.sig != "" {
				assets = append(assets, githubAsset{Name: "knirv-server.sig", BrowserDownloadURL: e2eAssetBase + "knirv-server.sig"})
			}
			_ = json.NewEncoder(w).Encode(githubRelease{TagName: "v2.0.0", Assets: assets})
		case e2eDownloadPath + "knirv-server":
			fx.binaryHits.Add(1)
			_, _ = w.Write(rel.binary)
		case e2eDownloadPath + "knirv-server.sha256":
			if rel.checksumStatus != 0 {
				w.WriteHeader(rel.checksumStatus)
			}
			_, _ = w.Write([]byte(rel.checksum + "  knirv-server\n"))
		case e2eDownloadPath + "knirv-server.sig":
			_, _ = w.Write([]byte(rel.sig + "\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(fx.srv.Close)
	return fx
}

// e2eInstallFile puts an installed binary at a regular-file BinaryPath.
func e2eInstallFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "knirv-server")
	if err := os.WriteFile(path, []byte(content), 0755); err != nil {
		t.Fatalf("write installed binary: %v", err)
	}
	return path
}

// e2eInstallDirs makes BinaryPath and BinaryPath+".prev" non-empty directories,
// so every rename in checkAndApply fails and nothing is exec'd.
func e2eInstallDirs(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "knirv-server")
	for _, d := range []string{bin, bin + ".prev"} {
		if err := os.Mkdir(d, 0755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
		if err := os.WriteFile(filepath.Join(d, "keep"), []byte("keep"), 0644); err != nil {
			t.Fatalf("write keep in %s: %v", d, err)
		}
	}
	return bin
}

func e2eUpdater(fx *e2eFixture, binaryPath string, pub ed25519.PublicKey) *Updater {
	u := newTestUpdater(fx.srv.URL, "v1.0.0")
	u.cfg.BinaryPath = binaryPath
	if pub != nil {
		u.cfg.SigningPublicKey = hex.EncodeToString(pub)
	}
	return u
}

func e2eAssertFile(t *testing.T, path, want string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if string(b) != want {
		t.Fatalf("%s = %q, want %q", path, b, want)
	}
}

func e2eAssertAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("%s should not exist (stat err %v)", path, err)
	}
}

// TestCheckAndApplyE2E_BadSignatureRefusesDownload: the served bytes differ from
// the bytes the trusted key signed. The gate must refuse, and the installed
// binary, the .new file and the .prev file must not change.
func TestCheckAndApplyE2E_BadSignatureRefusesDownload(t *testing.T) {
	pub, priv := e2eKeypair(t)
	signed := []byte("knirv-server v2 (signed)")
	served := []byte("knirv-server v2 (tampered)")
	fx := newE2EFixture(t, e2eRelease{
		binary:   served,
		sig:      e2eSign(priv, signed),
		checksum: e2eSHA256Hex(served),
	})
	bin := e2eInstallFile(t, "knirv-server v1")

	err := e2eUpdater(fx, bin, pub).checkAndApply()
	if !errors.Is(err, errBadSignature) {
		t.Fatalf("want errBadSignature, got %v", err)
	}
	if n := fx.binaryHits.Load(); n != 1 {
		t.Fatalf("binary downloads = %d, want 1 (the gate runs after the download)", n)
	}
	e2eAssertFile(t, bin, "knirv-server v1")
	e2eAssertAbsent(t, bin+".new")
	e2eAssertAbsent(t, bin+".prev")
}

// TestCheckAndApplyE2E_VerifiesDownloadedNotInstalled: the release carries a
// valid signature over the INSTALLED v1 bytes, while the served v2 file is
// unsigned. The gate must verify the downloaded file, so it must refuse. The
// checksum is wrong, so a run that skips the gate still stops before the rename.
func TestCheckAndApplyE2E_VerifiesDownloadedNotInstalled(t *testing.T) {
	pub, priv := e2eKeypair(t)
	installed := "knirv-server v1"
	served := []byte("knirv-server v2 (unsigned)")
	fx := newE2EFixture(t, e2eRelease{
		binary:   served,
		sig:      e2eSign(priv, []byte(installed)),
		checksum: e2eSHA256Hex([]byte("other bytes")),
	})
	bin := e2eInstallFile(t, installed)

	err := e2eUpdater(fx, bin, pub).checkAndApply()
	if !errors.Is(err, errBadSignature) {
		t.Fatalf("want errBadSignature for the downloaded file, got %v", err)
	}
	e2eAssertFile(t, bin, installed)
	e2eAssertAbsent(t, bin+".prev")
}

// TestCheckAndApplyE2E_AllGatesPassThenRenameRuns: a valid signature and a valid
// checksum. Every gate passes, and the run stops only at the rename step, which
// the directory layout makes fail. The error proves the gates passed.
func TestCheckAndApplyE2E_AllGatesPassThenRenameRuns(t *testing.T) {
	pub, priv := e2eKeypair(t)
	binary := []byte("knirv-server v2")
	fx := newE2EFixture(t, e2eRelease{
		binary:   binary,
		sig:      e2eSign(priv, binary),
		checksum: e2eSHA256Hex(binary),
	})
	bin := e2eInstallDirs(t)

	err := e2eUpdater(fx, bin, pub).checkAndApply()
	if err == nil || !strings.Contains(err.Error(), "rename new binary") {
		t.Fatalf("want rename failure after all gates pass, got %v", err)
	}
	e2eAssertFile(t, filepath.Join(bin, "keep"), "keep")
	e2eAssertFile(t, filepath.Join(bin+".prev", "keep"), "keep")
}

// TestCheckAndApplyE2E_ChecksumHTTPStatusRefused: the .sha256 asset answers 404,
// but its body holds the correct digest. Only the status check can refuse it.
func TestCheckAndApplyE2E_ChecksumHTTPStatusRefused(t *testing.T) {
	pub, priv := e2eKeypair(t)
	binary := []byte("knirv-server v2")
	fx := newE2EFixture(t, e2eRelease{
		binary:         binary,
		sig:            e2eSign(priv, binary),
		checksum:       e2eSHA256Hex(binary),
		checksumStatus: http.StatusNotFound,
	})
	bin := e2eInstallDirs(t)

	err := e2eUpdater(fx, bin, pub).checkAndApply()
	if !errors.Is(err, errHTTPStatus) || !strings.Contains(err.Error(), "fetch checksum") {
		t.Fatalf("want fetch checksum refused with errHTTPStatus, got %v", err)
	}
	e2eAssertFile(t, filepath.Join(bin, "keep"), "keep")
}

// TestCheckAndApplyE2E_MissingSignatureAssetRefused: the release has no .sig
// asset. The updater must refuse with errSignatureMissing before any download.
func TestCheckAndApplyE2E_MissingSignatureAssetRefused(t *testing.T) {
	pub, _ := e2eKeypair(t)
	binary := []byte("knirv-server v2")
	fx := newE2EFixture(t, e2eRelease{
		binary:   binary,
		checksum: e2eSHA256Hex(binary),
	})
	bin := e2eInstallFile(t, "knirv-server v1")

	err := e2eUpdater(fx, bin, pub).checkAndApply()
	if !errors.Is(err, errSignatureMissing) {
		t.Fatalf("want errSignatureMissing, got %v", err)
	}
	if n := fx.binaryHits.Load(); n != 0 {
		t.Fatalf("binary downloaded for a release with no signature: %d hits", n)
	}
	e2eAssertFile(t, bin, "knirv-server v1")
}

// TestCheckAndApplyE2E_LockReleasedAfterRefusal: after a gate refusal the
// single-flight lock must be free. A leaked lock would turn the second call
// into ErrUpdateInProgress.
func TestCheckAndApplyE2E_LockReleasedAfterRefusal(t *testing.T) {
	pub, priv := e2eKeypair(t)
	signed := []byte("knirv-server v2 (signed)")
	served := []byte("knirv-server v2 (tampered)")
	fx := newE2EFixture(t, e2eRelease{
		binary:   served,
		sig:      e2eSign(priv, signed),
		checksum: e2eSHA256Hex(served),
	})
	bin := e2eInstallFile(t, "knirv-server v1")
	u := e2eUpdater(fx, bin, pub)

	for i := 1; i <= 2; i++ {
		err := u.checkAndApply()
		if !errors.Is(err, errBadSignature) {
			t.Fatalf("call %d: want errBadSignature, got %v (ErrUpdateInProgress means the lock leaked)", i, err)
		}
	}
}

// TestCheckAndApplyE2E_ChecksumMismatchRefused: the signature is valid for the
// served bytes, but the published .sha256 names other bytes. Only the checksum
// gate can refuse this. The binary is a directory (see e2eInstallDirs), so a
// run that skipped the checksum gate would fail at the rename, not at exec.
func TestCheckAndApplyE2E_ChecksumMismatchRefused(t *testing.T) {
	pub, priv := e2eKeypair(t)
	binary := []byte("knirv-server v2")
	fx := newE2EFixture(t, e2eRelease{
		binary:   binary,
		sig:      e2eSign(priv, binary),
		checksum: e2eSHA256Hex([]byte("other")),
	})
	bin := e2eInstallDirs(t)

	err := e2eUpdater(fx, bin, pub).checkAndApply()
	if err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("want checksum mismatch refusal, got %v", err)
	}
	if n := fx.binaryHits.Load(); n != 1 {
		t.Fatalf("binary downloads = %d, want 1 (the checksum gate runs after the download)", n)
	}
	e2eAssertFile(t, filepath.Join(bin, "keep"), "keep")
	e2eAssertFile(t, filepath.Join(bin+".prev", "keep"), "keep")
	e2eAssertAbsent(t, bin+".new")
}
