//go:build unix

package cloudflare

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestTokenFileFIFOIsRefusedWithoutBlocking checks that a FIFO is refused before
// open(2). Opening a FIFO for reading with no writer blocks, so without the
// regular-file check this test does not fail with an error: the read never
// returns. The read runs in a goroutine with a deadline, so a regression fails
// the test instead of hanging the run.
func TestTokenFileFIFOIsRefusedWithoutBlocking(t *testing.T) {
	p := filepath.Join(t.TempDir(), "tunnel.fifo")
	if err := syscall.Mkfifo(p, 0o600); err != nil {
		t.Skipf("mkfifo unavailable: %v", err)
	}

	type result struct {
		tok string
		err error
	}
	done := make(chan result, 1)
	go func() {
		tok, err := readTunnelTokenFile(p)
		done <- result{tok, err}
	}()

	const deadline = 5 * time.Second
	select {
	case r := <-done:
		if r.err == nil {
			t.Fatal("FIFO was accepted as a token file")
		}
		if r.tok != "" {
			t.Fatal("FIFO refusal returned a token")
		}
		if !strings.Contains(r.err.Error(), "not a regular file") {
			t.Fatalf("error = %v, want a not-a-regular-file refusal", r.err)
		}
	case <-time.After(deadline):
		// The reader is blocked in open(2) waiting for a writer. A nonblocking
		// writer open succeeds only while a reader is waiting, so this wakes the
		// reader and lets the goroutine finish instead of leaking.
		if w, err := os.OpenFile(p, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			_ = w.Close()
		}
		select {
		case <-done:
		case <-time.After(deadline):
		}
		t.Fatalf("readTunnelTokenFile blocked on a FIFO for over %s: the regular-file check is missing", deadline)
	}
}
