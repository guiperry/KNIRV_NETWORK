package network

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// T-214 F6: one writer per connection. The client handler's reader loop writes
// "subscribed" replies while the broadcast path writes the same connection;
// gorilla allows one concurrent writer. With the per-connection write lock
// both are serialized: no concurrent-write panic, no data race, and the client
// gets every reply and every broadcast.
func TestWSOneWriterPerConnRepliesAndBroadcast(t *testing.T) {
	p := &GoReverseProxy{
		wsClients:   make(map[*websocket.Conn]bool),
		wsBroadcast: make(chan interface{}, 10),
	}
	srv := httptest.NewServer(http.HandlerFunc(p.handleWebSocket))
	defer srv.Close()

	client, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer client.Close()

	deadline := time.Now().Add(5 * time.Second)
	for {
		p.wsClientsMutex.RLock()
		n := len(p.wsClients)
		p.wsClientsMutex.RUnlock()
		if n == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("client was not registered")
		}
		time.Sleep(5 * time.Millisecond)
	}

	const rounds = 500
	const want = 2 * rounds
	received := make(chan [2]int, 1)
	go func() {
		var replies, broadcasts int
		_ = client.SetReadDeadline(time.Now().Add(30 * time.Second))
		for replies+broadcasts < want {
			_, raw, err := client.ReadMessage()
			if err != nil {
				break
			}
			var m map[string]interface{}
			if json.Unmarshal(raw, &m) != nil {
				break
			}
			switch m["type"] {
			case "subscribed":
				replies++
			case "broadcast":
				broadcasts++
			}
		}
		received <- [2]int{replies, broadcasts}
	}()

	// The client asks for rounds replies (one writer: this goroutine) while
	// the broadcast path writes rounds messages to the same server connection.
	sent := make(chan error, 1)
	go func() {
		for i := 0; i < rounds; i++ {
			if err := client.WriteJSON(map[string]interface{}{"type": "subscribe", "topic": "t214"}); err != nil {
				sent <- err
				return
			}
		}
		sent <- nil
	}()
	failed := 0
	for i := 0; i < rounds; i++ {
		failed += len(p.writeToWSClients(map[string]interface{}{"type": "broadcast", "i": i}))
	}
	if err := <-sent; err != nil {
		t.Fatalf("client send: %v", err)
	}
	if failed != 0 {
		t.Fatalf("one writer per connection broken: %d failed broadcast writes", failed)
	}
	if got := <-received; got != [2]int{rounds, rounds} {
		t.Fatalf("client received %d of %d replies and %d of %d broadcasts", got[0], rounds, got[1], rounds)
	}
}
