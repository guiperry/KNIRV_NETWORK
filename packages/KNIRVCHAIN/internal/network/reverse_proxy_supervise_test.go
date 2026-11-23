package network

import (
	"bytes"
	"encoding/json"
	"log"
	"strings"
	"testing"
	"time"

	"KNIRVCHAIN/internal/safego"
	"github.com/gorilla/websocket"
)

// secretPayloadMsg is a broadcast message that json.Marshal rejects (chan field),
// with a string field carrying a marker that must never reach the drop log.
type secretPayloadMsg struct {
	Secret string
	C      chan int
}

// The broadcast frame must be exactly json.Marshal(msg) followed by a newline
// (the WriteJSON wire format). ReadJSON ignores trailing whitespace, so only a raw
// frame check catches a missing newline.
func TestWireFrameHasTrailingNewline(t *testing.T) {
	p, client, cleanup := newPanicTestProxy(t)
	defer cleanup()
	msg := map[string]string{"type": "good"}
	p.wsBroadcast <- msg
	close(p.wsBroadcast)
	p.handleBroadcasts()
	_ = client.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, raw, err := client.ReadMessage()
	if err != nil {
		t.Fatal(err)
	}
	want, _ := json.Marshal(msg)
	want = append(want, '\n')
	if !bytes.Equal(raw, want) {
		t.Fatalf("frame %q, want %q", raw, want)
	}
}

// A message that fails to marshal is dropped with a log line that names the drop
// but never contains the payload.
func TestBadMessageLogHasNoPayload(t *testing.T) {
	p, _, cleanup := newPanicTestProxy(t)
	defer cleanup()
	var logBuf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logBuf)
	defer log.SetOutput(prev)
	p.wsBroadcast <- secretPayloadMsg{Secret: "SECRET_MARKER_9f3", C: make(chan int)}
	close(p.wsBroadcast)
	p.handleBroadcasts()
	if !strings.Contains(logBuf.String(), "dropping WebSocket message") {
		t.Fatalf("no drop log: %q", logBuf.String())
	}
	if strings.Contains(logBuf.String(), "SECRET_MARKER_9f3") {
		t.Fatalf("drop log leaked payload: %q", logBuf.String())
	}
}

// A nil client makes the write panic inside writeToWSClients, under the read lock.
// The per-client recover absorbs it, so the loop is not restarted. The write lock
// must still be free afterwards, and the loop must keep consuming messages.
func TestHandleBroadcastsNilClientRecoveredPerClientReleasesLock(t *testing.T) {
	p := &GoReverseProxy{
		wsClients:   map[*websocket.Conn]bool{nil: true},
		wsBroadcast: make(chan interface{}, 4),
	}
	done := make(chan struct{})
	go func() {
		safego.Supervise("network.handleBroadcasts", p.handleBroadcasts, safego.SuperviseOpts{
			MinBackoff: time.Millisecond,
			MaxBackoff: time.Millisecond,
			After: func(time.Duration) <-chan time.Time {
				ch := make(chan time.Time, 1)
				ch <- time.Time{}
				return ch
			},
		})
		close(done)
	}()

	drained := func() bool {
		deadline := time.Now().Add(5 * time.Second)
		for len(p.wsBroadcast) > 0 {
			if time.Now().After(deadline) {
				return false
			}
			time.Sleep(time.Millisecond)
		}
		return true
	}

	p.wsBroadcast <- "first"
	if !drained() {
		t.Fatal("first message was not consumed")
	}
	lockFree := make(chan struct{})
	go func() {
		p.wsClientsMutex.Lock()
		p.wsClientsMutex.Unlock()
		close(lockFree)
	}()
	select {
	case <-lockFree:
	case <-time.After(2 * time.Second):
		t.Fatal("wsClientsMutex still held after the panic")
	}

	p.wsClientsMutex.Lock()
	p.wsClients = map[*websocket.Conn]bool{}
	p.wsClientsMutex.Unlock()
	p.wsBroadcast <- "second"
	if !drained() {
		t.Fatal("loop did not consume a message after the restart")
	}
	close(p.wsBroadcast)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("supervised loop did not end after its channel closed")
	}
}
