package main

import (
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"testing"
)

// Under KNIRVSERVER (--knirvserver-deployed or --socket) the HTTP API must never
// listen on TCP. Standalone runs must bind loopback only, never a wildcard.

func TestResolveHTTPSocket(t *testing.T) {
	tests := []struct {
		name     string
		explicit string
		deployed bool
		want     string
	}{
		{name: "explicit socket wins", explicit: "/custom/api.sock", deployed: true, want: "/custom/api.sock"},
		{name: "explicit socket without deployed", explicit: "/custom/api.sock", want: "/custom/api.sock"},
		{name: "deployed uses default socket", deployed: true, want: filepath.Join(socketDir, "hasher-host.sock")},
		{name: "standalone is TCP (empty)", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := resolveHTTPSocket(tt.explicit, tt.deployed); got != tt.want {
				t.Errorf("resolveHTTPSocket(%q, %v) = %q, want %q", tt.explicit, tt.deployed, got, tt.want)
			}
		})
	}
}

func TestDeployedNeverListensOnTCP(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "hasher-host.sock")
	for _, port := range []int{0, 8080, 8081, 9090} {
		socketPath := resolveHTTPSocket(sock, true)
		network, addr := apiListenerSpec(port, socketPath)
		if network != "unix" {
			t.Errorf("port %d: deployed API network = %q, want unix", port, network)
		}
		if addr != sock {
			t.Errorf("port %d: deployed API addr = %q, want %q", port, addr, sock)
		}
	}
	// --socket alone (no --knirvserver-deployed) must also stay off TCP.
	if network, _ := apiListenerSpec(8080, resolveHTTPSocket(sock, false)); network != "unix" {
		t.Errorf("--socket without deployed: network = %q, want unix", network)
	}
}

func TestStandaloneBindsLoopbackOnly(t *testing.T) {
	for _, port := range []int{8080, 9090} {
		network, addr := apiListenerSpec(port, resolveHTTPSocket("", false))
		if network != "tcp" {
			t.Fatalf("standalone network = %q, want tcp", network)
		}
		want := fmt.Sprintf("127.0.0.1:%d", port)
		if addr != want {
			t.Errorf("standalone addr = %q, want %q", addr, want)
		}
		if strings.HasPrefix(addr, ":") || strings.HasPrefix(addr, "0.0.0.0") {
			t.Errorf("standalone addr %q is a wildcard bind", addr)
		}
	}
}

func TestListenAPIUnixSocketInTempDir(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "hasher-host.sock")
	lis, err := listenAPI(0, sock)
	if err != nil {
		t.Fatalf("listenAPI unix: %v", err)
	}
	defer lis.Close()
	if lis.Addr().Network() != "unix" {
		t.Fatalf("listener network = %q, want unix", lis.Addr().Network())
	}
	if _, ok := lis.(*net.UnixListener); !ok {
		t.Errorf("listener type %T, want *net.UnixListener", lis)
	}
}

func TestListenAPIReplacesStaleSocket(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "hasher-host.sock")
	first, err := listenAPI(0, sock)
	if err != nil {
		t.Fatalf("first listen: %v", err)
	}
	// Simulate a crash that left the socket file behind.
	first.(*net.UnixListener).SetUnlinkOnClose(false)
	first.Close()
	second, err := listenAPI(0, sock)
	if err != nil {
		t.Fatalf("second listen over stale socket: %v", err)
	}
	second.Close()
}
