package network

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"KNIRVCHAIN/internal/safego"
)

// panickingWSMessage panics while it is marshalled, so a broadcast of it panics
// inside writeToWSClients, which holds wsClientsMutex for reading.
type panickingWSMessage struct{ fired *int32 }

func (p panickingWSMessage) MarshalJSON() ([]byte, error) {
	atomic.AddInt32(p.fired, 1)
	panic("injected ws broadcast panic")
}

// newPanicTestProxy returns a proxy with one real WebSocket client registered in
// wsClients, plus the client-side connection. The caller must close the client.
func newPanicTestProxy(t *testing.T) (*GoReverseProxy, *websocket.Conn, func()) {
	t.Helper()
	p := &GoReverseProxy{
		wsClients:   make(map[*websocket.Conn]bool),
		wsBroadcast: make(chan interface{}, 10),
	}
	upgrader := websocket.Upgrader{}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		p.wsClientsMutex.Lock()
		p.wsClients[conn] = true
		p.wsClientsMutex.Unlock()
		// Keep the registration alive until the client closes its end.
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}))

	addr := "ws" + strings.TrimPrefix(srv.URL, "http")
	client, _, err := websocket.DefaultDialer.Dial(addr, nil)
	if err != nil {
		srv.Close()
		t.Fatalf("dial: %v", err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		p.wsClientsMutex.RLock()
		n := len(p.wsClients)
		p.wsClientsMutex.RUnlock()
		if n == 1 {
			break
		}
		if time.Now().After(deadline) {
			client.Close()
			srv.Close()
			t.Fatal("client was not registered")
		}
		time.Sleep(5 * time.Millisecond)
	}

	cleanup := func() {
		client.Close()
		srv.Close()
	}
	return p, client, cleanup
}

// A panic inside the broadcast read-locked region must not leave wsClientsMutex
// read-locked. Otherwise every later writer (registration, unregister, Stop) blocks
// forever after safego recovers the panic. The panic goes through the real
// handleBroadcasts loop, started under safego.Go exactly as Start does.
func TestWSBroadcastPanicDoesNotLeakWSClientsReadLock(t *testing.T) {
	p, _, cleanup := newPanicTestProxy(t)
	defer cleanup()

	// Start the broadcast loop as Start does. Its panic is recovered by safego.Go,
	// so the test process survives and the goroutine ends.
	var fired int32
	safego.Go("network.handleBroadcasts", p.handleBroadcasts)
	p.wsBroadcast <- panickingWSMessage{fired: &fired}

	deadline := time.Now().Add(5 * time.Second)
	for atomic.LoadInt32(&fired) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("broadcast never reached the locked send; test is not exercising the locked region")
		}
		time.Sleep(5 * time.Millisecond)
	}

	// A writer must now acquire wsClientsMutex promptly.
	acquired := make(chan struct{})
	go func() {
		p.wsClientsMutex.Lock()
		p.wsClientsMutex.Unlock()
		close(acquired)
	}()
	select {
	case <-acquired:
	case <-time.After(1 * time.Second):
		t.Fatal("wsClientsMutex.Lock blocked after the recovered broadcast panic: read lock leaked")
	}
}

// A successful broadcast reaches the registered WebSocket client and reports no
// failed clients.
func TestWSBroadcastDeliversToClient(t *testing.T) {
	p, client, cleanup := newPanicTestProxy(t)
	defer cleanup()

	if failed := p.writeToWSClients(map[string]string{"type": "ping-test"}); len(failed) != 0 {
		t.Fatalf("unexpected failed clients: %d", len(failed))
	}
	_ = client.SetReadDeadline(time.Now().Add(5 * time.Second))
	var got map[string]interface{}
	if err := client.ReadJSON(&got); err != nil {
		t.Fatalf("read broadcast: %v", err)
	}
	if got["type"] != "ping-test" {
		t.Fatalf("unexpected payload: %v", got)
	}
}
