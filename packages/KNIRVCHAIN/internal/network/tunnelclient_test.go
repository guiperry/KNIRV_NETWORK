package network

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net"
	"strings"
	"testing"
	"time"

	"KNIRVCHAIN/config"
)

func syntheticTunnelServer(t *testing.T, reply ServerMessage, onIdentify func(IdentifyMessage)) (net.Conn, <-chan struct{}) {
	t.Helper()
	serverConn, clientConn := net.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer serverConn.Close()

		var identify IdentifyMessage
		if err := json.NewDecoder(serverConn).Decode(&identify); err != nil {
			return
		}
		if onIdentify != nil {
			onIdentify(identify)
		}
		payload, err := json.Marshal(reply)
		if err != nil {
			return
		}
		if _, err := serverConn.Write(append(payload, '\n')); err != nil {
			return
		}
		reader := bufio.NewReader(serverConn)
		for {
			if _, err := reader.ReadString('\n'); err != nil {
				return
			}
		}
	}()
	return clientConn, done
}

func tunnelClientForTest(cfg *config.TunnelClientConfig, conn net.Conn) *TunnelClientImpl {
	client := NewTunnelClient(cfg, "dev-synthetic", "chain-synthetic", "127.0.0.1", 5050, "dev")
	client.dial = func(network, address string) (net.Conn, error) {
		return conn, nil
	}
	return client
}

func waitForTunnelServerDone(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("synthetic tunnel server did not finish")
	}
}

func TestTunnelClientIDENTIFYSendsExistingGatewayToken(t *testing.T) {
	const syntheticToken = "synthetic-chain-token"
	t.Setenv(tunnelTokenEnv, syntheticToken)

	identifyCh := make(chan IdentifyMessage, 1)
	conn, done := syntheticTunnelServer(t, ServerMessage{Action: "SUCCESS", Message: "identified"}, func(msg IdentifyMessage) {
		identifyCh <- msg
	})
	cfg := &config.TunnelClientConfig{
		ServerAddress:  "127.0.0.1",
		ControlPort:    4001,
		PingInterval:   3600,
		ReconnectDelay: 3600,
	}
	client := tunnelClientForTest(cfg, conn)

	if err := client.Connect(); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer client.Disconnect()

	select {
	case identify := <-identifyCh:
		if identify.Action != "IDENTIFY" {
			t.Fatal("synthetic server did not receive IDENTIFY")
		}
		if identify.Token != "Bearer "+syntheticToken {
			t.Fatal("IDENTIFY did not carry the existing gateway token as a bearer token")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("synthetic server did not receive IDENTIFY")
	}
	if !client.IsConnected() {
		t.Fatal("client did not mark itself connected after SUCCESS")
	}
	client.Disconnect()
	waitForTunnelServerDone(t, done)
}

func TestTunnelClientERRORBackoffAndNotConnected(t *testing.T) {
	const syntheticToken = "synthetic-error-token"
	t.Setenv(tunnelTokenEnv, syntheticToken)

	var logs bytes.Buffer
	originalOutput := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(originalOutput) })

	conn, done := syntheticTunnelServer(t, ServerMessage{
		Action:  "ERROR",
		Message: "authentication failed for Bearer " + syntheticToken,
	}, nil)
	cfg := &config.TunnelClientConfig{
		ServerAddress:  "127.0.0.1",
		ControlPort:    4001,
		PingInterval:   3600,
		ReconnectDelay: 3600,
	}
	client := tunnelClientForTest(cfg, conn)

	err := client.Connect()
	if err == nil {
		t.Fatal("Connect succeeded on ERROR reply")
	}
	if client.IsConnected() {
		t.Fatal("client marked itself connected after ERROR reply")
	}
	client.mutex.Lock()
	count := client.reconnectCount
	client.mutex.Unlock()
	if count != 1 {
		t.Fatalf("reconnect count after ERROR = %d, want 1", count)
	}
	if strings.Contains(logs.String(), syntheticToken) {
		t.Fatal("log output contained the synthetic token")
	}
	if strings.Contains(err.Error(), syntheticToken) {
		t.Fatal("returned error contained the synthetic token")
	}
	if !strings.Contains(logs.String(), "[redacted]") {
		t.Fatal("ERROR log did not redact the token echo")
	}
	client.Disconnect()
	waitForTunnelServerDone(t, done)
}

func TestTunnelClientEmptyTokenFailsBeforeDial(t *testing.T) {
	t.Setenv(tunnelTokenEnv, "")
	dialed := false
	client := NewTunnelClient(&config.TunnelClientConfig{}, "dev-synthetic", "chain-synthetic", "127.0.0.1", 5050, "dev")
	client.dial = func(network, address string) (net.Conn, error) {
		dialed = true
		return nil, io.ErrUnexpectedEOF
	}

	err := client.Connect()
	if err == nil {
		t.Fatal("Connect succeeded without a token")
	}
	if !strings.Contains(err.Error(), tunnelTokenEnv) {
		t.Fatal("empty-token error did not name the operator setting")
	}
	if dialed {
		t.Fatal("client dialed with an empty token")
	}
}

func TestNextReconnectDelayIncreases(t *testing.T) {
	first := nextReconnectDelay(1, 1)
	second := nextReconnectDelay(2, 1)
	third := nextReconnectDelay(3, 1)
	if first != time.Second {
		t.Fatalf("first retry delay = %v, want 1s", first)
	}
	if second <= first || third <= second {
		t.Fatalf("retry delays did not increase: %v, %v, %v", first, second, third)
	}
	if got := nextReconnectDelay(100, 1); got != maxReconnectDelay {
		t.Fatalf("capped retry delay = %v, want %v", got, maxReconnectDelay)
	}
}
