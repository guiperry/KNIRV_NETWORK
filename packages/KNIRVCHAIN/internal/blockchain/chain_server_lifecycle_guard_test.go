package blockchain

// Lifecycle guards for BlockchainServer's placeholder server and the
// Prepare/StartListenAndServe ordering (DIRECT_ChainServerNilHandler).
//
// A placeholder http.Server with a nil Handler serves http.DefaultServeMux.
// The constructor and SetListenAddr therefore install notFoundHandler, and
// StartListenAndServe refuses to listen until Prepare has installed the real
// mux. Every test here either uses a loopback port or socket that it owns, or
// asserts that nothing is listening. No test touches a real key, .env or secret.

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// newLifecycleServer returns a server with a unix socket inside the test's own
// temp dir. The socket path is kept short by TMPDIR.
func newLifecycleServer(t *testing.T) (*BlockchainServer, string) {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "c.sock")
	bcs := NewBlockchainServer(0, sock, &BlockchainStruct{ChainID: "KNIRVCHAIN-LIFECYCLE-TEST"}, nil, nil, 0)
	return bcs, sock
}

// freeTCPAddr returns a loopback address whose port was free a moment ago.
func freeTCPAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve free port: %v", err)
	}
	addr := l.Addr().String()
	if err := l.Close(); err != nil {
		t.Fatalf("release free port: %v", err)
	}
	return addr
}

// serverSnapshot reads bcs.server under the same lock Prepare uses to install it.
func serverSnapshot(bcs *BlockchainServer) *http.Server {
	bcs.serverMu.Lock()
	defer bcs.serverMu.Unlock()
	return bcs.server
}

// startExpectingRefusal calls StartListenAndServe and returns its error. If Start
// does not return promptly it is serving: the helper closes the server (which
// unblocks Serve) and fails the test, rather than hanging the run.
func startExpectingRefusal(t *testing.T, bcs *BlockchainServer) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- bcs.StartListenAndServe() }()
	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		if srv := serverSnapshot(bcs); srv != nil {
			_ = srv.Close()
		}
		<-done
		t.Fatal("StartListenAndServe did not refuse before Prepare: it is serving")
		return nil
	}
}

func TestPlaceholderServersHaveNotFoundHandler(t *testing.T) {
	bcs, _ := newLifecycleServer(t)
	cases := map[string]*BlockchainServer{
		"constructor": bcs,
		"set-listen-addr-on-empty": func() *BlockchainServer {
			b := &BlockchainServer{}
			b.SetListenAddr("127.0.0.1:0")
			return b
		}(),
	}
	for name, b := range cases {
		srv := serverSnapshot(b)
		if srv == nil {
			t.Fatalf("%s: no placeholder server", name)
		}
		if srv.Handler == nil {
			t.Fatalf("%s: placeholder server has a nil Handler, which would serve http.DefaultServeMux", name)
		}
		rec := httptest.NewRecorder()
		srv.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/chain", nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s: placeholder handler answered %d for /chain, want 404", name, rec.Code)
		}
	}
}

func TestStartWithoutPrepareRefusesTCPAndOpensNoListener(t *testing.T) {
	bcs, _ := newLifecycleServer(t)
	addr := freeTCPAddr(t)
	bcs.SetListenAddr(addr)
	err := startExpectingRefusal(t, bcs)
	if err == nil || !strings.Contains(err.Error(), "Prepare") {
		t.Fatalf("StartListenAndServe without Prepare: err=%v, want a refusal naming Prepare", err)
	}
	conn, dialErr := net.DialTimeout("tcp", addr, time.Second)
	if dialErr == nil {
		_ = conn.Close()
		t.Fatalf("something is listening on %s after a refused start", addr)
	}
}

func TestStartWithoutPrepareLeavesSocketPathUntouched(t *testing.T) {
	bcs, sock := newLifecycleServer(t)
	const sentinel = "not-a-socket"
	if err := os.WriteFile(sock, []byte(sentinel), 0600); err != nil {
		t.Fatalf("write sentinel: %v", err)
	}
	if err := startExpectingRefusal(t, bcs); err == nil {
		t.Fatal("StartListenAndServe without Prepare returned nil")
	}
	got, err := os.ReadFile(sock)
	if err != nil || string(got) != sentinel {
		t.Fatalf("refused start touched the socket path: content=%q err=%v", got, err)
	}
}

func TestPrepareFailureDoesNotArmStart(t *testing.T) {
	bcs, sock := newLifecycleServer(t)
	bcs.BlockchainPtr = nil
	if _, err := bcs.Prepare(); err == nil {
		t.Fatal("Prepare with a nil blockchain returned no error")
	}
	if err := startExpectingRefusal(t, bcs); err == nil {
		t.Fatal("StartListenAndServe after a failed Prepare returned nil")
	}
	if _, err := os.Stat(sock); err == nil {
		t.Fatal("a failed Prepare followed by Start created the socket")
	}
}

func TestStartAfterPrepareServesRealMux(t *testing.T) {
	bcs, sock := newLifecycleServer(t)
	if _, err := bcs.Prepare(); err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- bcs.StartListenAndServe() }()

	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(sock); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("socket never appeared after Prepare + Start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", sock)
		},
	}}
	resp, err := client.Get("http://chain/ping")
	if err != nil {
		t.Fatalf("GET /ping over socket: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /ping after Prepare: status %d, want 200 from the real mux", resp.StatusCode)
	}
	if srv := serverSnapshot(bcs); srv != nil {
		_ = srv.Close()
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("StartListenAndServe after Prepare returned %v, want nil after Close", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("StartListenAndServe did not return after Close")
	}
}

// TestPrepareStartRace runs Prepare and StartListenAndServe concurrently. Start
// must either refuse (and touch nothing) or serve the real mux and stop cleanly
// on Close. The race detector covers the shared server pointer and flag.
func TestPrepareStartRace(t *testing.T) {
	for i := 0; i < 40; i++ {
		bcs, sock := newLifecycleServer(t)
		var wg sync.WaitGroup
		startErr := make(chan error, 1)
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, _ = bcs.Prepare()
		}()
		go func() {
			defer wg.Done()
			startErr <- bcs.StartListenAndServe()
		}()
		wg.Wait()
		if srv := serverSnapshot(bcs); srv != nil {
			_ = srv.Close()
		}
		select {
		case err := <-startErr:
			if err != nil && !strings.Contains(err.Error(), "Prepare") {
				t.Fatalf("iteration %d: Start returned %v, want nil or the not-prepared refusal", i, err)
			}
			if err != nil {
				if _, statErr := os.Stat(sock); statErr == nil {
					t.Fatalf("iteration %d: refused start left a socket behind", i)
				}
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("iteration %d: StartListenAndServe did not return", i)
		}
	}
}
