package terminal

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// E17: Publish reaches a subscriber on the server's terminal stream.
func TestPublishReachesSubscriber(t *testing.T) {
	m := NewSessionManager()
	m.Publish("srv", TerminalMessage{Type: "output", Data: "first"})
	sess := m.GetSessionByServer("srv")
	if sess == nil {
		t.Fatal("Publish did not create the server's session")
	}
	ch := sess.Subscribe("c1")
	m.Publish("srv", TerminalMessage{Type: "output", Data: "second"})
	select {
	case msg := <-ch:
		if !strings.Contains(string(msg), "second") {
			t.Fatalf("unexpected message: %s", msg)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no message delivered")
	}
}

// E3: the terminal WebSocket refuses a foreign origin and accepts its own.
func TestTerminalOriginSameOriginOnly(t *testing.T) {
	foreign := httptest.NewRequest("GET", "http://127.0.0.1:9801/api/v1/mcp/servers/x/terminal", nil)
	foreign.Header.Set("Origin", "http://evil.example")
	if sameOrigin(foreign) {
		t.Fatal("foreign origin accepted")
	}
	own := httptest.NewRequest("GET", "http://127.0.0.1:9801/api/v1/mcp/servers/x/terminal", nil)
	own.Header.Set("Origin", "http://127.0.0.1:9801")
	if !sameOrigin(own) {
		t.Fatal("own origin rejected")
	}
}
