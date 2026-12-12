package launcher

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeRecoveryRootToken is a FAKE OpenBao root token for tests. It matches nothing real and
// never leaves the test process.
const fakeRecoveryRootToken = "fake-root-token-launcher-fixture-not-real"

// useFakeRecoveryEnv gives startOpenBao the file it reads after OpenBao starts when no
// KNIRV_BAO_TOKEN was captured: a 0600 <KNIRV_CONFIG_DIR>/openbao.env holding a FAKE
// OPENBAO_ROOT_TOKEN. The caller must already have pointed KNIRV_CONFIG_DIR at a t.TempDir();
// the host's real openbao.env is never read, written or named. The captured admin token is
// cleared so the recovery-env path runs, and restored afterwards (LoadRecoveryToken assigns
// the package-level value, so without the restore the fake token would leak into later tests).
func useFakeRecoveryEnv(t *testing.T) {
	t.Helper()
	dir := strings.TrimSpace(os.Getenv("KNIRV_CONFIG_DIR"))
	if dir == "" {
		t.Fatal("useFakeRecoveryEnv: KNIRV_CONFIG_DIR must point at a t.TempDir() first")
	}
	setBaoAdminTokenForTest(t, "")
	writeRecoveryEnv(t, dir, 0600)
}

func writeRecoveryEnv(t *testing.T, dir string, perm os.FileMode) {
	t.Helper()
	path := filepath.Join(dir, "openbao.env")
	if err := os.WriteFile(path, []byte("OPENBAO_ROOT_TOKEN="+fakeRecoveryRootToken+"\n"), perm); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, perm); err != nil { // WriteFile is subject to the umask
		t.Fatal(err)
	}
}

// TestStartOpenBaoRecoveryEnvContract pins the documented behaviour the two fixtures rely on:
// with no captured KNIRV_BAO_TOKEN, startOpenBao needs a private regular openbao.env in the
// config dir, and refuses a missing or group/world-readable one; a captured token needs no file.
func TestStartOpenBaoRecoveryEnvContract(t *testing.T) {
	cases := []struct {
		name    string
		setup   func(t *testing.T, dir string)
		wantErr string // "" = success
	}{
		{"private 0600 file loads", func(t *testing.T, dir string) { writeRecoveryEnv(t, dir, 0600) }, ""},
		{"file absent", func(t *testing.T, dir string) {}, "recovery env not found"},
		{"file 0644 refused", func(t *testing.T, dir string) { writeRecoveryEnv(t, dir, 0644) }, "not a private regular file"},
		{"captured token needs no file", func(t *testing.T, dir string) { setBaoAdminTokenForTest(t, "fake-captured-token-not-real") }, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("KNIRV_CONFIG_DIR", dir)
			t.Setenv("KNIRV_APP_DATA_DIR", t.TempDir())
			t.Setenv(secretsBackendEnv, "auto")
			setBaoAdminTokenForTest(t, "")
			tc.setup(t, dir)
			app := &ServerApp{
				config: &Config{Secrets: SecretsConfig{OpenBao: OpenBaoConfig{Enabled: true}}},
				bao:    &fakeBaoManager{},
			}
			err := app.startOpenBao(context.Background())
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("startOpenBao returned %v, want nil", err)
			case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
				t.Fatalf("startOpenBao error = %v, want it to contain %q", err, tc.wantErr)
			}
			if err != nil && !strings.Contains(err.Error(), "load OpenBao launcher token") {
				t.Fatalf("error lost its context: %v", err)
			}
			if err != nil && strings.Contains(err.Error(), fakeRecoveryRootToken) {
				t.Fatalf("error leaked the token value: %v", err)
			}
		})
	}
}
