package transformer

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"knirvmodels/pkg/heart/decision"
)

// The decision service starts with no adapter when the env var is unset,
// and with the named adapter when it is set.

func TestStartupAdapterUnsetStartsWithoutAdapter(t *testing.T) {
	t.Setenv(decisionAdapterEnv, "")
	svc := decision.NewService(t.TempDir())
	loadStartupAdapter(svc)
	if h := svc.AdapterHash(); h != "" {
		t.Fatalf("env unset: adapter hash = %q, want none", h)
	}
}

func TestStartupAdapterLoadsFromPath(t *testing.T) {
	body := []byte(`{"layers":[{"name":"q"}]}`)
	p := filepath.Join(t.TempDir(), "adapter.json")
	if err := os.WriteFile(p, body, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(decisionAdapterEnv, p)
	svc := decision.NewService(t.TempDir())
	loadStartupAdapter(svc)
	sum := sha256.Sum256(body)
	if got, want := svc.AdapterHash(), hex.EncodeToString(sum[:]); got != want {
		t.Fatalf("adapter hash = %q, want %q", got, want)
	}
}

// A bad adapter never keeps the server down: the service starts on the base model.
func TestStartupAdapterBadInputStartsWithoutAdapter(t *testing.T) {
	dir := t.TempDir()
	bad := map[string]string{
		"missing":      filepath.Join(dir, "nope.json"),
		"invalid json": writeAdapterFile(t, dir, "bad.json", `{"layers":`),
		"no layers":    writeAdapterFile(t, dir, "nolayers.json", `{"name":"x"}`),
	}
	for name, p := range bad {
		t.Run(name, func(t *testing.T) {
			t.Setenv(decisionAdapterEnv, p)
			svc := decision.NewService(t.TempDir())
			loadStartupAdapter(svc)
			if h := svc.AdapterHash(); h != "" {
				t.Fatalf("adapter hash = %q, want none after a bad adapter", h)
			}
		})
	}
}

func writeAdapterFile(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}
