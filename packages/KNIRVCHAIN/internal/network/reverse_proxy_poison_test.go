package network

import (
	"bytes"
	"context"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"KNIRVCHAIN/internal/safego"
)

// A poisoned client (a nil connection) panics inside WriteJSON on the broadcast path.
// The per-client recover must unregister only that client: the healthy client still
// receives every broadcast, and the broadcast loop is never given up.
func TestWSBroadcastPoisonedClientUnregisteredOthersStillReceive(t *testing.T) {
	p, client, cleanup := newPanicTestProxy(t)
	defer cleanup()

	p.wsClientsMutex.Lock()
	p.wsClients[nil] = true
	p.wsClientsMutex.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	supervised := make(chan struct{})
	go func() {
		safego.Supervise("network.handleBroadcasts", p.handleBroadcasts, safego.SuperviseOpts{
			Ctx:         ctx,
			MaxRestarts: 1,
			MinBackoff:  time.Millisecond,
			MaxBackoff:  time.Millisecond,
			After:       func(time.Duration) <-chan time.Time { ch := make(chan time.Time, 1); ch <- time.Time{}; return ch },
		})
		close(supervised)
	}()

	readType := func(want string) {
		t.Helper()
		_ = client.SetReadDeadline(time.Now().Add(5 * time.Second))
		var got map[string]interface{}
		if err := client.ReadJSON(&got); err != nil {
			t.Fatalf("healthy client did not receive %q: %v", want, err)
		}
		if got["type"] != want {
			t.Fatalf("healthy client got %v, want %q", got, want)
		}
	}

	p.wsBroadcast <- map[string]string{"type": "first"}
	readType("first")

	// The poisoned client is unregistered by handleBroadcasts; the healthy one stays.
	deadline := time.Now().Add(5 * time.Second)
	for {
		p.wsClientsMutex.RLock()
		_, poisonedPresent := p.wsClients[nil]
		n := len(p.wsClients)
		p.wsClientsMutex.RUnlock()
		if !poisonedPresent {
			if n != 1 {
				t.Fatalf("after unregistering the poisoned client, %d clients remain, want 1", n)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("poisoned client was never unregistered")
		}
		time.Sleep(5 * time.Millisecond)
	}

	p.wsBroadcast <- map[string]string{"type": "second"}
	readType("second")

	select {
	case <-supervised:
		t.Fatal("broadcast loop gave up on one poisoned client")
	case <-time.After(100 * time.Millisecond):
	}

	close(p.wsBroadcast)
	select {
	case <-supervised:
	case <-time.After(5 * time.Second):
		t.Fatal("broadcast loop did not end after its channel closed")
	}

	acquired := make(chan struct{})
	go func() {
		p.wsClientsMutex.Lock()
		p.wsClientsMutex.Unlock()
		close(acquired)
	}()
	select {
	case <-acquired:
	case <-time.After(1 * time.Second):
		t.Fatal("wsClientsMutex still held after the poisoned-client broadcast")
	}
}

// A client whose socket is closed fails WriteJSON with an error (not a panic). It is
// returned as failed and unregistered.
func TestAtkFailedClientIsUnregistered(t *testing.T) {
	up := websocket.Upgrader{}
	conns := make(chan *websocket.Conn, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		conns <- c
	}))
	defer srv.Close()
	cl, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	sc := <-conns
	sc.Close()
	p := &GoReverseProxy{wsClients: map[*websocket.Conn]bool{sc: true}, wsBroadcast: make(chan interface{}, 4)}
	p.wsBroadcast <- "x"
	close(p.wsBroadcast)
	p.handleBroadcasts()
	if len(p.wsClients) != 0 {
		t.Fatalf("failed client still registered: %d", len(p.wsClients))
	}
}

// panicMarshalMsg is a broadcast message whose marshal panics.
type panicMarshalMsg struct{}

func (panicMarshalMsg) MarshalJSON() ([]byte, error) { panic("poisoned message") }

// A message that cannot be marshalled (a panic or an error) is dropped and logged once.
// No client is unregistered for it: the healthy client stays registered and receives
// the next good message.
func TestWSBroadcastBadMessageDroppedClientsStayRegistered(t *testing.T) {
	p, client, cleanup := newPanicTestProxy(t)
	defer cleanup()

	var logBuf bytes.Buffer
	prevOut := log.Writer()
	log.SetOutput(&logBuf)
	defer log.SetOutput(prevOut)

	p.wsBroadcast <- panicMarshalMsg{}
	p.wsBroadcast <- make(chan int) // json: unsupported type, an error rather than a panic
	p.wsBroadcast <- map[string]string{"type": "good"}
	close(p.wsBroadcast)
	p.handleBroadcasts()

	if n := strings.Count(logBuf.String(), "dropping WebSocket message"); n != 2 {
		t.Fatalf("dropped-message log lines = %d, want 2 (log %q)", n, logBuf.String())
	}
	p.wsClientsMutex.RLock()
	n := len(p.wsClients)
	p.wsClientsMutex.RUnlock()
	if n != 1 {
		t.Fatalf("after dropping bad messages, %d clients registered, want 1", n)
	}
	_ = client.SetReadDeadline(time.Now().Add(5 * time.Second))
	var got map[string]interface{}
	if err := client.ReadJSON(&got); err != nil {
		t.Fatalf("healthy client did not receive the good message: %v", err)
	}
	if got["type"] != "good" {
		t.Fatalf("healthy client got %v, want the good message", got)
	}
}
