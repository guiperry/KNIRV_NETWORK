package server

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/tunnel"
)

// T-822 (T-222 E4-H1) tests: the optional gate config file is read strictly and
// a named-but-unusable file is a startup error (author t2f, tests t2j).

// Unset or blank path: no gate configuration, no error.
func TestLoadGateConfigFromEnvUnsetIsNil(t *testing.T) {
	gc, err := loadGateConfigFromEnv(envOf(nil))
	if err != nil || gc != nil {
		t.Fatalf("unset: gc=%v err=%v", gc, err)
	}
	gc, err = loadGateConfigFromEnv(envOf(map[string]string{gateConfigPathEnv: "   "}))
	if err != nil || gc != nil {
		t.Fatalf("blank: gc=%v err=%v", gc, err)
	}
}

// A named file that does not exist is fatal (fail closed).
func TestLoadGateConfigFromEnvMissingFileFailsClosed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "absent.json")
	_, err := loadGateConfigFromEnv(envOf(map[string]string{gateConfigPathEnv: path}))
	if !errors.Is(err, tunnel.ErrEpochSourceWiring) {
		t.Fatalf("missing file: want ErrEpochSourceWiring, got %v", err)
	}
}

// Invalid JSON is fatal.
func TestLoadGateConfigFromEnvInvalidJSONFailsClosed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := loadGateConfigFromEnv(envOf(map[string]string{gateConfigPathEnv: path}))
	if !errors.Is(err, tunnel.ErrEpochSourceWiring) {
		t.Fatalf("invalid JSON: want ErrEpochSourceWiring, got %v", err)
	}
}

// Unknown fields are refused (strict decode), so a typo cannot silently drop a
// floor setting.
func TestLoadGateConfigFromEnvUnknownFieldFailsClosed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "unknown.json")
	if err := os.WriteFile(path, []byte(`{"head_network_id":"net-1","bogus":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := loadGateConfigFromEnv(envOf(map[string]string{gateConfigPathEnv: path}))
	if !errors.Is(err, tunnel.ErrEpochSourceWiring) {
		t.Fatalf("unknown field: want ErrEpochSourceWiring, got %v", err)
	}
}

// A valid file is parsed and its head_network_id is kept.
func TestLoadGateConfigFromEnvValidFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "good.json")
	if err := os.WriteFile(path, []byte(`{"head_network_id":"net-1"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	gc, err := loadGateConfigFromEnv(envOf(map[string]string{gateConfigPathEnv: path}))
	if err != nil || gc == nil || gc.HeadNetworkID != "net-1" {
		t.Fatalf("valid file: gc=%+v err=%v", gc, err)
	}
}
