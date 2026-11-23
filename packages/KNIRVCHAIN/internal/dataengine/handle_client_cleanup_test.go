package dataengine

import (
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// TestHandleClientUnregistersOnDisconnect checks the cleanup that handleClient's
// defer runs when a client disconnects: the client is removed from the registry
// and the handler returns. Losing that defer would leave a dead connection in
// s.clients and leak the goroutine.
func TestHandleClientUnregistersOnDisconnect(t *testing.T) {
	s := &WebSocketServer{clients: make(map[*websocket.Conn]bool)}
	upgrader := websocket.Upgrader{}

	returned := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upgrade: %v", err)
			return
		}
		s.clientsMutex.Lock()
		s.clients[conn] = true
		s.clientsMutex.Unlock()
		s.handleClient(conn) // blocks until the client goes away
		close(returned)
	}))
	defer srv.Close()

	url := "ws" + strings.TrimPrefix(srv.URL, "http")
	client, _, err := websocket.DefaultDialer.Dial(url, nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}

	// Registered while connected.
	waitCount := func(want int) bool {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			s.clientsMutex.RLock()
			n := len(s.clients)
			s.clientsMutex.RUnlock()
			if n == want {
				return true
			}
			time.Sleep(5 * time.Millisecond)
		}
		return false
	}
	if !waitCount(1) {
		t.Fatal("client was not registered while connected")
	}

	if err := client.Close(); err != nil {
		t.Fatalf("client close: %v", err)
	}

	select {
	case <-returned:
	case <-time.After(5 * time.Second):
		t.Fatal("handleClient did not return after the client disconnected")
	}
	if !waitCount(0) {
		t.Fatal("client was not unregistered by handleClient's cleanup defer")
	}
}

// When handleClient returns, it must close the server side of the connection, not
// only unregister it. A dead socket left open leaks a file descriptor per client.
func TestHandleClientClosesConnOnReturn(t *testing.T) {
	s := &WebSocketServer{clients: make(map[*websocket.Conn]bool)}
	upgrader := websocket.Upgrader{}

	serverConn := make(chan *websocket.Conn, 1)
	handlerDone := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		serverConn <- conn
		s.handleClient(conn)
		close(handlerDone)
	}))
	defer srv.Close()

	url := "ws" + strings.TrimPrefix(srv.URL, "http")
	client, _, err := websocket.DefaultDialer.Dial(url, nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	var conn *websocket.Conn
	select {
	case conn = <-serverConn:
	case <-time.After(5 * time.Second):
		t.Fatal("server handler did not start")
	}

	// Ending the client makes handleClient's ReadMessage fail, so handleClient
	// returns. Its defer must then close the underlying socket.
	if err := client.Close(); err != nil {
		t.Fatalf("client close: %v", err)
	}

	// After a close, a raw read on the server socket fails with net.ErrClosed. A
	// connection left open returns io.EOF or a timeout instead. Wait for handleClient
	// to return first: the raw read must not race the handler's close.
	select {
	case <-handlerDone:
	case <-time.After(5 * time.Second):
		t.Fatal("handleClient did not return after the client closed")
	}
	netConn := conn.UnderlyingConn()
	done := make(chan error, 1)
	go func() {
		_, err := netConn.Read(make([]byte, 1))
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, net.ErrClosed) {
			t.Fatalf("server side conn was not closed by handleClient: read err=%v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("server side read did not return; conn was left open")
	}
}

// A ping gets a pong, so the normal message path is still served.
func TestHandleClientServesPingBeforeDisconnect(t *testing.T) {
	s := &WebSocketServer{clients: make(map[*websocket.Conn]bool)}
	upgrader := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		s.handleClient(conn)
	}))
	defer srv.Close()

	url := "ws" + strings.TrimPrefix(srv.URL, "http")
	client, _, err := websocket.DefaultDialer.Dial(url, nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer client.Close()
	if err := client.WriteJSON(map[string]interface{}{"type": "ping"}); err != nil {
		t.Fatalf("write ping: %v", err)
	}
	_ = client.SetReadDeadline(time.Now().Add(5 * time.Second))
	var reply map[string]interface{}
	if err := client.ReadJSON(&reply); err != nil {
		t.Fatalf("read reply: %v", err)
	}
	if reply["type"] != "pong" {
		t.Fatalf("expected pong, got %v", reply)
	}
}
