package blockchain

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// A chain-level operation must not stall behind DialAndUpdateReflections while a
// peer dial is in flight: the dial loop may take up to 5 s per peer.
func TestDialUnlock_ChainLockFreeDuringDial(t *testing.T) {
	entered := make(chan struct{}, 1)
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case entered <- struct{}{}:
		default:
		}
		time.Sleep(1 * time.Second)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer slow.Close()

	bc := &BlockchainStruct{Reflections: map[string]bool{slow.URL: true}}

	done := make(chan struct{})
	go func() {
		defer close(done)
		bc.DialAndUpdateReflections()
	}()

	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("dial never reached the peer")
	}

	start := time.Now()
	_ = bc.GetTotalTransactions() // takes bc.Lock()
	if waited := time.Since(start); waited > 200*time.Millisecond {
		t.Fatalf("chain lock blocked for %v while a peer dial was in flight (want < 200ms)", waited)
	}

	<-done
	if !bc.reflectionsSnapshot()[slow.URL] {
		t.Fatalf("reachable peer %s should be active after the slow dial", slow.URL)
	}
}

// Results are recorded per peer: reachable 200+JSON becomes active; everything
// else becomes inactive; a peer already marked inactive is never dialed.
func TestDialUnlock_RecordsResults(t *testing.T) {
	var okHits, inactiveHits int32

	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&okHits, 1)
		if r.URL.Path != "/blockchain" {
			t.Errorf("unexpected dial path %q", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer ok.Close()

	status500 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer status500.Close()

	badJSON := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`not json`))
	}))
	defer badJSON.Close()

	closed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	closedURL := closed.URL
	closed.Close()

	inactive := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&inactiveHits, 1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer inactive.Close()

	bc := &BlockchainStruct{Reflections: map[string]bool{
		ok.URL:        true,  // reachable: dialed, stays active
		status500.URL: true,  // bad status: must become inactive
		badJSON.URL:   true,  // undecodable body: must become inactive
		closedURL:     true,  // dial error: must become inactive
		inactive.URL:  false, // already inactive: must be skipped, not dialed
	}}

	bc.DialAndUpdateReflections()

	got := bc.reflectionsSnapshot()
	want := map[string]bool{
		ok.URL:        true,
		status500.URL: false,
		badJSON.URL:   false,
		closedURL:     false,
		inactive.URL:  false,
	}
	for addr, wantActive := range want {
		if got[addr] != wantActive {
			t.Errorf("peer %s active=%v, want %v", addr, got[addr], wantActive)
		}
	}
	if n := atomic.LoadInt32(&okHits); n != 1 {
		t.Errorf("reachable peer dialed %d times, want 1", n)
	}
	if n := atomic.LoadInt32(&inactiveHits); n != 0 {
		t.Errorf("inactive peer dialed %d times, want 0", n)
	}
}

// Writers adding reflections while the dial runs must not race the dial loop.
// Meaningful under -race: ranging over the live map without reflectionsMu is
// reported as a data race.
func TestDialUnlock_RaceWriterDuringDial(t *testing.T) {
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer peer.Close()

	bc := &BlockchainStruct{Reflections: map[string]bool{peer.URL: true}}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			bc.setReflectionActiveLocked("http://extra-"+strconv.Itoa(i)+".example:8080", false)
		}
	}()

	bc.DialAndUpdateReflections()
	wg.Wait()

	if !bc.reflectionsSnapshot()[peer.URL] {
		t.Fatalf("reachable peer %s should be active after DialAndUpdateReflections", peer.URL)
	}
}

// ReflectionsToJson guards Reflections with reflectionsMu, not the chain lock.
func TestDialUnlock_ReflectionsToJsonNoChainLock(t *testing.T) {
	bc := &BlockchainStruct{Reflections: map[string]bool{"http://a.example:1": true}}

	bc.Lock()
	done := make(chan []byte, 1)
	go func() { done <- bc.ReflectionsToJson() }()

	select {
	case out := <-done:
		if string(out) != `{"http://a.example:1":true}` {
			t.Errorf("ReflectionsToJson = %s", out)
		}
	case <-time.After(1 * time.Second):
		bc.Unlock()
		t.Fatal("ReflectionsToJson blocked on the chain lock")
	}
	bc.Unlock()
}
