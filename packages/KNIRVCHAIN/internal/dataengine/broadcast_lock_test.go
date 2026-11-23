package dataengine

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"KNIRVCHAIN/internal/safego"
)

// panickingMessage panics while it is marshalled, so a broadcast of it panics
// inside writeToClients, which holds clientsMutex for reading.
type panickingMessage struct{ fired *int32 }

func (p panickingMessage) MarshalJSON() ([]byte, error) {
	atomic.AddInt32(p.fired, 1)
	panic("injected broadcast panic")
}

// A panic inside the broadcast read-locked region must not leave clientsMutex
// read-locked. Otherwise every later writer (registration, unregister, Stop)
// blocks forever after safego recovers the panic. The panic goes through the real
// handleBroadcasts loop, started under safego.Go exactly as Start does.
func TestBroadcastPanicDoesNotLeakClientsReadLock(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := &WebSocketServer{
		clients:   make(map[*websocket.Conn]bool),
		broadcast: make(chan interface{}, 10),
		ctx:       ctx,
		cancel:    cancel,
	}
	upgrader := websocket.Upgrader{}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		s.clientsMutex.Lock()
		s.clients[conn] = true
		s.clientsMutex.Unlock()
		// Keep the registration alive; the test client closes it at the end.
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}))
	defer srv.Close()

	url := "ws" + strings.TrimPrefix(srv.URL, "http")
	client, _, err := websocket.DefaultDialer.Dial(url, nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer client.Close()

	// Wait for the registration to land.
	deadline := time.Now().Add(5 * time.Second)
	for {
		s.clientsMutex.RLock()
		n := len(s.clients)
		s.clientsMutex.RUnlock()
		if n == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("client was not registered")
		}
		time.Sleep(5 * time.Millisecond)
	}

	// Start the broadcast loop as Start does. Its panic is recovered by safego.Go,
	// so the test process survives and the goroutine ends.
	var fired int32
	safego.Go("dataengine.handleBroadcasts", s.handleBroadcasts)
	s.broadcast <- panickingMessage{fired: &fired}
	deadline = time.Now().Add(5 * time.Second)
	for atomic.LoadInt32(&fired) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("broadcast never reached the locked send; test is not exercising the locked region")
		}
		time.Sleep(5 * time.Millisecond)
	}

	// A writer must now acquire clientsMutex promptly.
	acquired := make(chan struct{})
	go func() {
		s.clientsMutex.Lock()
		s.clientsMutex.Unlock()
		close(acquired)
	}()
	select {
	case <-acquired:
	case <-time.After(1 * time.Second):
		t.Fatal("clientsMutex.Lock blocked after the recovered broadcast panic: read lock leaked")
	}
}

// A successful broadcast reaches the registered client.
func TestBroadcastDeliversToClient(t *testing.T) {
	s := &WebSocketServer{clients: make(map[*websocket.Conn]bool)}
	upgrader := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		s.clientsMutex.Lock()
		s.clients[conn] = true
		s.clientsMutex.Unlock()
	}))
	defer srv.Close()

	url := "ws" + strings.TrimPrefix(srv.URL, "http")
	client, _, err := websocket.DefaultDialer.Dial(url, nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer client.Close()

	deadline := time.Now().Add(5 * time.Second)
	for {
		s.clientsMutex.RLock()
		n := len(s.clients)
		s.clientsMutex.RUnlock()
		if n == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("client was not registered")
		}
		time.Sleep(5 * time.Millisecond)
	}

	if failed := s.writeToClients(map[string]string{"type": "ping-test"}); len(failed) != 0 {
		t.Fatalf("unexpected failed clients: %d", len(failed))
	}
	_ = client.SetReadDeadline(time.Now().Add(5 * time.Second))
	var got map[string]interface{}
	if err := client.ReadJSON(&got); err != nil {
		t.Fatalf("read broadcast: %v", err)
	}
	if got["type"] != "ping-test" {
		t.Fatalf("expected broadcast, got %s", mustJSON(got))
	}
}

func mustJSON(v interface{}) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// dialRegisteredClient starts a server that registers each upgraded connection in
// s.clients, dials it, and returns the server-side connection and the client.
func dialRegisteredClient(t *testing.T, s *WebSocketServer) (*websocket.Conn, *websocket.Conn) {
	t.Helper()
	upgrader := websocket.Upgrader{}
	serverConn := make(chan *websocket.Conn, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		s.clientsMutex.Lock()
		s.clients[conn] = true
		s.clientsMutex.Unlock()
		serverConn <- conn
	}))
	t.Cleanup(srv.Close)

	client, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { client.Close() })

	select {
	case conn := <-serverConn:
		return conn, client
	case <-time.After(5 * time.Second):
		t.Fatal("client was not registered")
	}
	return nil, nil
}

// A write that fails must be reported back to the caller, so handleBroadcasts can
// drop the dead client from s.clients. A past write deadline makes WriteJSON fail
// without closing the socket.
func TestWriteToClientsReturnsFailedClient(t *testing.T) {
	s := &WebSocketServer{clients: make(map[*websocket.Conn]bool)}
	conn, _ := dialRegisteredClient(t, s)
	if err := conn.SetWriteDeadline(time.Now().Add(-time.Second)); err != nil {
		t.Fatalf("set write deadline: %v", err)
	}

	failed := s.writeToClients(map[string]string{"type": "fail-test"})
	if len(failed) != 1 || failed[0] != conn {
		t.Fatalf("writeToClients returned %d failed clients, want the one failing client; a dead client would stay registered", len(failed))
	}
}

// A client whose write fails must be closed by writeToClients, not left open.
func TestWriteToClientsClosesFailedClient(t *testing.T) {
	s := &WebSocketServer{clients: make(map[*websocket.Conn]bool)}
	conn, _ := dialRegisteredClient(t, s)
	if err := conn.SetWriteDeadline(time.Now().Add(-time.Second)); err != nil {
		t.Fatalf("set write deadline: %v", err)
	}

	s.writeToClients(map[string]string{"type": "fail-test"})

	// The client is still connected, so an open server socket blocks the read.
	// A closed one returns net.ErrClosed.
	netConn := conn.UnderlyingConn()
	done := make(chan error, 1)
	go func() {
		_, err := netConn.Read(make([]byte, 1))
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, net.ErrClosed) {
			t.Fatalf("failed client was not closed by writeToClients: read err=%v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("failed client stayed open after a failed write")
	}
}
