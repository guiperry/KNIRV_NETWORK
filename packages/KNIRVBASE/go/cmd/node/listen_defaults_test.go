package main

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDefaultFlightAddrIsLoopback(t *testing.T) {
	host, port, err := net.SplitHostPort(defaultFlightAddr)
	if err != nil {
		t.Fatalf("defaultFlightAddr %q: %v", defaultFlightAddr, err)
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		t.Fatalf("default flight host %q is not loopback", host)
	}
	if port != "8815" {
		t.Fatalf("default flight port = %q, want 8815", port)
	}
}

func TestDefaultHTTPAddrIsLoopback(t *testing.T) {
	host, _, err := net.SplitHostPort(defaultHTTPAddr)
	if err != nil {
		t.Fatalf("defaultHTTPAddr %q: %v", defaultHTTPAddr, err)
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		t.Fatalf("default HTTP host %q is not loopback", host)
	}
}

func TestListenFlightRefusesWildcardAndPublicBinds(t *testing.T) {
	for _, addr := range []string{":8815", "0.0.0.0:8815", "[::]:8815", "192.0.2.10:8815", "example.invalid:8815", "8815", "unix:"} {
		l, err := listenFlight(addr)
		if err == nil {
			_ = l.Close()
			t.Fatalf("listenFlight(%q) succeeded; want refusal", addr)
		}
	}
}

func TestListenFlightLoopbackTCP(t *testing.T) {
	l, err := listenFlight("127.0.0.1:0")
	if err != nil {
		t.Fatalf("listenFlight loopback: %v", err)
	}
	defer l.Close()
	tcp, ok := l.Addr().(*net.TCPAddr)
	if !ok || !tcp.IP.IsLoopback() {
		t.Fatalf("listener addr %v is not loopback TCP", l.Addr())
	}
}

func TestListenFlightUnixSocket(t *testing.T) {
	// t.TempDir lives under TMPDIR, which is kept short so the socket path fits.
	sock := filepath.Join(t.TempDir(), "flight.sock")
	l, err := listenFlight("unix:" + sock)
	if err != nil {
		t.Fatalf("listenFlight unix: %v", err)
	}
	defer l.Close()
	if l.Addr().Network() != "unix" {
		t.Fatalf("network = %q, want unix", l.Addr().Network())
	}
	fi, err := os.Stat(sock)
	if err != nil {
		t.Fatalf("stat socket: %v", err)
	}
	if fi.Mode()&os.ModeSocket == 0 {
		t.Fatalf("%s is not a socket", sock)
	}
	if fi.Mode().Perm() != 0600 {
		t.Fatalf("socket perm = %o, want 0600", fi.Mode().Perm())
	}
}

func TestListenFlightReplacesStaleSocketButNotRegularFile(t *testing.T) {
	dir := t.TempDir()

	stale := filepath.Join(dir, "stale.sock")
	first, err := listenFlight("unix:" + stale)
	if err != nil {
		t.Fatalf("first listen: %v", err)
	}
	// Closing a Go unix listener removes its socket file; re-create a stale one
	// by listening and leaking the file system entry.
	first.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = first.Close()
	second, err := listenFlight("unix:" + stale)
	if err != nil {
		t.Fatalf("stale socket should be replaced: %v", err)
	}
	_ = second.Close()

	regular := filepath.Join(dir, "regular")
	if err := os.WriteFile(regular, []byte("not a socket"), 0600); err != nil {
		t.Fatal(err)
	}
	if l, err := listenFlight("unix:" + regular); err == nil {
		_ = l.Close()
		t.Fatalf("listenFlight over a regular file succeeded; want refusal")
	}
	if b, err := os.ReadFile(regular); err != nil || string(b) != "not a socket" {
		t.Fatalf("regular file was modified: %q, %v", b, err)
	}
}

func TestListenFlightErrorMentionsAlternatives(t *testing.T) {
	_, err := listenFlight(":8815")
	if err == nil || !strings.Contains(err.Error(), "unix:<path>") {
		t.Fatalf("error should name the allowed forms, got %v", err)
	}
}

func TestListenFlightUnixEmptyPathIsRefused(t *testing.T) {
	_, err := listenFlight("unix:")
	if err == nil || !strings.Contains(err.Error(), "no socket path") {
		t.Fatalf("unix: with no path should be refused with 'no socket path', got %v", err)
	}
}

func TestListenFlightRefusesLiveSocket(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "live.sock")
	first, err := listenFlight("unix:" + sock)
	if err != nil {
		t.Fatalf("first listen: %v", err)
	}
	defer first.Close()
	second, err := listenFlight("unix:" + sock)
	if err == nil {
		_ = second.Close()
		t.Fatalf("second listenFlight replaced a live socket; want refusal")
	}
	if !strings.Contains(err.Error(), "in use") {
		t.Fatalf("error should say the socket is in use, got %v", err)
	}
	conn, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatalf("live listener unreachable after refused takeover: %v", err)
	}
	_ = conn.Close()
}

func TestListenFlightSymlinkAtSocketPathNotFollowed(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.sock")
	live, err := listenFlight("unix:" + target)
	if err != nil {
		t.Fatalf("listen target: %v", err)
	}
	defer live.Close()
	link := filepath.Join(dir, "link.sock")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if l, err := listenFlight("unix:" + link); err == nil {
		_ = l.Close()
		t.Fatalf("listenFlight through a symlink succeeded; want refusal")
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("symlink was removed or replaced: %v", err)
	}
	if fi, err := os.Lstat(target); err != nil || fi.Mode()&os.ModeSocket == 0 {
		t.Fatalf("symlink target was removed: %v", err)
	}
}

func TestListenFlightSymlinkToStaleSocketNotRemoved(t *testing.T) {
	dir := t.TempDir()
	stale := filepath.Join(dir, "stale.sock")
	first, err := listenFlight("unix:" + stale)
	if err != nil {
		t.Fatalf("first listen: %v", err)
	}
	first.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = first.Close()
	link := filepath.Join(dir, "link.sock")
	if err := os.Symlink(stale, link); err != nil {
		t.Fatal(err)
	}
	if l, err := listenFlight("unix:" + link); err == nil {
		_ = l.Close()
		t.Fatalf("listenFlight through a symlink to a stale socket succeeded; want refusal")
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("symlink was removed or replaced: %v", err)
	}
}

func TestListenFlightLocalhostAccepted(t *testing.T) {
	l, err := listenFlight("localhost:0")
	if err != nil {
		t.Fatalf("localhost should be accepted: %v", err)
	}
	_ = l.Close()
}

func TestListenFlightSocketModeIndependentOfUmask(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "umask.sock")
	old := setUmask(0)
	l, err := listenFlight("unix:" + sock)
	setUmask(old)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer l.Close()
	fi, err := os.Stat(sock)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0600 {
		t.Fatalf("socket perm under umask 0 = %o, want 0600", fi.Mode().Perm())
	}
}

func TestListenHTTPRefusesWildcardAndPublicBinds(t *testing.T) {
	for _, addr := range []string{":50052", "0.0.0.0:50052", "[::]:50052", "192.0.2.10:50052", "example.invalid:50052", "50052", "unix:x"} {
		l, err := listenHTTP(addr)
		if err == nil {
			_ = l.Close()
			t.Fatalf("listenHTTP(%q) succeeded; want refusal", addr)
		}
	}
}

func TestListenHTTPLoopback(t *testing.T) {
	l, err := listenHTTP("127.0.0.1:0")
	if err != nil {
		t.Fatalf("listenHTTP loopback: %v", err)
	}
	_ = l.Close()
}
