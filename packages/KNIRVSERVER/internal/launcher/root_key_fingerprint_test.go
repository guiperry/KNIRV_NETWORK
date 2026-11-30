package launcher

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// throwawayRootKeyHex returns a freshly generated, test-only root private key
// (hex). It never reads a real key file.
func throwawayRootKeyHex(t *testing.T) string {
	t.Helper()
	for i := 0; i < 64; i++ {
		buf := make([]byte, 32)
		if _, err := rand.Read(buf); err != nil {
			t.Fatalf("rand: %v", err)
		}
		k := hex.EncodeToString(buf)
		if _, err := rootPublicKeyFromHex(k); err == nil {
			return k
		}
	}
	t.Fatal("could not generate a valid throwaway key")
	return ""
}

func TestPublicKeyFingerprint_IsFirst8HexOfSHA256(t *testing.T) {
	pub := []byte("synthetic-public-key-bytes")
	got, err := publicKeyFingerprint(pub)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	sum := sha256.Sum256(pub)
	want := hex.EncodeToString(sum[:])[:8]
	if got != want {
		t.Fatalf("fingerprint = %q, want %q", got, want)
	}
	if !isRootKeyFingerprint(got) {
		t.Fatalf("fingerprint %q is not 8 lowercase hex", got)
	}
}

func TestPublicKeyFingerprint_EmptyKeyIsError(t *testing.T) {
	if _, err := publicKeyFingerprint(nil); err == nil {
		t.Fatal("expected error for empty public key")
	}
}

func TestLauncherRootKeyFingerprint_DerivesFromPublicKeyOnly(t *testing.T) {
	priv := throwawayRootKeyHex(t)
	fp, err := launcherRootKeyFingerprint(priv)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !isRootKeyFingerprint(fp) {
		t.Fatalf("fingerprint %q is not 8 lowercase hex", fp)
	}
	pub, err := rootPublicKeyFromHex(priv)
	if err != nil {
		t.Fatalf("derive pub: %v", err)
	}
	want, _ := publicKeyFingerprint(pub)
	if fp != want {
		t.Fatalf("fingerprint = %q, want %q", fp, want)
	}
}

func TestLauncherRootKeyFingerprint_UnlockedAndInvalid(t *testing.T) {
	if _, err := launcherRootKeyFingerprint(""); err == nil {
		t.Fatal("expected error when root.key is not unlocked")
	}
	if _, err := launcherRootKeyFingerprint("zz-not-hex"); err == nil {
		t.Fatal("expected error for invalid key")
	}
}

func TestCompareRootKeyFingerprints(t *testing.T) {
	cases := []struct {
		name     string
		launcher string
		oracle   string
		want     rootKeyFingerprintStatus
		reason   string
	}{
		{"match", "0a1b2c3d", "0a1b2c3d", rootKeyFingerprintOK, "root operator keys match"},
		{"mismatch", "0a1b2c3d", "ffffffff", rootKeyFingerprintDegraded, "MISMATCH: KNIRVORACLE trusts a different root operator key than root.key"},
		{"oracle unknown", "0a1b2c3d", "", rootKeyFingerprintDegraded, "oracle fingerprint unavailable"},
		{"launcher unknown", "", "0a1b2c3d", rootKeyFingerprintDegraded, "launcher fingerprint unavailable"},
		{"both unknown", "", "", rootKeyFingerprintDegraded, "launcher fingerprint unavailable"},
		{"oracle uppercase is malformed", "0a1b2c3d", "0A1B2C3D", rootKeyFingerprintDegraded, "oracle fingerprint unavailable"},
		{"oracle wrong length", "0a1b2c3d", "0a1b2c", rootKeyFingerprintDegraded, "oracle fingerprint unavailable"},
		{"oracle non-hex", "0a1b2c3d", "0a1b2c3z", rootKeyFingerprintDegraded, "oracle fingerprint unavailable"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, reason := compareRootKeyFingerprints(tc.launcher, tc.oracle)
			if got != tc.want {
				t.Fatalf("status = %s, want %s (reason %q)", got, tc.want, reason)
			}
			if reason != tc.reason {
				t.Fatalf("reason = %q, want %q", reason, tc.reason)
			}
			if got == rootKeyFingerprintOK && reason == "" {
				t.Fatal("OK must carry a reason")
			}
		})
	}
}

func TestFetchOracleRootKeyFingerprint(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		body    string
		want    string
		wantErr bool
	}{
		{"present", http.StatusOK, `{"status":"healthy","root_key_fingerprint":"0a1b2c3d"}`, "0a1b2c3d", false},
		{"absent field is unknown not error", http.StatusOK, `{"status":"healthy"}`, "", false},
		{"non-200", http.StatusServiceUnavailable, `{}`, "", true},
		{"invalid json", http.StatusOK, `not-json`, "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/oracle/v3/health" {
					http.NotFound(w, r)
					return
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			got, err := fetchOracleRootKeyFingerprint(context.Background(), srv.URL)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if got != tc.want {
				t.Fatalf("fingerprint = %q, want %q", got, tc.want)
			}
		})
	}
}

// fpCaptureLog swaps the standard logger output for the duration of fn.
func fpCaptureLog(t *testing.T, fn func()) string {
	t.Helper()
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(prev)
	fn()
	return buf.String()
}

func TestCheckRootKeyFingerprint_MatchLogsOKWithoutKeyMaterial(t *testing.T) {
	priv := throwawayRootKeyHex(t)
	fp, err := launcherRootKeyFingerprint(priv)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":"healthy","root_key_fingerprint":"` + fp + `"}`))
	}))
	defer srv.Close()

	out := fpCaptureLog(t, func() {
		checkRootKeyFingerprintWhenReady(context.Background(), srv.URL, priv)
	})
	if !strings.Contains(out, "OK launcher="+fp+" oracle="+fp) {
		t.Fatalf("expected OK line with fingerprints, got %q", out)
	}
	if strings.Contains(out, priv) {
		t.Fatal("log must not contain private key material")
	}
}

func TestCheckRootKeyFingerprint_MismatchIsDegraded(t *testing.T) {
	priv := throwawayRootKeyHex(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":"healthy","root_key_fingerprint":"00000000"}`))
	}))
	defer srv.Close()

	out := fpCaptureLog(t, func() {
		checkRootKeyFingerprintWhenReady(context.Background(), srv.URL, priv)
	})
	if !strings.Contains(out, "DEGRADED") || !strings.Contains(out, "MISMATCH") {
		t.Fatalf("expected DEGRADED mismatch line, got %q", out)
	}
	if strings.Contains(out, " OK ") {
		t.Fatalf("mismatch must never log OK: %q", out)
	}
}

func TestCheckRootKeyFingerprint_OracleFieldAbsentIsDegradedNotOK(t *testing.T) {
	priv := throwawayRootKeyHex(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":"healthy"}`))
	}))
	defer srv.Close()

	out := fpCaptureLog(t, func() {
		checkRootKeyFingerprintWhenReady(context.Background(), srv.URL, priv)
	})
	if !strings.Contains(out, "DEGRADED") || !strings.Contains(out, "oracle fingerprint unavailable") {
		t.Fatalf("expected DEGRADED unavailable line, got %q", out)
	}
	if strings.Contains(out, "OK launcher") {
		t.Fatalf("unknown oracle fingerprint must not log OK: %q", out)
	}
}

func TestCheckRootKeyFingerprint_NotUnlockedSkipsOracle(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	out := fpCaptureLog(t, func() {
		checkRootKeyFingerprintWhenReady(context.Background(), srv.URL, "")
	})
	if !strings.Contains(out, "DEGRADED") || !strings.Contains(out, "root.key is not unlocked") {
		t.Fatalf("expected DEGRADED not-unlocked line, got %q", out)
	}
	if n := atomic.LoadInt32(&hits); n != 0 {
		t.Fatalf("oracle contacted %d times with no unlocked key; want 0", n)
	}
}

func TestDisplayRootKeyFingerprint(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"valid passes through", "0a1b2c3d", "0a1b2c3d"},
		{"absent is unknown", "", "unknown"},
		{"uppercase is unknown", "0A1B2C3D", "unknown"},
		{"nine hex chars is unknown", "0a1b2c3d0", "unknown"},
		{"hostile multi-line value is unknown", "0a1b2c3d\n[KEY] FORGED", "unknown"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := displayRootKeyFingerprint(tc.in); got != tc.want {
				t.Fatalf("displayRootKeyFingerprint(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestCheckRootKeyFingerprint_AbsentOracleLogsUnknownNotEmpty(t *testing.T) {
	priv := throwawayRootKeyHex(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":"healthy"}`))
	}))
	defer srv.Close()

	out := fpCaptureLog(t, func() {
		checkRootKeyFingerprintWhenReady(context.Background(), srv.URL, priv)
	})
	if !strings.Contains(out, " oracle=unknown (") {
		t.Fatalf("absent oracle fingerprint must log oracle=unknown, got %q", out)
	}
	if strings.Contains(out, "oracle= ") || strings.Contains(out, "oracle=(") {
		t.Fatalf("absent oracle fingerprint must not log an empty value, got %q", out)
	}
}

func TestCheckRootKeyFingerprint_HostileOracleValueStaysOutOfLog(t *testing.T) {
	priv := throwawayRootKeyHex(t)
	// The JSON string carries a newline and a forged status line. It must not reach the log.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":"healthy","root_key_fingerprint":"zz\nFORGED [KEY] root key fingerprint check: OK launcher=x oracle=y"}`))
	}))
	defer srv.Close()

	out := fpCaptureLog(t, func() {
		checkRootKeyFingerprintWhenReady(context.Background(), srv.URL, priv)
	})
	if n := strings.Count(out, "\n"); n != 1 {
		t.Fatalf("log must be exactly one line, got %d newlines: %q", n, out)
	}
	if strings.Contains(out, "FORGED") || strings.Contains(out, "OK launcher=x") {
		t.Fatalf("hostile oracle value reached the log: %q", out)
	}
	if !strings.Contains(out, "DEGRADED") || !strings.Contains(out, "oracle=unknown (") {
		t.Fatalf("expected DEGRADED with oracle=unknown, got %q", out)
	}
}
