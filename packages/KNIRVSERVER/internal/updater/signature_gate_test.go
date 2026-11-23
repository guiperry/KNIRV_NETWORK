package updater

import (
	"crypto/ed25519"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// gateTestKey returns a deterministic keypair so the test needs no randomness.
func gateTestKey(seedByte byte) (ed25519.PublicKey, ed25519.PrivateKey) {
	seed := make([]byte, ed25519.SeedSize)
	for i := range seed {
		seed[i] = seedByte
	}
	priv := ed25519.NewKeyFromSeed(seed)
	return priv.Public().(ed25519.PublicKey), priv
}

// gateWriteArtifact writes content to a temp file and returns its path.
func gateWriteArtifact(t *testing.T, content []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "knirv-server.new")
	if err := os.WriteFile(path, content, 0600); err != nil {
		t.Fatalf("write artifact: %v", err)
	}
	return path
}

// gateSignHex signs the SHA-256 digest of content the same way a release does.
func gateSignHex(t *testing.T, priv ed25519.PrivateKey, content []byte) string {
	t.Helper()
	path := gateWriteArtifact(t, content)
	digest, err := gateFileSHA256(path)
	if err != nil {
		t.Fatalf("digest: %v", err)
	}
	return hex.EncodeToString(ed25519.Sign(priv, digest))
}

func TestGateParseSigningKey(t *testing.T) {
	pub, _ := gateTestKey(1)
	good := hex.EncodeToString(pub)

	cases := map[string]string{
		"empty":      "",
		"whitespace": "   \n",
		"not hex":    strings.Repeat("zz", 32),
		"short":      good[:62],
		"long":       good + "00",
	}
	for name, in := range cases {
		if _, err := gateParseSigningKey(in); !errors.Is(err, errNoTrustedSigner) {
			t.Errorf("%s: want errNoTrustedSigner, got %v", name, err)
		}
	}

	got, err := gateParseSigningKey("  " + good + "\n")
	if err != nil {
		t.Fatalf("valid key rejected: %v", err)
	}
	if hex.EncodeToString(got) != good {
		t.Errorf("parsed key mismatch")
	}
}

func TestGateVerifyFileSignatureAcceptsValid(t *testing.T) {
	pub, priv := gateTestKey(1)
	content := []byte("binary-v2")
	path := gateWriteArtifact(t, content)
	sig := gateSignHex(t, priv, content)
	if err := gateVerifyFileSignature(path, sig, pub); err != nil {
		t.Fatalf("valid signature refused: %v", err)
	}
	// trailing newline from a release asset must not matter
	if err := gateVerifyFileSignature(path, sig+"\n", pub); err != nil {
		t.Fatalf("valid signature with trailing newline refused: %v", err)
	}
}

func TestGateVerifyFileSignatureRefuses(t *testing.T) {
	pub, priv := gateTestKey(1)
	otherPub, otherPriv := gateTestKey(2)
	content := []byte("binary-v2")
	path := gateWriteArtifact(t, content)
	goodSig := gateSignHex(t, priv, content)

	// tampered signature: flip the first hex nibble
	flipped := []byte(goodSig)
	if flipped[0] == 'a' {
		flipped[0] = 'b'
	} else {
		flipped[0] = 'a'
	}

	tampered := gateWriteArtifact(t, []byte("binary-evil"))

	cases := []struct {
		name string
		path string
		sig  string
		pub  ed25519.PublicKey
		want error
	}{
		{"no signature", path, "", pub, errSignatureMissing},
		{"whitespace only signature", path, " \n", pub, errSignatureMissing},
		{"malformed hex", path, "not-hex", pub, errBadSignature},
		{"wrong length", path, goodSig[:100], pub, errBadSignature},
		{"flipped byte", path, string(flipped), pub, errBadSignature},
		{"unknown signer", path, gateSignHex(t, otherPriv, content), pub, errBadSignature},
		{"signed by other key pinned", path, goodSig, otherPub, errBadSignature},
		{"artifact changed after signing", tampered, goodSig, pub, errBadSignature},
		{"no trusted key", path, goodSig, nil, errNoTrustedSigner},
		{"short trusted key", path, goodSig, pub[:10], errNoTrustedSigner},
	}
	for _, c := range cases {
		err := gateVerifyFileSignature(c.path, c.sig, c.pub)
		if !errors.Is(err, c.want) {
			t.Errorf("%s: want %v, got %v", c.name, c.want, err)
		}
	}
}

func TestGateVerifyFileSignatureMissingFile(t *testing.T) {
	pub, priv := gateTestKey(1)
	sig := gateSignHex(t, priv, []byte("x"))
	if err := gateVerifyFileSignature(filepath.Join(t.TempDir(), "absent"), sig, pub); err == nil {
		t.Fatal("missing artifact accepted")
	}
}

func TestGateRequireSuccess(t *testing.T) {
	for _, code := range []int{200, 201, 204, 299} {
		if err := gateRequireSuccess(code, "u"); err != nil {
			t.Errorf("code %d: want nil, got %v", code, err)
		}
	}
	for _, code := range []int{0, 100, 199, 300, 302, 400, 404, 500, 503} {
		if err := gateRequireSuccess(code, "u"); !errors.Is(err, errHTTPStatus) {
			t.Errorf("code %d: want errHTTPStatus, got %v", code, err)
		}
	}
}

func TestGateFetchSignatureStatus(t *testing.T) {
	pub, priv := gateTestKey(1)
	content := []byte("binary")
	sig := gateSignHex(t, priv, content)
	_ = pub

	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(sig + "\n"))
	}))
	defer ok.Close()
	notFound := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, sig, http.StatusNotFound)
	}))
	defer notFound.Close()
	huge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("a", gateMaxSignatureBytes+1)))
	}))
	defer huge.Close()

	got, err := gateFetchSignature(ok.Client(), ok.URL)
	if err != nil || got != sig {
		t.Fatalf("200 signature: got %q err %v", got, err)
	}
	if _, err := gateFetchSignature(notFound.Client(), notFound.URL); !errors.Is(err, errHTTPStatus) {
		t.Errorf("404 signature: want errHTTPStatus, got %v", err)
	}
	if _, err := gateFetchSignature(huge.Client(), huge.URL); err == nil {
		t.Errorf("oversized signature accepted")
	}
}

func TestDownloadRefusesNon2xxWithoutTouchingDest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "<html>not found</html>", http.StatusNotFound)
	}))
	defer srv.Close()

	dest := filepath.Join(t.TempDir(), "knirv-server.new")
	if err := os.WriteFile(dest, []byte("previous"), 0600); err != nil {
		t.Fatal(err)
	}
	u := New(Config{Enabled: true})
	err := u.download(srv.URL, dest)
	if !errors.Is(err, errHTTPStatus) {
		t.Fatalf("want errHTTPStatus, got %v", err)
	}
	b, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "previous" {
		t.Errorf("dest was truncated or overwritten by a refused response: %q", b)
	}
}

func TestGateTryAcquireSingleFlight(t *testing.T) {
	var mu sync.Mutex
	release, err := gateTryAcquire(&mu)
	if err != nil {
		t.Fatalf("first acquire: %v", err)
	}
	if _, err := gateTryAcquire(&mu); !errors.Is(err, ErrUpdateInProgress) {
		t.Fatalf("second acquire: want ErrUpdateInProgress, got %v", err)
	}
	release()
	release2, err := gateTryAcquire(&mu)
	if err != nil {
		t.Fatalf("acquire after release: %v", err)
	}
	release2()
}

func TestCheckAndApplyRefusesWithoutSigningKey(t *testing.T) {
	u := New(Config{Enabled: true, GitHubRepo: "owner/repo", BinaryPath: filepath.Join(t.TempDir(), "bin")})
	// Called twice: the first refusal must release the single-flight lock,
	// so the second call reports the same refusal and not ErrUpdateInProgress.
	for i := 0; i < 2; i++ {
		err := u.checkAndApply()
		if !errors.Is(err, errNoTrustedSigner) {
			t.Fatalf("call %d: want errNoTrustedSigner before any network call, got %v", i+1, err)
		}
	}
}

func TestCheckAndApplyBusyWhileLocked(t *testing.T) {
	pub, _ := gateTestKey(1)
	u := New(Config{
		Enabled:          true,
		GitHubRepo:       "owner/repo",
		BinaryPath:       filepath.Join(t.TempDir(), "bin"),
		SigningPublicKey: hex.EncodeToString(pub),
	})
	u.applyMu.Lock()
	defer u.applyMu.Unlock()
	if err := u.checkAndApply(); !errors.Is(err, ErrUpdateInProgress) {
		t.Fatalf("want ErrUpdateInProgress while another apply holds the lock, got %v", err)
	}
}
