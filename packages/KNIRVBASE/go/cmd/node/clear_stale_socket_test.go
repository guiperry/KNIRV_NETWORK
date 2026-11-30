package main

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// makeStaleSocket leaves a unix socket file on disk with no listener behind it.
func makeStaleSocket(t *testing.T, path string) {
	t.Helper()
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatalf("listen for stale socket: %v", err)
	}
	l.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = l.Close()
	fi, err := os.Lstat(path)
	if err != nil || fi.Mode()&os.ModeSocket == 0 {
		t.Fatalf("stale socket not on disk: %v", err)
	}
}

// injectProbe replaces probeDial for the duration of one test.
func injectProbe(t *testing.T, fn func(network, address string, timeout time.Duration) (net.Conn, error)) {
	t.Helper()
	orig := probeDial
	probeDial = fn
	t.Cleanup(func() { probeDial = orig })
}

// TestClearStaleSocketNonRefusedProbeErrorRefuses: any dial error other than
// ECONNREFUSED is not proof that nothing listens, so the socket must be kept and
// the call must refuse (kills mutants V1 and V5).
func TestClearStaleSocketNonRefusedProbeErrorRefuses(t *testing.T) {
	cases := map[string]error{
		"EAGAIN":  &net.OpError{Op: "dial", Net: "unix", Err: syscall.EAGAIN},
		"timeout": &net.OpError{Op: "dial", Net: "unix", Err: os.ErrDeadlineExceeded},
		"EACCES":  &net.OpError{Op: "dial", Net: "unix", Err: syscall.EACCES},
	}
	for name, probeErr := range cases {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "flight.sock")
			makeStaleSocket(t, path)
			injectProbe(t, func(string, string, time.Duration) (net.Conn, error) {
				return nil, probeErr
			})

			err := clearStaleSocket(path)
			if err == nil || !strings.Contains(err.Error(), "probe flight socket") {
				t.Fatalf("clearStaleSocket error = %v; want refusal naming the probe", err)
			}
			fi, statErr := os.Lstat(path)
			if statErr != nil || fi.Mode()&os.ModeSocket == 0 {
				t.Fatalf("socket removed after non-refused probe error %v: lstat err=%v", probeErr, statErr)
			}
		})
	}
}

// TestClearStaleSocketRefusedProbeRemoves: the control case. A connection refused
// probe means nothing listens, so the stale socket is removed and listenFlight can
// reuse the path. This shows the injected seam reaches the removal branch.
func TestClearStaleSocketRefusedProbeRemoves(t *testing.T) {
	path := filepath.Join(t.TempDir(), "flight.sock")
	makeStaleSocket(t, path)
	injectProbe(t, func(string, string, time.Duration) (net.Conn, error) {
		return nil, &net.OpError{Op: "dial", Net: "unix", Err: syscall.ECONNREFUSED}
	})

	if err := clearStaleSocket(path); err != nil {
		t.Fatalf("clearStaleSocket with refused probe: %v", err)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("stale socket still present after refused probe: lstat err=%v", err)
	}
}

// TestListenFlightNonRefusedProbeLeavesSocket: end to end through listenFlight, a
// probe timeout must fail the listen and must not replace the socket file.
func TestListenFlightNonRefusedProbeLeavesSocket(t *testing.T) {
	path := filepath.Join(t.TempDir(), "flight.sock")
	makeStaleSocket(t, path)
	injectProbe(t, func(string, string, time.Duration) (net.Conn, error) {
		return nil, &net.OpError{Op: "dial", Net: "unix", Err: os.ErrDeadlineExceeded}
	})

	l, err := listenFlight("unix:" + path)
	if err == nil {
		_ = l.Close()
		t.Fatal("listenFlight succeeded over a socket whose probe timed out; want refusal")
	}
	fi, statErr := os.Lstat(path)
	if statErr != nil || fi.Mode()&os.ModeSocket == 0 {
		t.Fatalf("socket removed by listenFlight after probe timeout: lstat err=%v", statErr)
	}
}
