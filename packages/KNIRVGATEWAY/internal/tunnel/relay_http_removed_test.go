package tunnel

import (
	"bufio"
	"net"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"
)

// TestPublicRelayAnswersNoHTTP proves the raw public relay port no longer serves
// an HTTP response to a request line. The relay is an exception port that must
// carry only its own wire protocol (PORT_EXCEPTIONS.md, allow-list entry
// "tunnel public relay"). A GET line gets the plain-text protocol error instead.
func TestPublicRelayAnswersNoHTTP(t *testing.T) {
	logger := zap.NewNop()
	prl := NewPublicRelayListener(0, NewTunnelManager(logger), &Config{}, logger)
	if err := prl.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = prl.Stop() })

	conn, err := net.DialTimeout("tcp", prl.server.Addr().String(), 5*time.Second)
	if err != nil {
		t.Fatalf("dial relay: %v", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))

	if _, err := conn.Write([]byte("GET / HTTP/1.1\r\nHost: x\r\n\r\n")); err != nil {
		t.Fatalf("write: %v", err)
	}
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil && line == "" {
		t.Fatalf("read: %v", err)
	}
	if strings.HasPrefix(line, "HTTP/") {
		t.Fatalf("public relay answered HTTP: %q", line)
	}
	if !strings.HasPrefix(line, "ERROR:") {
		t.Fatalf("expected protocol error line, got %q", line)
	}
}
