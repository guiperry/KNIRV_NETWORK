package dataengine

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// T-214 F6: one writer per connection. A connection is written by its handler
// (here: pong replies) and by the broadcast loop at the same time; gorilla
// allows one concurrent writer. With the per-connection write lock every write
// is serialized: no concurrent-write panic, no data race, and the client gets
// every message.
func TestOneWriterPerConnHandlerRepliesAndBroadcast(t *testing.T) {
	s := NewWebSocketServer(WebSocketConfig{}, nil)
	defer s.cancel()
	conn, client := dialRegisteredClient(t, s)

	const rounds = 500
	const want = 2 * rounds
	received := make(chan int, 1)
	go func() {
		n := 0
		_ = client.SetReadDeadline(time.Now().Add(30 * time.Second))
		for n < want {
			if _, _, err := client.ReadMessage(); err != nil {
				break
			}
			n++
		}
		received <- n
	}()

	var panics, failed atomic.Int64
	var wg sync.WaitGroup
	start := make(chan struct{})
	wg.Add(2)
	go func() { // the broadcast loop's write path
		defer wg.Done()
		defer func() {
			if r := recover(); r != nil {
				panics.Add(1)
			}
		}()
		<-start
		for i := 0; i < rounds; i++ {
			failed.Add(int64(len(s.writeToClients(map[string]interface{}{"type": "broadcast", "i": i}))))
		}
	}()
	go func() { // the handler's reply path
		defer wg.Done()
		defer func() {
			if r := recover(); r != nil {
				panics.Add(1)
			}
		}()
		<-start
		for i := 0; i < rounds; i++ {
			s.handleClientMessage(conn, map[string]interface{}{"type": "ping"})
		}
	}()
	close(start)
	wg.Wait()

	if p, f := panics.Load(), failed.Load(); p != 0 || f != 0 {
		t.Fatalf("one writer per connection broken: %d concurrent-write panics, %d failed broadcast writes", p, f)
	}
	if n := <-received; n != want {
		t.Fatalf("client received %d of %d messages", n, want)
	}
}

// The write lock of an unregistered connection is dropped (no leak per
// connection).
func TestWriteLockDroppedWithFailedClient(t *testing.T) {
	s := NewWebSocketServer(WebSocketConfig{}, nil)
	defer s.cancel()
	conn, _ := dialRegisteredClient(t, s)

	if err := s.writeJSON(conn, map[string]interface{}{"type": "hello"}); err != nil {
		t.Fatalf("write: %v", err)
	}
	if _, ok := s.writeLocks.Load(conn); !ok {
		t.Fatal("no write lock after a write")
	}
	// A past write deadline makes the broadcast write fail without closing the
	// socket; handleBroadcasts then unregisters the client.
	if err := conn.SetWriteDeadline(time.Now().Add(-time.Second)); err != nil {
		t.Fatalf("set deadline: %v", err)
	}
	go s.handleBroadcasts()
	s.broadcast <- map[string]interface{}{"type": "broadcast"}

	deadline := time.Now().Add(5 * time.Second)
	for {
		s.clientsMutex.RLock()
		_, registered := s.clients[conn]
		s.clientsMutex.RUnlock()
		_, locked := s.writeLocks.Load(conn)
		if !registered && !locked {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("failed client: registered=%v, write lock kept=%v; want both false", registered, locked)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
