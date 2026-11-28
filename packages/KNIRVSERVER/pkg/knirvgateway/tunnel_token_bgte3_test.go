package knirvgateway

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
	"time"
)

// Tests for the fail-closed .env gate (dotEnvModeGateFiles, dotEnvModeGate). The working
// directory is a t.TempDir with empty files only. No real .env file is read or written.

func envLookup(vars map[string]string) func(string) string {
	return func(k string) string { return vars[k] }
}

func TestDotEnvGateNoFilesIsNotGated(t *testing.T) {
	dir := t.TempDir()
	if got := dotEnvModeGateFiles(envLookup(nil), dir); got != nil {
		t.Fatalf("no .env files and no mode variable: gate fired with %v (default is production, not gated)", got)
	}
}

func TestDotEnvGateNamesEachFile(t *testing.T) {
	for _, name := range gatewayDotEnvFiles {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, name), nil, 0600); err != nil {
				t.Fatal(err)
			}
			got := dotEnvModeGateFiles(envLookup(nil), dir)
			if !reflect.DeepEqual(got, []string{name}) {
				t.Fatalf("got %v, want [%s]", got, name)
			}
		})
	}
}

func TestDotEnvGateListsAllThreeInOrder(t *testing.T) {
	dir := t.TempDir()
	for _, name := range gatewayDotEnvFiles {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	got := dotEnvModeGateFiles(envLookup(nil), dir)
	want := []string{".env.production", ".env.testnet", ".env"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestDotEnvGateFileListMatchesGateway(t *testing.T) {
	// The gateway's godotenv.Load call order (internal/config/config.go Load).
	want := []string{".env.production", ".env.testnet", ".env"}
	if !reflect.DeepEqual(gatewayDotEnvFiles, want) {
		t.Fatalf("gatewayDotEnvFiles = %v, want %v", gatewayDotEnvFiles, want)
	}
}

func TestDotEnvGateSetVariableSuppressesGate(t *testing.T) {
	dir := t.TempDir()
	for _, name := range gatewayDotEnvFiles {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	// KNIRV_NETWORK_MODE alone fixes the mode. KNIRV_TESTNET does not (see TestDotEnvGateDecisionTable):
	// with a .env present it must still gate.
	cases := []map[string]string{
		{"KNIRV_NETWORK_MODE": "production"},
		{"KNIRV_NETWORK_MODE": "testnet"},
		{"KNIRV_NETWORK_MODE": "  "},
	}
	for _, vars := range cases {
		if got := dotEnvModeGateFiles(envLookup(vars), dir); got != nil {
			t.Fatalf("env %v: gate fired with %v; the environment fixes the mode", vars, got)
		}
	}
}

func TestDotEnvGateEmptyModeVariableIsUnset(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".env"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	// An empty KNIRV_NETWORK_MODE is unset for the gateway too (gatewayNetworkMode).
	got := dotEnvModeGateFiles(envLookup(map[string]string{"KNIRV_NETWORK_MODE": ""}), dir)
	if !reflect.DeepEqual(got, []string{".env"}) {
		t.Fatalf("empty KNIRV_NETWORK_MODE: got %v, want [.env]", got)
	}
}

// The files must be stat'ed, never opened. A named pipe would block any open forever, and a
// 0000 file would fail any read, so the same decision must come out for both.
func TestDotEnvGateNeverOpensFiles(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".env.production"), nil, 0000); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".env.testnet"), nil, 0000); err != nil {
		t.Fatal(err)
	}
	if err := makeFIFO(filepath.Join(dir, ".env")); err != nil {
		t.Skipf("mkfifo unavailable: %v", err)
	}
	done := make(chan []string, 1)
	go func() { done <- dotEnvModeGateFiles(envLookup(nil), dir) }()
	select {
	case got := <-done:
		if !reflect.DeepEqual(got, []string{".env.production", ".env.testnet", ".env"}) {
			t.Fatalf("got %v, want all three files", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("gate blocked: a .env file was opened (a FIFO open blocks)")
	}
}

func TestDotEnvGateSameDecisionWhetherReadableOrNot(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".env")
	if err := os.WriteFile(path, []byte("KNIRV_NETWORK_MODE=production\n"), 0600); err != nil {
		t.Fatal(err)
	}
	readable := dotEnvModeGateFiles(envLookup(nil), dir)
	if err := os.Chmod(path, 0000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0600) })
	unreadable := dotEnvModeGateFiles(envLookup(nil), dir)
	if !reflect.DeepEqual(readable, []string{".env"}) || !reflect.DeepEqual(unreadable, readable) {
		t.Fatalf("readable=%v unreadable=%v: the decision must not depend on readability", readable, unreadable)
	}
}

// A stat error other than "not exist" (here: EACCES, the directory is not searchable) counts
// as present, so the gate fails closed.
func TestDotEnvGateStatErrorFailsClosed(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permissions")
	}
	base := t.TempDir()
	locked := filepath.Join(base, "locked")
	if err := os.Mkdir(locked, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0700) })
	_, serr := os.Stat(filepath.Join(locked, ".env"))
	if errors.Is(serr, fs.ErrNotExist) || serr == nil {
		t.Skipf("stat did not fail with a permission error: %v", serr)
	}
	got := dotEnvModeGateFiles(envLookup(nil), locked)
	sort.Strings(got)
	if len(got) != len(gatewayDotEnvFiles) {
		t.Fatalf("stat error must fail closed for every name: got %v", got)
	}
}

func TestDotEnvGateStripsTokenEntriesOnlyWhenFound(t *testing.T) {
	env := []string{
		"CLOUDFLARE_MAINNET_TUNNEL_TOKEN=canary-mainnet-value",
		"CLOUDFLARE_TESTNET_TUNNEL_TOKEN=canary-testnet-value",
		"CLOUDFLARE_ORACLE_TUNNEL_TOKEN=canary-oracle-value",
		"TUNNEL_TOKEN_FILE=/run/launcher/tunnel_token",
		"PATH=/usr/bin",
	}
	empty := t.TempDir()
	gotEnv, found := dotEnvModeGate(env, envLookup(nil), empty)
	if found != nil || !reflect.DeepEqual(gotEnv, env) {
		t.Fatalf("no files: env must be unchanged, got %v found %v", gotEnv, found)
	}

	withFile := t.TempDir()
	if err := os.WriteFile(filepath.Join(withFile, ".env.testnet"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	gotEnv, found = dotEnvModeGate(env, envLookup(nil), withFile)
	if !reflect.DeepEqual(found, []string{".env.testnet"}) {
		t.Fatalf("found = %v, want [.env.testnet]", found)
	}
	if !reflect.DeepEqual(gotEnv, []string{"PATH=/usr/bin"}) {
		t.Fatalf("gated env = %v, want only PATH", gotEnv)
	}
}
