//go:build unix

package knirvgateway

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"
)

// startTestFreePort returns a loopback TCP port that was free a moment ago.
func startTestFreePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("pick free port: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	return port
}

// Start re-derives a defaulted models socket path from the app data dir it creates, not from
// the value NewManager computed earlier. The test changes KNIRV_APP_DATA_DIR between the two
// calls, so a removed re-derive leaves the NewManager value in place and fails.
//
// Start runs a child process. It is pointed at a fake executable that exits at once, and a
// canceled context makes the health wait fail before any real gateway could be reached. The
// fake child is killed by Start on that path. Every path lives under t.TempDir(); the real
// /var/lib/knirvserver and the real gateway binary are never touched.
func TestStartRederivesDefaultModelsSocketFromAppDataDir(t *testing.T) {
	first := t.TempDir()
	t.Setenv("KNIRV_APP_DATA_DIR", first)

	cfg := &ManagerConfig{
		Port:         startTestFreePort(t),
		StartTimeout: time.Second,
		Ports: &PortConfig{
			TunnelCtrl: startTestFreePort(t),
		},
	}
	m := NewManager(cfg, zap.NewNop())
	if got, want := m.config.ModelsSocketPath, filepath.Join(first, "sockets", "knirvmodels.sock"); got != want {
		t.Fatalf("NewManager ModelsSocketPath = %q, want %q", got, want)
	}

	// Point the app data dir somewhere else before Start, so the two resolutions differ.
	second := t.TempDir()
	t.Setenv("KNIRV_APP_DATA_DIR", second)

	fake := filepath.Join(t.TempDir(), "knirvgateway")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatalf("write fake binary: %v", err)
	}
	t.Setenv("KNIRV_GATEWAY_BINARY_PATH", fake)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := m.Start(ctx)
	if err == nil {
		t.Fatal("Start returned nil; with a canceled context it must fail the health check")
	}
	if !strings.Contains(err.Error(), "health check failed") {
		t.Fatalf("Start failed before the launch path (%v); the re-derive was not reached", err)
	}

	want := filepath.Join(second, "sockets", "knirvmodels.sock")
	if got := m.config.ModelsSocketPath; got != want {
		t.Fatalf("after Start ModelsSocketPath = %q, want %q (re-derived from the dir Start uses)", got, want)
	}
}
