package blockchain

// Race and restart guards for BlockchainServer's serverMu-guarded state
// (DIRECT_ChainServerNilHandler2). Every listener is a unix socket inside the
// test's own temp dir. No test touches a real key, .env, secret, or the network.

import (
	"context"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// waitForSocketPath polls until the unix socket file exists, or fails the test.
func waitForSocketPath(t *testing.T, sock string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(sock); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("socket never appeared after Start")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// pingSocket checks that the real mux answers GET /ping over the socket.
func pingSocket(t *testing.T, sock string) {
	t.Helper()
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
		t.Fatalf("GET /ping: status %d, want 200 from the real mux", resp.StatusCode)
	}
}

// closeAndWait closes the live server (unblocking Serve) and waits for Start to return.
func closeAndWait(t *testing.T, bcs *BlockchainServer, done <-chan error) {
	t.Helper()
	if srv := serverSnapshot(bcs); srv != nil {
		_ = srv.Close()
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("StartListenAndServe returned %v, want nil after Close", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("StartListenAndServe did not return after Close")
	}
}

// TestAccessorsRaceFreeVsPrepare runs Prepare, SetListenAddr/ListenAddr and Stop
// concurrently on one server, 30 times. Each accessor takes serverMu, so -race
// stays quiet; a lock removed from any of them is reported as a DATA RACE.
func TestAccessorsRaceFreeVsPrepare(t *testing.T) {
	for i := 0; i < 30; i++ {
		bcs, _ := newLifecycleServer(t)
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(3)
		go func() {
			defer wg.Done()
			<-start
			_, _ = bcs.Prepare()
		}()
		go func() {
			defer wg.Done()
			<-start
			for j := 0; j < 20; j++ {
				bcs.SetListenAddr("127.0.0.1:0")
				_ = bcs.ListenAddr()
			}
		}()
		go func() {
			defer wg.Done()
			<-start
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			if err := bcs.Stop(ctx); err != nil {
				t.Errorf("iteration %d: Stop: %v", i, err)
			}
		}()
		close(start)
		wg.Wait()
	}
}

// TestSetListenAddrVsStartRaceFree changes the listen address while a started
// server is serving. Start copies Addr under serverMu, so the two never race.
func TestSetListenAddrVsStartRaceFree(t *testing.T) {
	bcs, sock := newLifecycleServer(t)
	if _, err := bcs.Prepare(); err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- bcs.StartListenAndServe() }()
	waitForSocketPath(t, sock)
	for j := 0; j < 50; j++ {
		bcs.SetListenAddr("127.0.0.1:0")
	}
	closeAndWait(t, bcs, done)
}

// TestStartAfterStopIsRefused: Stop resets prepared, so Start after Stop returns
// the not-prepared error and opens no socket.
func TestStartAfterStopIsRefused(t *testing.T) {
	bcs, sock := newLifecycleServer(t)
	if _, err := bcs.Prepare(); err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if err := bcs.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	err := startExpectingRefusal(t, bcs)
	if err == nil || !strings.Contains(err.Error(), "Prepare") {
		t.Fatalf("StartListenAndServe after Stop: err=%v, want a refusal naming Prepare", err)
	}
	if _, statErr := os.Stat(sock); statErr == nil {
		t.Fatal("StartListenAndServe after Stop created the socket")
	}
}

// TestStopOfServingServerThenStartIsRefused is the real restart case: a server
// that is serving is stopped, Start returns, and a second Start is refused
// without a new socket.
func TestStopOfServingServerThenStartIsRefused(t *testing.T) {
	bcs, sock := newLifecycleServer(t)
	if _, err := bcs.Prepare(); err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- bcs.StartListenAndServe() }()
	waitForSocketPath(t, sock)
	pingSocket(t, sock)
	if err := bcs.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("first StartListenAndServe returned %v after Stop, want nil", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("first StartListenAndServe did not return after Stop")
	}
	if err := os.Remove(sock); err != nil && !os.IsNotExist(err) {
		t.Fatalf("remove socket left by first start: %v", err)
	}
	err := startExpectingRefusal(t, bcs)
	if err == nil || !strings.Contains(err.Error(), "Prepare") {
		t.Fatalf("restart after Stop: err=%v, want a refusal naming Prepare", err)
	}
	if _, statErr := os.Stat(sock); statErr == nil {
		t.Fatal("refused restart after Stop created the socket")
	}
}

// TestRePrepareWhileStartingRaceFree calls Prepare a second time while a Start is
// in flight. Start serves the server it snapshotted under serverMu, so the second
// install never races with it. Both the first and the installed server are closed
// at the end, whichever one Start is serving, so Start cannot hang.
func TestRePrepareWhileStartingRaceFree(t *testing.T) {
	for i := 0; i < 40; i++ {
		bcs, _ := newLifecycleServer(t)
		if _, err := bcs.Prepare(); err != nil {
			t.Fatalf("iteration %d: first Prepare: %v", i, err)
		}
		first := serverSnapshot(bcs)
		done := make(chan error, 1)
		go func() { done <- bcs.StartListenAndServe() }()
		_, _ = bcs.Prepare()
		if first != nil {
			_ = first.Close()
		}
		if srv := serverSnapshot(bcs); srv != nil {
			_ = srv.Close()
		}
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("iteration %d: Start returned %v, want nil after Close", i, err)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("iteration %d: StartListenAndServe did not return", i)
		}
	}
}

// TestPrepareAfterStopServes: Prepare again after Stop re-arms Start, which serves
// the real mux.
func TestPrepareAfterStopServes(t *testing.T) {
	bcs, sock := newLifecycleServer(t)
	if _, err := bcs.Prepare(); err != nil {
		t.Fatalf("first Prepare: %v", err)
	}
	if err := bcs.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if _, err := bcs.Prepare(); err != nil {
		t.Fatalf("second Prepare: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- bcs.StartListenAndServe() }()
	waitForSocketPath(t, sock)
	pingSocket(t, sock)
	closeAndWait(t, bcs, done)
}
