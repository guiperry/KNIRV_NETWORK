package main

import (
	"bytes"
	"log"
	"strings"
	"testing"

	"KNIRVCHAIN/config"
)

func initOps8bCaptureLogs(t *testing.T, fn func()) string {
	t.Helper()
	prev := log.Writer()
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(prev)
	fn()
	return buf.String()
}

func TestInitOps8bViperConfigLog(t *testing.T) {
	out := initOps8bCaptureLogs(t, func() { logViperConfigResult(config.RoleClient, "") })
	if strings.Contains(out, "Successfully loaded config from:") {
		t.Fatalf("empty config path was logged as loaded: %s", out)
	}
	if !strings.Contains(out, "No config file found; using defaults") {
		t.Fatalf("missing no-config debug line: %s", out)
	}

	out = initOps8bCaptureLogs(t, func() { logViperConfigResult(config.RoleClient, "/tmp/knirv-initops8b-config.json") })
	if n := strings.Count(out, "Successfully loaded config from:"); n != 1 {
		t.Fatalf("loaded config log count = %d, want 1: %s", n, out)
	}

	out = initOps8bCaptureLogs(t, func() { logViperConfigResult(config.Root, "") })
	if !strings.Contains(out, "Root using configuration directly from constants") {
		t.Fatalf("root config message missing: %s", out)
	}
	if strings.Contains(out, "Successfully loaded config from:") {
		t.Fatalf("root role printed loaded-config message: %s", out)
	}
}

func TestInitOps8bFinalDatabasePathLoggedOnce(t *testing.T) {
	out := initOps8bCaptureLogs(t, func() { logFinalBlockchainDatabasePath("/tmp/knirv-initops8b-chain") })
	if n := strings.Count(out, "Final BlockchainDatabasePath"); n != 1 {
		t.Fatalf("Final BlockchainDatabasePath logged %d times, want 1: %s", n, out)
	}
	if !strings.Contains(out, "/tmp/knirv-initops8b-chain") {
		t.Fatalf("path missing from log: %s", out)
	}

	out = initOps8bCaptureLogs(t, func() { logFinalBlockchainDatabasePath("") })
	if strings.Contains(out, "Final BlockchainDatabasePath") {
		t.Fatalf("empty db path was logged: %s", out)
	}
}
