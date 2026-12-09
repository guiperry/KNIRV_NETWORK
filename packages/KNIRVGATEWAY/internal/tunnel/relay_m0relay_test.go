package tunnel

import (
	"bufio"
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"testing"
	"time"

	"go.uber.org/zap"
)

// ---- shared M0 helpers (also used by the overlayed relay_race_test.go) ----

func newTestVerifier(rootPub, bootPub ed25519.PublicKey) StaticKeyVerifier {
	return StaticKeyVerifier{Keys: []ed25519.PublicKey{rootPub, bootPub}, MaxAge: 5 * time.Minute}
}

func setupTunnelManagerWithVerifier(t *testing.T) (*TunnelManager, ed25519.PrivateKey, ed25519.PrivateKey) {
	t.Helper()
	rootPub, rootPriv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatalf("root key: %v", err)
	}
	bootPub, bootPriv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatalf("boot key: %v", err)
	}
	tm := NewTunnelManager(zap.NewNop())
	tm.SetTicketVerifier(newTestVerifier(rootPub, bootPub))
	return tm, rootPriv, bootPriv
}

// relayLineWithTicket builds the first line an external client sends to the
// public relay port: a RelayMessage carrying a valid, root-or-bootnode signed
// single-use gateway challenge ticket for target.
func relayLineWithTicket(t *testing.T, target string, priv ed25519.PrivateKey) []byte {
	t.Helper()
	tk := GatewayChallengeTicket{
		Nonce:        fmt.Sprintf("n-%s-%d", target, time.Now().UnixNano()),
		TargetPeerID: target,
		Issuer:       "root",
		IssuedAt:     time.Now().Unix(),
		ExpiresAt:    time.Now().Add(2 * time.Minute).Unix(),
	}
	tk.Sign(priv)
	b, err := json.Marshal(RelayMessage{TargetPeerID: target, GatewayChallengeTicket: tk})
	if err != nil {
		t.Fatalf("marshal relay message: %v", err)
	}
	return append(b, '\n')
}

func relayLineWithTicketCustom(t *testing.T, target string, priv ed25519.PrivateKey, mutate func(*GatewayChallengeTicket)) []byte {
	t.Helper()
	tk := GatewayChallengeTicket{
		Nonce:        fmt.Sprintf("n-%s-%d", target, time.Now().UnixNano()),
		TargetPeerID: target,
		Issuer:       "root",
		IssuedAt:     time.Now().Unix(),
		ExpiresAt:    time.Now().Add(2 * time.Minute).Unix(),
	}
	if mutate != nil {
		mutate(&tk)
	}
	tk.Sign(priv)
	b, err := json.Marshal(RelayMessage{TargetPeerID: target, GatewayChallengeTicket: tk})
	if err != nil {
		t.Fatalf("marshal relay message: %v", err)
	}
	return append(b, '\n')
}

func startPublicRelay(t *testing.T, tm *TunnelManager) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("relay listen: %v", err)
	}
	prl := &PublicRelayListener{
		port:          ln.Addr().(*net.TCPAddr).Port,
		server:        ln,
		tunnelManager: tm,
		logger:        zap.NewNop(),
		config:        &Config{HTTPAPIPort: 0},
	}
	go prl.acceptConnections()
	t.Cleanup(func() { ln.Close() })
	return ln.Addr().String()
}

// newRelayHarness wires a dev control socket + a dev-side responder that binds
// the relay data connection on RELAY_REQUEST (mirroring knirv-client's tunnel
// bridge), exactly as relay_race_test.go does. Returns the public relay addr.
func newRelayHarness(t *testing.T, tm *TunnelManager, devID string) string {
	t.Helper()
	controlListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("control listen: %v", err)
	}
	defer controlListener.Close()
	gatewayControlCh := make(chan net.Conn, 1)
	go func() {
		conn, err := controlListener.Accept()
		if err == nil {
			gatewayControlCh <- conn
		}
	}()
	devSideControl, err := net.Dial("tcp", controlListener.Addr().String())
	if err != nil {
		t.Fatalf("control dial: %v", err)
	}
	t.Cleanup(func() { devSideControl.Close() })
	gatewaySideControl := <-gatewayControlCh
	t.Cleanup(func() { gatewaySideControl.Close() })
	tm.AddControlSocket(devID, gatewaySideControl)

	relayListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("relay listen: %v", err)
	}
	prl := &PublicRelayListener{
		port:          relayListener.Addr().(*net.TCPAddr).Port,
		server:        relayListener,
		tunnelManager: tm,
		logger:        zap.NewNop(),
		config:        &Config{HTTPAPIPort: 0},
	}
	go prl.acceptConnections()
	t.Cleanup(func() { relayListener.Close() })

	go func() {
		scanner := bufio.NewScanner(devSideControl)
		for scanner.Scan() {
			var msg ControlMessage
			if err := json.Unmarshal(scanner.Bytes(), &msg); err != nil {
				return
			}
			if msg.Action != "RELAY_REQUEST" {
				return
			}
			dataConn, err := net.Dial("tcp", relayListener.Addr().String())
			if err != nil {
				return
			}
			bind, _ := json.Marshal(RelayBindMessage{RelaySessionToken: msg.RelaySessionToken})
			if _, err := dataConn.Write(append(bind, '\n')); err != nil {
				dataConn.Close()
				return
			}
			go func() {
				io.Copy(dataConn, dataConn)
				dataConn.Close()
			}()
			return
		}
	}()

	return relayListener.Addr().String()
}

func readN(t *testing.T, conn net.Conn, n int) []byte {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	got := make([]byte, 0, n)
	buf := make([]byte, 4096)
	for len(got) < n {
		m, err := conn.Read(buf)
		got = append(got, buf[:m]...)
		if err != nil {
			if len(got) >= n {
				break
			}
			t.Fatalf("read: %v (got %d/%d)", err, len(got), n)
		}
	}
	return got
}

func readLine(t *testing.T, conn net.Conn) string {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	br := bufio.NewReader(conn)
	line, err := br.ReadString('\n')
	if err != nil && len(line) == 0 {
		t.Fatalf("readLine: %v", err)
	}
	return line
}

// ---- Q382/Q384 positive: valid root-signed ticket relays end-to-end ----

func TestRelayM0_ValidRootTicketRelays(t *testing.T) {
	tm, rootPriv, _ := setupTunnelManagerWithVerifier(t)
	const devID = "dev-m0-root"
	relayAddr := newRelayHarness(t, tm, devID)

	ext, err := net.Dial("tcp", relayAddr)
	if err != nil {
		t.Fatalf("external dial: %v", err)
	}
	defer ext.Close()

	payload := bytes.Repeat([]byte("abcdefgh"), 512) // 4KB
	line := relayLineWithTicket(t, devID, rootPriv)
	if _, err := ext.Write(append(line, payload...)); err != nil {
		t.Fatalf("external write: %v", err)
	}
	got := readN(t, ext, len(payload))
	if !bytes.Equal(got, payload) {
		t.Fatalf("relayed payload corrupted: got %d bytes, want %d", len(got), len(payload))
	}
}

// Q384: a ticket signed by a promoted bootnode key (not the root) is also accepted.
func TestRelayM0_ValidBootnodeTicketRelays(t *testing.T) {
	tm, _, bootPriv := setupTunnelManagerWithVerifier(t)
	const devID = "dev-m0-boot"
	relayAddr := newRelayHarness(t, tm, devID)

	ext, err := net.Dial("tcp", relayAddr)
	if err != nil {
		t.Fatalf("external dial: %v", err)
	}
	defer ext.Close()

	payload := bytes.Repeat([]byte("01234567"), 512)
	line := relayLineWithTicketCustom(t, devID, bootPriv, func(tk *GatewayChallengeTicket) {
		tk.Issuer = "bootnode"
	})
	if _, err := ext.Write(append(line, payload...)); err != nil {
		t.Fatalf("external write: %v", err)
	}
	got := readN(t, ext, len(payload))
	if !bytes.Equal(got, payload) {
		t.Fatalf("relayed payload corrupted: got %d bytes, want %d", len(got), len(payload))
	}
}

// Q382 fail-closed: the legacy bare-peer-ID line ("Qm...") is rejected.
func TestRelayM0_BarePeerIDRejected(t *testing.T) {
	tm, _, _ := setupTunnelManagerWithVerifier(t)
	relayAddr := startPublicRelay(t, tm)

	ext, err := net.Dial("tcp", relayAddr)
	if err != nil {
		t.Fatalf("external dial: %v", err)
	}
	defer ext.Close()

	if _, err := ext.Write([]byte("QmYwAPJzv5CZsnA625s3Xf2nemtYg1Fe9YDg7xgJXN2Zx\n")); err != nil {
		t.Fatalf("write: %v", err)
	}
	line := readLine(t, ext)
	if !bytes.HasPrefix([]byte(line), []byte("ERROR")) {
		t.Fatalf("bare peer ID not rejected, got: %q", line)
	}
}

// Q382 fail-closed: a JSON RelayMessage with NO ticket is rejected.
func TestRelayM0_MissingTicketRejected(t *testing.T) {
	tm, _, _ := setupTunnelManagerWithVerifier(t)
	relayAddr := startPublicRelay(t, tm)

	ext, err := net.Dial("tcp", relayAddr)
	if err != nil {
		t.Fatalf("external dial: %v", err)
	}
	defer ext.Close()

	msg, _ := json.Marshal(RelayMessage{TargetPeerID: "dev-x"})
	if _, err := ext.Write(append(msg, '\n')); err != nil {
		t.Fatalf("write: %v", err)
	}
	line := readLine(t, ext)
	if !bytes.HasPrefix([]byte(line), []byte("ERROR")) {
		t.Fatalf("missing ticket not rejected, got: %q", line)
	}
}

// Q384: a ticket whose signature does not verify (signed by an untrusted key)
// is rejected.
func TestRelayM0_InvalidSignatureRejected(t *testing.T) {
	tm, _, _ := setupTunnelManagerWithVerifier(t)
	relayAddr := startPublicRelay(t, tm)

	_, badPriv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatalf("bad key: %v", err)
	}

	ext, err := net.Dial("tcp", relayAddr)
	if err != nil {
		t.Fatalf("external dial: %v", err)
	}
	defer ext.Close()

	// Signed by a key that is NOT in the trusted set (root/bootnode).
	line := relayLineWithTicketCustom(t, "dev-x", badPriv, nil)
	if _, err := ext.Write(line); err != nil {
		t.Fatalf("write: %v", err)
	}
	got := readLine(t, ext)
	if !bytes.HasPrefix([]byte(got), []byte("ERROR")) {
		t.Fatalf("invalid signature not rejected, got: %q", got)
	}
}

// Q382 single-use: a ticket nonce cannot be replayed. The first connection
// relays successfully (a dev is present), proving the ticket is consumed; a
// second connection presenting the SAME ticket is rejected.
func TestRelayM0_ReusedTicketRejected(t *testing.T) {
	tm, rootPriv, _ := setupTunnelManagerWithVerifier(t)
	const devID = "dev-m0-replay"
	relayAddr := newRelayHarness(t, tm, devID)

	mk := func() []byte {
		return relayLineWithTicketCustom(t, devID, rootPriv, func(tk *GatewayChallengeTicket) {
			tk.Nonce = "replay-fixed-nonce"
		})
	}

	// First use: relay should succeed (dev echoes the payload back).
	ext1, err := net.Dial("tcp", relayAddr)
	if err != nil {
		t.Fatalf("external dial1: %v", err)
	}
	defer ext1.Close()
	payload := bytes.Repeat([]byte("z"), 1024)
	if _, err := ext1.Write(append(mk(), payload...)); err != nil {
		t.Fatalf("write1: %v", err)
	}
	got1 := readN(t, ext1, len(payload))
	if !bytes.Equal(got1, payload) {
		t.Fatalf("first relay corrupted: got %d bytes, want %d", len(got1), len(payload))
	}

	// Second use: same ticket nonce -> rejected at the ticket gate.
	ext2, err := net.Dial("tcp", relayAddr)
	if err != nil {
		t.Fatalf("external dial2: %v", err)
	}
	defer ext2.Close()
	if _, err := ext2.Write(mk()); err != nil {
		t.Fatalf("write2: %v", err)
	}
	got := readLine(t, ext2)
	if !bytes.HasPrefix([]byte(got), []byte("ERROR")) {
		t.Fatalf("reused ticket not rejected, got: %q", got)
	}
}

// Q384: an expired ticket is rejected.
func TestRelayM0_ExpiredTicketRejected(t *testing.T) {
	tm, rootPriv, _ := setupTunnelManagerWithVerifier(t)
	relayAddr := startPublicRelay(t, tm)

	ext, err := net.Dial("tcp", relayAddr)
	if err != nil {
		t.Fatalf("external dial: %v", err)
	}
	defer ext.Close()

	line := relayLineWithTicketCustom(t, "dev-x", rootPriv, func(tk *GatewayChallengeTicket) {
		tk.ExpiresAt = time.Now().Add(-10 * time.Second).Unix()
	})
	if _, err := ext.Write(line); err != nil {
		t.Fatalf("write: %v", err)
	}
	got := readLine(t, ext)
	if !bytes.HasPrefix([]byte(got), []byte("ERROR")) {
		t.Fatalf("expired ticket not rejected, got: %q", got)
	}
}

// Q382 fail-closed: with no ticket verifier configured, all relays are refused.
func TestRelayM0_NoVerifierFailClosed(t *testing.T) {
	tm := NewTunnelManager(zap.NewNop()) // no SetTicketVerifier
	relayAddr := startPublicRelay(t, tm)

	ext, err := net.Dial("tcp", relayAddr)
	if err != nil {
		t.Fatalf("external dial: %v", err)
	}
	defer ext.Close()

	msg, _ := json.Marshal(RelayMessage{TargetPeerID: "dev-x"})
	if _, err := ext.Write(append(msg, '\n')); err != nil {
		t.Fatalf("write: %v", err)
	}
	got := readLine(t, ext)
	if !bytes.HasPrefix([]byte(got), []byte("ERROR")) {
		t.Fatalf("no-verifier not fail-closed, got: %q", got)
	}
}
