package main

import (
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// freeLoopbackPort returns a loopback TCP port that was free a moment ago. Used only to
// assert that nothing dials it; no listener is left open.
func freeLoopbackPort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("pick port: %v", err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	return port
}

// V1: a Unix socket path that cannot be opened must fail. It must not fall back to a TCP
// listener on the port.
func TestListenAPIUnixFailureNoTCPFallback(t *testing.T) {
	port := freeLoopbackPort(t)
	// sun_path is limited to ~108 bytes; a longer path makes the unix listen fail.
	tooLong := filepath.Join(t.TempDir(), strings.Repeat("s", 200)+".sock")
	lis, err := listenAPI(port, tooLong)
	if err == nil {
		lis.Close()
		t.Fatal("listenAPI with an unusable unix path returned no error")
	}
	if c, derr := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(port)); derr == nil {
		c.Close()
		t.Fatal("unix listen failure fell back to a TCP listener")
	}
}

// Socket and directory modes: the socket is owner-only, and the directory created for it
// is 0700.
func TestListenUnixSocketModes(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "hasher", "hasher-host.sock")
	lis, err := listenUnixSocket(sock)
	if err != nil {
		t.Fatalf("listenUnixSocket: %v", err)
	}
	defer lis.Close()

	fi, err := os.Stat(sock)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode()&os.ModeSocket == 0 {
		t.Fatalf("%s is not a socket (mode %v)", sock, fi.Mode())
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Errorf("socket perm = %o, want 0600", perm)
	}
	di, err := os.Stat(filepath.Dir(sock))
	if err != nil {
		t.Fatal(err)
	}
	if perm := di.Mode().Perm(); perm != 0o700 {
		t.Errorf("socket dir perm = %o, want 0700", perm)
	}
}

// A regular file at the socket path is not ours to delete: listen must fail and leave it.
func TestRemoveStaleSocketRefusesRegularFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "not-a-socket")
	if err := os.WriteFile(path, []byte("keep me"), 0600); err != nil {
		t.Fatal(err)
	}
	if lis, err := listenUnixSocket(path); err == nil {
		lis.Close()
		t.Fatal("listenUnixSocket replaced a regular file")
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "keep me" {
		t.Fatalf("regular file was removed or changed: %q, %v", b, err)
	}
}

// V4 (partial): sockets created by this process are removed at shutdown.
func TestRemoveUnixSocketsAtShutdown(t *testing.T) {
	dir := t.TempDir()
	api := filepath.Join(dir, "api.sock")
	grpc := filepath.Join(dir, "grpc.sock")
	apiLis, err := listenUnixSocket(api)
	if err != nil {
		t.Fatal(err)
	}
	grpcLis, err := listenUnixSocket(grpc)
	if err != nil {
		t.Fatal(err)
	}
	// Go unlinks a unix socket file when its listener closes. Keep the files so the
	// cleanup under test is the thing that removes them.
	for _, l := range []net.Listener{apiLis, grpcLis} {
		l.(*net.UnixListener).SetUnlinkOnClose(false)
		l.Close()
	}
	if _, err := os.Lstat(api); err != nil {
		t.Fatalf("api socket not present before cleanup: %v", err)
	}

	removeUnixSockets(api, "", grpc)
	for _, p := range []string{api, grpc} {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Errorf("%s still exists after shutdown cleanup (err=%v)", p, err)
		}
	}
}
