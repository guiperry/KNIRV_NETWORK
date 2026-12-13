package tunnel

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/guiperry/knirv-sdk-go/signing"
)

// T-232 E1 (card T-321), library level: a synthetic root mints a ticket exactly as
// ORA IssueSpendTicket does (SDK canonical record; the relay scope, audience
// "gateway", the holder the client presented), the SDK relay client (I2) presents
// it to a REAL public relay listener on loopback, and bytes reach a loopback dev
// tunnel. "Relay works by default" is claimed only after the process-level E1.
//
// Synthetic keys only (rgtKey, deterministic, test-only). No file, env or live key.

const e2eDev = "dev-e2e"

// e2eMint is the root's side: it signs a relay ticket for holderHex with the
// synthetic root key signing as ORA does. mut changes one field of the body.
func e2eMint(t *testing.T, rootPriv []byte, id, holderHex string, mut func(*signing.ResourceTicket)) signing.ResourceTicketRecord {
	t.Helper()
	base := raBase(id)
	base.HolderPubKey = holderHex
	if mut != nil {
		mut(&base)
	}
	return rgtSign(t, rootPriv, time.Now(), base)
}

// e2eIssuer returns the ticketFn a production I1 client would be: it mints for the
// holder key the client presents. It records every holder it was asked for.
func e2eIssuer(t *testing.T, rootPriv []byte, id string, held *[]string) e2eTicketFn {
	t.Helper()
	return func(_ context.Context, holderHex, _ string) (signing.ResourceTicketRecord, error) {
		if held != nil {
			*held = append(*held, holderHex)
		}
		return e2eMint(t, rootPriv, id, holderHex, nil), nil
	}
}

// e2eRelay installs the production-shaped gate (synthetic root) and a registered,
// echoing dev, and returns the real relay listener address and the gate.
func e2eRelay(t *testing.T) (string, *TunnelManager, *ResourceTicketGate) {
	t.Helper()
	tm := newTestTunnelManager(t)
	g := raNewGate(t, tm)
	return newRelayHarness(t, tm, e2eDev), tm, g
}

func e2eEcho(t *testing.T, c net.Conn, payload []byte) []byte {
	t.Helper()
	if _, err := c.Write(payload); err != nil {
		t.Fatal(err)
	}
	return readN(t, c, len(payload))
}

// POSITIVE: the SDK client, a root-minted ticket for the client's own holder key,
// a real relay, a loopback dev. Bytes round-trip, exactly one use is consumed and
// nothing is charged (relay cost 0).
func TestRelayE2EAdmitsSDKClient(t *testing.T) {
	addr, _, g := e2eRelay(t)
	var held []string
	c, err := e2eDial(context.Background(), addr, e2eDev, e2eIssuer(t, raRootPriv(), "tkt-e2e-ok", &held))
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer c.Close()
	payload := bytes.Repeat([]byte("e2e-relay-"), 400)
	if got := e2eEcho(t, c, payload); !bytes.Equal(got, payload) {
		t.Fatalf("relayed payload corrupted: got %d bytes, want %d", len(got), len(payload))
	}
	if len(held) != 1 || len(held[0]) != 66 {
		t.Fatalf("ticketFn must be asked once for a 33-byte compressed holder key (66 hex), got %v", held)
	}
	if u := raUsed(g, "tkt-e2e-ok"); u.uses != 1 || u.spent != 0 {
		t.Fatalf("uses=%d spent=%d, want 1 and 0", u.uses, u.spent)
	}
}

// The holder key is per session and memory only: two dials present two keys.
func TestRelayE2EHolderKeyIsPerSession(t *testing.T) {
	var held []string
	for _, id := range []string{"tkt-e2e-s1", "tkt-e2e-s2"} {
		// The test dev answers ONE relay request (newRelayHarness), so each session gets its own relay.
		addr, _, _ := e2eRelay(t)
		c, err := e2eDial(context.Background(), addr, e2eDev, e2eIssuer(t, raRootPriv(), id, &held))
		if err != nil {
			t.Fatal(err)
		}
		_ = e2eEcho(t, c, []byte("ping-ping"))
		c.Close()
	}
	if len(held) != 2 || held[0] == held[1] {
		t.Fatalf("two sessions must present two different holder keys, got %v", held)
	}
}

// refused dials one refusal case and asserts the relay answered the refusal line,
// the echoing dev saw no byte and the gate recorded nothing for the ticket.
func e2eRefused(t *testing.T, name string, fn func(g *ResourceTicketGate) e2eTicketFn, ticketID string) {
	t.Helper()
	addr, _, g := e2eRelay(t)
	c, err := e2eDial(context.Background(), addr, e2eDev, fn(g))
	if err != nil {
		// A client that refuses locally (no ticket) never reaches the relay: fine,
		// and then the dev saw nothing by construction.
		return
	}
	defer c.Close()
	_, _ = c.Write(raPayload)
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	got, _ := io.ReadAll(c)
	if !strings.Contains(string(got), raRefused) {
		t.Fatalf("%s: want %q, got %q", name, raRefused, got)
	}
	if bytes.Contains(got, raPayload[:14]) {
		t.Fatalf("%s: the payload was relayed past a refusal", name)
	}
	if ticketID != "" {
		if u := raUsed(g, ticketID); u.uses != 0 {
			t.Fatalf("%s: a refused ticket burned a use (%d)", name, u.uses)
		}
	}
}

// A ticket bound to ANOTHER holder key: the client's proof does not match the ticket.
func TestRelayE2ERefusesTicketForOtherHolder(t *testing.T) {
	_, otherHex := rgtHolder(t)
	e2eRefused(t, "other holder", func(*ResourceTicketGate) e2eTicketFn {
		return func(context.Context, string, string) (signing.ResourceTicketRecord, error) {
			return e2eMint(t, raRootPriv(), "tkt-e2e-oh", otherHex, nil), nil
		}
	}, "tkt-e2e-oh")
}

// A ticket signed by a key that is not a trusted root.
func TestRelayE2ERefusesForeignSignedTicket(t *testing.T) {
	e2eRefused(t, "foreign root", func(*ResourceTicketGate) e2eTicketFn {
		return e2eIssuer(t, rgtKey(0x66), "tkt-e2e-fr", nil)
	}, "tkt-e2e-fr")
}

// A ticket for another audience, and a ticket for another resource.
func TestRelayE2ERefusesWrongAudienceAndResource(t *testing.T) {
	for _, c := range []struct {
		name string
		mut  func(*signing.ResourceTicket)
	}{
		{"audience", func(b *signing.ResourceTicket) { b.Audience = "someone-else" }},
		{"resource", func(b *signing.ResourceTicket) { b.Resource = "knirv://gateway/other" }},
	} {
		c := c
		e2eRefused(t, c.name, func(*ResourceTicketGate) e2eTicketFn {
			return func(_ context.Context, h, _ string) (signing.ResourceTicketRecord, error) {
				return e2eMint(t, raRootPriv(), "tkt-e2e-"+c.name, h, c.mut), nil
			}
		}, "tkt-e2e-"+c.name)
	}
}

// The same minted ticket cannot open a second relay. This test claims only
// "refused": the second session makes a NEW per-session holder key, so the gate may
// refuse on the holder mismatch before it reaches the used-ticket check. Replay by the
// SAME holder (the used-ticket set) is covered at the tunnel level by relay_admit_test.go
// (TestRelayResourceFailedRelayStillConsumedAUseThenReplayRefused and its neighbours).
func TestRelayE2ESecondOpenOfSameTicketRefused(t *testing.T) {
	addr, _, g := e2eRelay(t)
	var first signing.ResourceTicketRecord
	minted := false
	issue := func(_ context.Context, h, _ string) (signing.ResourceTicketRecord, error) {
		if !minted {
			first = e2eMint(t, raRootPriv(), "tkt-e2e-rp", h, nil)
			minted = true
		}
		return first, nil
	}
	c1, err := e2eDial(context.Background(), addr, e2eDev, issue)
	if err != nil {
		t.Fatal(err)
	}
	_ = e2eEcho(t, c1, []byte("first-open"))
	c1.Close()
	c2, err := e2eDial(context.Background(), addr, e2eDev, issue)
	if err != nil {
		return
	}
	defer c2.Close()
	_, _ = c2.Write(raPayload)
	_ = c2.SetReadDeadline(time.Now().Add(5 * time.Second))
	got, _ := io.ReadAll(c2)
	if !strings.Contains(string(got), raRefused) || bytes.Contains(got, raPayload[:14]) {
		t.Fatalf("a second open of the same ticket must be refused and not relayed, got %q", got)
	}
	if u := raUsed(g, "tkt-e2e-rp"); u.uses != 1 {
		t.Fatalf("uses = %d, want 1", u.uses)
	}
}

// No gate on the node (no root key): the SDK client gets the honest refusal and the
// dev sees nothing. This is today's production state until A1 values / W6 land.
func TestRelayE2ENoGateRefusesWithHonestMessage(t *testing.T) {
	tm := newTestTunnelManager(t)
	addr := newRelayHarness(t, tm, e2eDev)
	c, err := e2eDial(context.Background(), addr, e2eDev, e2eIssuer(t, raRootPriv(), "tkt-e2e-ng", nil))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_, _ = c.Write(raPayload)
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	got, _ := io.ReadAll(c)
	if !strings.Contains(string(got), raUnavailable) || bytes.Contains(got, raPayload[:14]) {
		t.Fatalf("want %q and no relay, got %q", raUnavailable, got)
	}
}

// A ticketFn failure: Dial returns the error and writes nothing to the gateway.
func TestRelayE2ETicketFnErrorWritesNothing(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	// The client may fail on the ticket BEFORE it connects (I2 order: key, ticketFn,
	// then dial) or after: the test passes in both orders. No accept ever happening
	// is "0 bytes", so Accept has a deadline and a timeout is a pass.
	_ = ln.(*net.TCPListener).SetDeadline(time.Now().Add(800 * time.Millisecond))
	seen := make(chan int, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			seen <- 0
			return
		}
		defer c.Close()
		_ = c.SetReadDeadline(time.Now().Add(800 * time.Millisecond))
		b, _ := io.ReadAll(c)
		seen <- len(b)
	}()
	boom := errors.New("issuer down")
	c, err := e2eDial(context.Background(), ln.Addr().String(), e2eDev,
		func(context.Context, string, string) (signing.ResourceTicketRecord, error) {
			return signing.ResourceTicketRecord{}, boom
		})
	if err == nil {
		c.Close()
		t.Fatal("Dial must fail when the ticket cannot be obtained")
	}
	if n := <-seen; n > 0 {
		t.Fatalf("Dial wrote %d bytes to the gateway before it had a ticket", n)
	}
}

// WIRE: the first line the SDK client writes. It carries the ticket, the connection
// id and the holder proof, never the removed legacy field, and the private holder
// key is nowhere in it. The proof is verified by the gate's own verifier.
func TestRelayE2EFirstLineShape(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	_ = ln.(*net.TCPListener).SetDeadline(time.Now().Add(5 * time.Second)) // a failed Dial must fail the test, not hang it
	lineCh := make(chan string, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			lineCh <- ""
			return
		}
		defer c.Close()
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second)) // a client that connects and writes nothing must not hang the test
		l, _ := bufio.NewReader(c).ReadString('\n')
		lineCh <- l
	}()
	var holder string
	c, err := e2eDial(context.Background(), ln.Addr().String(), e2eDev,
		func(_ context.Context, h, _ string) (signing.ResourceTicketRecord, error) {
			holder = h
			return e2eMint(t, raRootPriv(), "tkt-e2e-wire", h, nil), nil
		})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	line := <-lineCh
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(line), &raw); err != nil {
		t.Fatalf("first line is not JSON: %v (%q)", err, line)
	}
	if _, ok := raw["gatewayChallengeTicket"]; ok {
		t.Fatal("the client wrote the removed legacy gatewayChallengeTicket field")
	}
	if strings.Contains(strings.ToLower(line), "gatewaychallenge") {
		t.Fatal("legacy field name present in the first line")
	}
	var msg RelayMessage
	if err := json.Unmarshal([]byte(line), &msg); err != nil || msg.TargetPeerID != e2eDev || msg.ResourceAuth == nil {
		t.Fatalf("bad relay message: %v %+v", err, msg)
	}
	a := msg.ResourceAuth
	if a.HolderProof == nil || a.HolderProof.Nonce == "" {
		t.Fatal("the first line carries no holder proof")
	}
	if a.ConnectionID != rgtConn {
		t.Fatalf("connectionId = %q, want the ticket's %q", a.ConnectionID, rgtConn)
	}
	// The gate's verifier accepts the client's proof for the client's own key.
	g, err := NewResourceTicketGate(rgtChain, [][]byte{rgtRootPub(t, raRootPriv())}, 0)
	if err != nil {
		t.Fatal(err)
	}
	proof := &HolderProof{Nonce: a.HolderProof.Nonce, Signed: a.HolderProof.Signed}
	if err := g.Admit(a.Ticket, raAdm.Resource, raAdm.Action, raAdm.Audience, a.ConnectionID, time.Now(), proof); err != nil {
		t.Fatalf("the gate refused the SDK client's own first line: %v (holder %s)", err, holder[:8])
	}
}
