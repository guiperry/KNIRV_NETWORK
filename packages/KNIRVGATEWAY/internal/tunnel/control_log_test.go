package tunnel

import (
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func TestControlParseErrorLogsOnlySanitizedSummary(t *testing.T) {
	core, logs := observer.New(zap.ErrorLevel)
	logger := zap.New(core)
	registry := NewRegistryManager(logger)
	tunnelManager := NewTunnelManager(logger)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("loopback control listen: %v", err)
	}
	cl := NewControlListener(0, registry, tunnelManager, &Config{
		HTTPAPIPort:         13000,
		ControlListenerPort: 13003,
		PublicRelayPort:     13004,
		ServerPublicHost:    "gw.test",
	}, logger)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go cl.handleConnection(conn)
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Error("control accept loop did not stop")
		}
	})

	conn, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatalf("dial loopback control: %v", err)
	}
	defer conn.Close()

	payload := `{"action":"IDENTIFY","token":"Bearer SYNTHETIC-TOKEN-MARKER-123"`
	if _, err := conn.Write(append([]byte(payload), '\n')); err != nil {
		t.Fatalf("write malformed IDENTIFY: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for logs.FilterMessage("Error parsing message").Len() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	entries := logs.FilterMessage("Error parsing message").All()
	if len(entries) != 1 {
		t.Fatalf("parse-error log entries = %d, want 1", len(entries))
	}

	var gotLength, gotError bool
	for _, field := range entries[0].Context {
		if field.Key == "data" {
			t.Fatalf("parse-error log still contains the raw payload: %+v", field.Interface)
		}
		if field.Key == "payloadBytes" {
			gotLength = true
			if field.Integer != int64(len(payload)) {
				t.Fatalf("payloadBytes = %d, want %d", field.Integer, len(payload))
			}
		}
		if field.Key == "error" {
			gotError = true
		}
	}
	if !gotLength || !gotError {
		t.Fatalf("parse-error log fields = %+v, want payloadBytes and error", entries[0].Context)
	}
	for _, entry := range logs.All() {
		text := entry.Message
		for _, field := range entry.Context {
			text += " " + fmt.Sprint(field.Interface)
		}
		if strings.Contains(text, "SYNTHETIC-TOKEN-MARKER-123") || strings.Contains(text, "Bearer ") {
			t.Fatalf("parse-error log leaked the token: %s", text)
		}
	}
}
