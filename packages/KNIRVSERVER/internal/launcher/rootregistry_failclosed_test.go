package launcher

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"

	"knirv-server/internal/knirvbao"
)

func newBaoBackedAppForTest(t *testing.T, remote knirvsigning.RemoteSigner) *ServerApp {
	t.Helper()
	setBaoAdminTokenForTest(t, "test-token-not-real")
	stubBaoSignerSeam(t, func(context.Context, string, string) (knirvsigning.RemoteSigner, error) {
		return remote, nil
	})
	return &ServerApp{bao: readyBao()}
}

func setRootRegistryStatePathForTest(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "root-registration.json")
	old := rootRegistryStatePathF
	rootRegistryStatePathF = func() string { return path }
	t.Cleanup(func() { rootRegistryStatePathF = old })
	return path
}

func setRootRegistryNonceForTest(t *testing.T) {
	t.Helper()
	old := publisherNoncePathFunc
	publisherNoncePathFunc = func() string { return filepath.Join(t.TempDir(), "nonce") }
	t.Cleanup(func() { publisherNoncePathFunc = old })
}

func setRootRegistryFastBackoffForTest(t *testing.T) {
	t.Helper()
	old := rootRegistryRetryBackoff
	rootRegistryRetryBackoff = time.Millisecond
	t.Cleanup(func() { rootRegistryRetryBackoff = old })
}

func setRootRegistryValidationKeyForTest(t *testing.T, privHex string) {
	t.Helper()
	t.Setenv("KNIRV_VALIDATION_SERVICE_PRIVATE_KEY", privHex)
}

func TestClassifyRegistryErrorInvalidSignerIsPermanent(t *testing.T) {
	if got := classifyRegistryError(&registryRejectionError{StatusCode: 500, Code: "1101"}); got != registryFailurePermanent {
		t.Fatalf("HTTP 500/code 1101 class = %v, want permanent", got)
	}
	if got := classifyRegistryError(&registrySignerError{Reason: "OpenBao manager not configured", Permanent: true}); got != registryFailurePermanent {
		t.Fatalf("missing mandatory signer class = %v, want permanent", got)
	}
	for _, err := range []error{
		&registryRejectionError{StatusCode: 503, Code: "1101"},
		&registryRejectionError{StatusCode: 500},
		&registryRejectionError{StatusCode: 500, Code: "1102"},
		context.DeadlineExceeded,
	} {
		if got := classifyRegistryError(err); got != registryFailureTransient {
			t.Fatalf("error %v class = %v, want transient", err, got)
		}
	}
}

func TestParseRegistryErrorCodeUsesDominantMarker(t *testing.T) {
	cases := map[string]string{
		`{"error":"error code: 1101"}`:                    "1101",
		`{"code": 1101, "message":"invalid signer"}`:      "1101",
		`{"status_code":503,"detail":"error code: 1101"}`: "1101",
		`{"error":"unavailable"}`:                         "",
		"":                                                "",
	}
	for body, want := range cases {
		if got := parseRegistryErrorCode([]byte(body)); got != want {
			t.Errorf("body %q code = %q, want %q", body, got, want)
		}
	}
}

// TestPublishRootRegistryRecordFailsClosedWithoutBao proves no local fallback
// key is used and no registration request leaves the process when Bao is absent.
func TestPublishRootRegistryRecordFailsClosedWithoutBao(t *testing.T) {
	setRootRegistryStatePathForTest(t)
	setRootRegistryNonceForTest(t)
	var hits int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(201)
	}))
	defer ts.Close()
	t.Setenv("KNIRV_REGISTRY_URL", ts.URL)

	_, privHex := newTestRootSigner(t)
	app := &ServerApp{}
	err := app.publishRootRegistryRecord(context.Background(), privHex)
	if err == nil || !strings.Contains(err.Error(), "OpenBao manager not configured") {
		t.Fatalf("err = %v, want a clear fail-closed reason", err)
	}
	if got := atomic.LoadInt32(&hits); got != 0 {
		t.Fatalf("registry received %d requests with no Bao signer, want 0", got)
	}
}

func TestPublishRootRegistryRetriesOnlyRepairedMissingBaoState(t *testing.T) {
	setRootRegistryStatePathForTest(t)
	setRootRegistryNonceForTest(t)
	_, privHex := newTestRootSigner(t)
	if err := recordRootRegistryDegraded("registration failed: signer unavailable: OpenBao manager not configured", 1); err != nil {
		t.Fatal(err)
	}

	// The remote signer must represent the same root identity as root.key.
	owner, err := knirvsigning.NewLocalSigner(mustDecodeRootPrivateKey(t, privHex))
	if err != nil {
		t.Fatal(err)
	}
	remote := &fakeRootSigner{name: "bao", pub: owner.PublicKey()}
	app := newBaoBackedAppForTest(t, remote)

	var hits int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(http.StatusCreated)
	}))
	defer ts.Close()
	t.Setenv("KNIRV_REGISTRY_URL", ts.URL)
	setRootRegistryValidationKeyForTest(t, privHex)
	app.publishRootRegistryWithRetry(context.Background(), privHex)
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Fatalf("registry requests = %d, want 1 after repaired OpenBao state", got)
	}
	if st, err := rootRegistryRegistrationStatus(); err != nil || st != nil {
		t.Fatalf("repaired state was not cleared: state=%+v err=%v", st, err)
	}
}

func mustDecodeRootPrivateKey(t *testing.T, privHex string) []byte {
	t.Helper()
	priv, err := decodeRootPrivateKey(privHex)
	if err != nil {
		t.Fatal(err)
	}
	return priv
}

func TestPublishRootRegistryWithRetryStopsPermanentRejectionAndSurvivesRestart(t *testing.T) {
	path := setRootRegistryStatePathForTest(t)
	setRootRegistryNonceForTest(t)
	setRootRegistryFastBackoffForTest(t)
	buf := captureRootSignerLog(t)

	var hits int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"error code: 1101"}`))
	}))
	defer ts.Close()
	t.Setenv("KNIRV_REGISTRY_URL", ts.URL)

	remote, privHex := newTestRootSigner(t)
	setRootRegistryValidationKeyForTest(t, privHex)
	app := newBaoBackedAppForTest(t, remote)
	app.publishRootRegistryWithRetry(context.Background(), privHex)
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Fatalf("permanent rejection attempts = %d, want 1", got)
	}
	st, err := rootRegistryRegistrationStatus()
	if err != nil || st == nil {
		t.Fatalf("terminal state missing: st=%+v err=%v", st, err)
	}
	if st.State != rootRegistryStateDegraded || st.Reason != rootRegistryDegradedInvalid || st.Attempts != 1 {
		t.Fatalf("terminal state = %+v", st)
	}
	if !strings.Contains(buf.String(), "DEGRADED registration failed: registration failed: invalid signer") {
		t.Fatalf("degraded reason not surfaced, log=%q", buf.String())
	}
	if !strings.Contains(buf.String(), path) {
		t.Fatalf("degraded state path not surfaced, log=%q", buf.String())
	}

	app.publishRootRegistryWithRetry(context.Background(), privHex)
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Fatalf("restart retried the same invalid signer: hits=%d", got)
	}
}

func TestPublishRootRegistryWithRetryBoundsTransientFailures(t *testing.T) {
	setRootRegistryStatePathForTest(t)
	setRootRegistryNonceForTest(t)
	setRootRegistryFastBackoffForTest(t)
	buf := captureRootSignerLog(t)

	var hits int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":"try later"}`))
	}))
	defer ts.Close()
	t.Setenv("KNIRV_REGISTRY_URL", ts.URL)

	remote, privHex := newTestRootSigner(t)
	setRootRegistryValidationKeyForTest(t, privHex)
	app := newBaoBackedAppForTest(t, remote)
	app.publishRootRegistryWithRetry(context.Background(), privHex)
	if got := atomic.LoadInt32(&hits); got != rootRegistryMaxAttempts {
		t.Fatalf("transient attempts = %d, want %d", got, rootRegistryMaxAttempts)
	}
	// Transient exhaustion is not terminal: nothing is persisted, so the next boot retries.
	if st, err := rootRegistryRegistrationStatus(); err != nil || st != nil {
		t.Fatalf("transient exhaustion persisted state: st=%+v err=%v", st, err)
	}
	if !strings.Contains(buf.String(), "not persisted, retried at next boot") {
		t.Fatalf("transient exhaustion not logged as retryable, log=%q", buf.String())
	}
	if strings.Contains(buf.String(), "try later") {
		t.Fatalf("untrusted response body leaked into log=%q", buf.String())
	}
}

// TestRootRegistryTransientBootConditionsAreNotPersisted: OpenBao still starting or
// restarting, a socket/transport error, or a nil remote at boot must not persist
// a terminal state, and the next boot (Bao now Ready) publishes normally.
func TestRootRegistryTransientBootConditionsAreNotPersisted(t *testing.T) {
	cases := map[string]func(t *testing.T) *ServerApp{
		"bao degraded starting": func(t *testing.T) *ServerApp {
			return &ServerApp{bao: &fakeRootBao{status: knirvbao.Status{State: knirvbao.Degraded, Reason: "OpenBao is starting"}, socket: "/nonexistent/bao.sock"}}
		},
		"bao absent": func(t *testing.T) *ServerApp {
			return &ServerApp{bao: &fakeRootBao{status: knirvbao.Status{State: knirvbao.Absent}, socket: "/nonexistent/bao.sock"}}
		},
		"socket refused": func(t *testing.T) *ServerApp {
			setBaoAdminTokenForTest(t, "test-token-not-real")
			stubBaoSignerSeam(t, func(context.Context, string, string) (knirvsigning.RemoteSigner, error) {
				return nil, errors.New("dial unix /run/bao.sock: connection refused")
			})
			return &ServerApp{bao: readyBao()}
		},
	}
	for name, mk := range cases {
		t.Run(name, func(t *testing.T) {
			statePath := setRootRegistryStatePathForTest(t)
			setRootRegistryNonceForTest(t)
			setRootRegistryFastBackoffForTest(t)
			var hits int32
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				atomic.AddInt32(&hits, 1)
				w.WriteHeader(201)
			}))
			defer ts.Close()
			t.Setenv("KNIRV_REGISTRY_URL", ts.URL)
			remote, privHex := newTestRootSigner(t)
			setRootRegistryValidationKeyForTest(t, privHex)

			app := mk(t)
			app.publishRootRegistryWithRetry(context.Background(), privHex)
			if _, err := os.Stat(statePath); !os.IsNotExist(err) {
				t.Fatalf("transient boot condition persisted a state file (stat err=%v)", err)
			}
			if got := atomic.LoadInt32(&hits); got != 0 {
				t.Fatalf("signer not usable but %d registry requests were sent", got)
			}

			// Next boot: OpenBao is Ready and the remote signer shares the root key.
			app = newBaoBackedAppForTest(t, remote)
			app.publishRootRegistryWithRetry(context.Background(), privHex)
			if got := atomic.LoadInt32(&hits); got != 1 {
				t.Fatalf("next boot did not publish: hits=%d, want 1", got)
			}
			if st, err := rootRegistryRegistrationStatus(); err != nil || st != nil {
				t.Fatalf("successful publish left state: st=%+v err=%v", st, err)
			}
		})
	}
}

// TestRootRegistryConfigurationPermanentIsPersisted: a configuration-permanent
// signer condition (OpenBao manager not configured, no launcher token, root-owner
// key mismatch) persists terminal state after one attempt, and the restart stays
// blocked without a request.
func TestRootRegistryConfigurationPermanentIsPersisted(t *testing.T) {
	cases := map[string]func(t *testing.T) *ServerApp{
		"bao not configured": func(t *testing.T) *ServerApp {
			return &ServerApp{}
		},
		"no launcher token": func(t *testing.T) *ServerApp {
			setBaoAdminTokenForTest(t, "")
			return &ServerApp{bao: readyBao()}
		},
		"root-owner key mismatch": func(t *testing.T) *ServerApp {
			setBaoAdminTokenForTest(t, "test-token-not-real")
			other := &fakeRootSigner{name: "bao", pub: []byte("different-root-owner-key")}
			stubBaoSignerSeam(t, func(context.Context, string, string) (knirvsigning.RemoteSigner, error) {
				return other, nil
			})
			return &ServerApp{bao: readyBao()}
		},
	}
	for name, mk := range cases {
		t.Run(name, func(t *testing.T) {
			statePath := setRootRegistryStatePathForTest(t)
			setRootRegistryNonceForTest(t)
			setRootRegistryFastBackoffForTest(t)
			var hits int32
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				atomic.AddInt32(&hits, 1)
				w.WriteHeader(201)
			}))
			defer ts.Close()
			t.Setenv("KNIRV_REGISTRY_URL", ts.URL)
			_, privHex := newTestRootSigner(t)
			setRootRegistryValidationKeyForTest(t, privHex)

			app := mk(t)
			app.publishRootRegistryWithRetry(context.Background(), privHex)
			st, err := rootRegistryRegistrationStatus()
			if err != nil || st == nil || st.State != rootRegistryStateDegraded || st.Attempts != 1 {
				t.Fatalf("configuration-permanent failure not persisted: st=%+v err=%v (path %s)", st, err, statePath)
			}
			app.publishRootRegistryWithRetry(context.Background(), privHex)
			if got := atomic.LoadInt32(&hits); got != 0 {
				t.Fatalf("registry hit %d times for a signer that cannot sign", got)
			}
		})
	}
}

// TestRootRegistryClassifySignerErrors pins the permanent/transient split used by the
// retry loop: only the Permanent flag makes a signer error terminal.
func TestRootRegistryClassifySignerErrors(t *testing.T) {
	if got := classifyRegistryError(&registrySignerError{Reason: "OpenBao state absent: ", Permanent: false}); got != registryFailureTransient {
		t.Fatalf("transient signer error class = %v, want transient", got)
	}
	if got := classifyRegistryError(&registrySignerError{Reason: "no OpenBao token in launcher", Permanent: true}); got != registryFailurePermanent {
		t.Fatalf("configuration signer error class = %v, want permanent", got)
	}
	wrapped := fmt.Errorf("sign root registry record: %w", &registrySignerError{Reason: "x", Permanent: false})
	if got := classifyRegistryError(wrapped); got != registryFailureTransient {
		t.Fatalf("wrapped transient signer error class = %v, want transient", got)
	}
}

// TestRootRegistryStateFailsClosedWithoutAppDataDir (F2): no state or nonce path is
// derived when the app data dir cannot be resolved, so nothing falls back to a
// shared os.TempDir location.
func TestRootRegistryStateFailsClosedWithoutAppDataDir(t *testing.T) {
	failure := errors.New("app data dir unavailable")
	if p := rootRegistryStatePathIn("", failure); p != "" {
		t.Fatalf("state path with no app data dir = %q, want empty", p)
	}
	if p := publisherNoncePathIn("", failure); p != "" {
		t.Fatalf("nonce path with no app data dir = %q, want empty", p)
	}
	if p := rootRegistryStatePathIn(t.TempDir(), nil); filepath.Base(p) != "root_registry_registration.json" {
		t.Fatalf("state path = %q, want root_registry_registration.json in the app data dir", p)
	}

	old := rootRegistryStatePathF
	rootRegistryStatePathF = func() string { return "" }
	t.Cleanup(func() { rootRegistryStatePathF = old })
	if _, err := rootRegistryRegistrationStatus(); err == nil {
		t.Fatal("status with no state path must fail closed")
	}
	if err := recordRootRegistryDegraded(rootRegistryDegradedInvalid, 1); err == nil {
		t.Fatal("persisting state with no state path must fail")
	}
	oldNonce := publisherNoncePathFunc
	publisherNoncePathFunc = func() string { return "" }
	t.Cleanup(func() { publisherNoncePathFunc = oldNonce })
	if _, err := nextPublisherNonce(); err == nil {
		t.Fatal("nonce with no path must fail closed")
	}
}

// TestRootRegistryStateRejectsUnsafeContents (F2): symlink, wrong version and empty
// degraded reason are all refused on read, and a blank reason is refused on write.
func TestRootRegistryStateRejectsUnsafeContents(t *testing.T) {
	dir := t.TempDir()
	path := setRootRegistryStatePathForTest(t)

	target := filepath.Join(dir, "target.json")
	if err := os.WriteFile(target, []byte(`{"version":1,"state":"degraded","reason":"x","attempts":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	// Require the explicit non-regular-file rejection, not just any error: on Linux a
	// symlink's Lstat mode is 0777, so the later 0600 mode check would also refuse it.
	if _, err := rootRegistryRegistrationStatus(); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("symlinked state file not rejected as a non-regular file: %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}

	cases := map[string]string{
		"wrong version":        `{"version":2,"state":"degraded","reason":"x","attempts":1}`,
		"empty reason":         `{"version":1,"state":"degraded","reason":"","attempts":1}`,
		"whitespace reason":    `{"version":1,"state":"degraded","reason":"   ","attempts":1}`,
		"unknown state string": `{"version":1,"state":"ready","reason":"x","attempts":1}`,
	}
	for name, body := range cases {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := rootRegistryRegistrationStatus(); err == nil {
			t.Fatalf("%s: state accepted", name)
		}
	}

	if err := recordRootRegistryDegraded("   ", 1); err == nil {
		t.Fatal("blank degraded reason was persisted")
	}
}

// TestRootRegistryCorruptStateFailsClosedAndIsPreserved (F4): a corrupt state file
// blocks registration with no request, and is neither overwritten nor deleted by the
// launcher; only an explicit reset removes it.
func TestRootRegistryCorruptStateFailsClosedAndIsPreserved(t *testing.T) {
	path := setRootRegistryStatePathForTest(t)
	setRootRegistryNonceForTest(t)
	setRootRegistryFastBackoffForTest(t)
	corrupt := []byte("{not-json")
	if err := os.WriteFile(path, corrupt, 0o600); err != nil {
		t.Fatal(err)
	}
	var hits int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(201)
	}))
	defer ts.Close()
	t.Setenv("KNIRV_REGISTRY_URL", ts.URL)
	remote, privHex := newTestRootSigner(t)
	setRootRegistryValidationKeyForTest(t, privHex)
	app := newBaoBackedAppForTest(t, remote)
	app.publishRootRegistryWithRetry(context.Background(), privHex)
	if got := atomic.LoadInt32(&hits); got != 0 {
		t.Fatalf("corrupt state allowed %d requests", got)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != string(corrupt) {
		t.Fatalf("corrupt state was modified: data=%q err=%v", got, err)
	}
	if err := resetRootRegistryRegistrationState(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("explicit reset did not remove the state: %v", err)
	}
}

// TestParseRegistryErrorCodePrefersJSONCode (F3): a JSON body's "code" field decides,
// so text quoting "error code: 1101" in another field cannot override it.
func TestParseRegistryErrorCodePrefersJSONCode(t *testing.T) {
	cases := map[string]string{
		`{"code":"1102","note":"error code: 1101"}`: "1102",
		`{"code":1102,"detail":"error code: 1101"}`: "1102",
		`{"code":"abc","note":"error code: 1101"}`:  "",
		`{"code":null,"error":"error code: 1101"}`:  "",
		`{"error":"error code: 1101"}`:              "1101",
		"error code: 1101":                          "1101",
	}
	for body, want := range cases {
		if got := parseRegistryErrorCode([]byte(body)); got != want {
			t.Errorf("body %q code = %q, want %q", body, got, want)
		}
	}
}

func TestRootRegistryRegistrationStateIsAtomicPrivateAndResettable(t *testing.T) {
	path := setRootRegistryStatePathForTest(t)
	if st, err := rootRegistryRegistrationStatus(); err != nil || st != nil {
		t.Fatalf("fresh state = %+v err=%v", st, err)
	}
	if err := recordRootRegistryDegraded(rootRegistryDegradedInvalid, 3); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("state mode = %v, want 0600", info.Mode().Perm())
	}
	st, err := rootRegistryRegistrationStatus()
	if err != nil || st == nil || st.Reason != rootRegistryDegradedInvalid {
		t.Fatalf("persisted state = %+v err=%v", st, err)
	}
	if err := resetRootRegistryRegistrationState(); err != nil {
		t.Fatal(err)
	}
	if st, err := rootRegistryRegistrationStatus(); err != nil || st != nil {
		t.Fatalf("state after reset = %+v err=%v", st, err)
	}
}

func TestRootRegistryRegistrationStateFailsClosedOnCorruptOrRelaxedMode(t *testing.T) {
	path := setRootRegistryStatePathForTest(t)
	setRootRegistryNonceForTest(t)
	setRootRegistryFastBackoffForTest(t)

	var hits int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(201)
	}))
	defer ts.Close()
	t.Setenv("KNIRV_REGISTRY_URL", ts.URL)

	if err := os.WriteFile(path, []byte("{not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	remote, privHex := newTestRootSigner(t)
	setRootRegistryValidationKeyForTest(t, privHex)
	app := newBaoBackedAppForTest(t, remote)
	app.publishRootRegistryWithRetry(context.Background(), privHex)
	if got := atomic.LoadInt32(&hits); got != 0 {
		t.Fatalf("corrupt state still allowed %d registration requests", got)
	}

	if err := os.WriteFile(path, []byte(`{"version":1,"state":"degraded","reason":"test","attempts":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := rootRegistryRegistrationStatus(); err == nil {
		t.Fatal("relaxed state file mode was accepted")
	}
}

func TestRunResetRootRegistryRegistrationStateRequiresConfirm(t *testing.T) {
	path := setRootRegistryStatePathForTest(t)
	if err := os.WriteFile(path, []byte("state"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := RunResetRootRegistryRegistrationState(nil); err == nil || !strings.Contains(err.Error(), "--confirm") {
		t.Fatalf("reset without confirmation error = %v, want --confirm refusal", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("reset without confirmation removed state: %v", err)
	}

	if _, err := RunResetRootRegistryRegistrationState([]string{"--confirm", "extra"}); err == nil || !strings.Contains(err.Error(), "positional") {
		t.Fatalf("reset with positional argument error = %v, want positional refusal", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("reset with positional argument removed state: %v", err)
	}

	oldPath := rootRegistryStatePathF
	rootRegistryStatePathF = func() string { return "" }
	_, err := RunResetRootRegistryRegistrationState([]string{"--confirm"})
	rootRegistryStatePathF = oldPath
	if err == nil || !strings.Contains(err.Error(), "no root registry state path") {
		t.Fatalf("reset with empty state path error = %v, want unresolved-path refusal", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("reset with unresolved path removed state: %v", err)
	}

	got, err := RunResetRootRegistryRegistrationState([]string{"--confirm"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(got, "cleared ") || !strings.Contains(got, path) {
		t.Fatalf("reset status = %q, want a cleared line naming %q", got, path)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("confirmed reset did not remove state: %v", err)
	}
}

func TestRunResetRootRegistryRegistrationStateParseErrorKeepsState(t *testing.T) {
	path := setRootRegistryStatePathForTest(t)
	if err := os.WriteFile(path, []byte("state"), 0o600); err != nil {
		t.Fatal(err)
	}
	// An unknown flag after --confirm must fail the parse. If the parse error were
	// ignored, the confirmed reset would still run and remove the state.
	if _, err := RunResetRootRegistryRegistrationState([]string{"--confirm", "-bogus"}); err == nil {
		t.Fatalf("reset with unknown flag after --confirm was accepted")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("reset with unknown flag removed state: %v", err)
	}
}

// TestRunResetWithoutStateSaysNothingToClear: --confirm with no state file is not an
// error and does not claim a clear happened.
func TestRunResetWithoutStateSaysNothingToClear(t *testing.T) {
	path := setRootRegistryStatePathForTest(t)
	got, err := RunResetRootRegistryRegistrationState([]string{"--confirm"})
	if err != nil {
		t.Fatalf("reset with no state file failed: %v", err)
	}
	if !strings.HasPrefix(got, "nothing to clear") || !strings.Contains(got, path) {
		t.Fatalf("reset status = %q, want a nothing-to-clear line naming %q", got, path)
	}
	if err := resetRootRegistryRegistrationState(); err != nil {
		t.Fatalf("explicit reset with no state file failed: %v", err)
	}
}

// TestResetRefusesNonRegularStatePath: a directory or symlink at the state path is
// never removed, by either reset entry point.
func TestResetRefusesNonRegularStatePath(t *testing.T) {
	t.Run("directory", func(t *testing.T) {
		path := setRootRegistryStatePathForTest(t)
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := resetRootRegistryRegistrationState(); err == nil {
			t.Fatal("explicit reset accepted a directory at the state path")
		}
		if _, err := RunResetRootRegistryRegistrationState([]string{"--confirm"}); err == nil {
			t.Fatal("confirmed reset accepted a directory at the state path")
		}
		if info, err := os.Lstat(path); err != nil || !info.IsDir() {
			t.Fatalf("directory at state path was removed or changed: info=%v err=%v", info, err)
		}
	})
	t.Run("symlink", func(t *testing.T) {
		path := setRootRegistryStatePathForTest(t)
		target := filepath.Join(t.TempDir(), "target.json")
		if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, path); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		if _, err := RunResetRootRegistryRegistrationState([]string{"--confirm"}); err == nil {
			t.Fatal("confirmed reset accepted a symlink at the state path")
		}
		if info, err := os.Lstat(path); err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("symlink at state path was removed: info=%v err=%v", info, err)
		}
		if got, err := os.ReadFile(target); err != nil || string(got) != "keep" {
			t.Fatalf("symlink target was touched: data=%q err=%v", got, err)
		}
	})
}

// TestPublishRootRegistryAlreadyTerminalLogsAndDoesNotRegister (G2): a persisted
// terminal state is logged as still failed, and no registration request is sent.
func TestPublishRootRegistryAlreadyTerminalLogsAndDoesNotRegister(t *testing.T) {
	setRootRegistryStatePathForTest(t)
	setRootRegistryNonceForTest(t)
	setRootRegistryFastBackoffForTest(t)
	var hits int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(201)
	}))
	defer ts.Close()
	t.Setenv("KNIRV_REGISTRY_URL", ts.URL)
	if err := recordRootRegistryDegraded(rootRegistryDegradedInvalid, 1); err != nil {
		t.Fatal(err)
	}
	remote, privHex := newTestRootSigner(t)
	setRootRegistryValidationKeyForTest(t, privHex)
	app := newBaoBackedAppForTest(t, remote)
	buf := captureLog(t)
	app.publishRootRegistryWithRetry(context.Background(), privHex)
	if got := atomic.LoadInt32(&hits); got != 0 {
		t.Fatalf("terminal state allowed %d registration requests", got)
	}
	if !strings.Contains(buf.String(), "DEGRADED registration remains failed") {
		t.Fatalf("already-terminal path did not log that registration remains failed; log=%q", buf.String())
	}
}
