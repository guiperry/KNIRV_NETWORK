package dht

// Self-certifying directory tests (DIRECT_DHT_selfcert, scratch r2). Resource IDs are
// "<owner-address>/<name>". Loopback only; no bootstrap, no registry, no relay.

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"sync/atomic"
	"testing"
	"time"

	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
	libp2p "github.com/libp2p/go-libp2p"
	dht "github.com/libp2p/go-libp2p-kad-dht"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
)

const m5Chain = "knirv-m5-dht-test"

type m5Node struct {
	h   host.Host
	kad *dht.IpfsDHT
	dir *Directory
}

// randomPrivateKey returns 32 random bytes for use as a secp256k1 scalar in tests.
func randomPrivateKey() ([]byte, error) {
	k := make([]byte, 32)
	_, err := rand.Read(k)
	return k, err
}

func m5NewNode(t *testing.T) *m5Node {
	t.Helper()
	ctx := context.Background()
	h, err := libp2p.New(
		libp2p.ListenAddrStrings("/ip4/127.0.0.1/tcp/0"),
		libp2p.DisableRelay(),
	)
	if err != nil {
		t.Fatalf("host: %v", err)
	}
	kad, err := dht.New(ctx, h, dht.Mode(dht.ModeServer))
	if err != nil {
		_ = h.Close()
		t.Fatalf("dht: %v", err)
	}
	n := &m5Node{h: h, kad: kad, dir: NewDirectory(h, kad, m5Chain)}
	t.Cleanup(func() { _ = kad.Close(); _ = h.Close() })
	return n
}

// m5Mesh starts n loopback nodes, connects every pair, and waits until each routing
// table knows the others.
func m5Mesh(t *testing.T, n int) []*m5Node {
	t.Helper()
	nodes := make([]*m5Node, n)
	for i := range nodes {
		nodes[i] = m5NewNode(t)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// Dial each pair in one direction only (lower index to higher). Dialing both ways at
	// once is a simultaneous open, which the TLS handshake rejects as "unexpected handshake
	// message ... clientHelloMsg". Connect returns only once the connection is up, so
	// there is no sleep here; a pair the host already holds returns at once.
	for i := range nodes {
		for j := i + 1; j < len(nodes); j++ {
			if err := nodes[i].h.Connect(ctx, peer.AddrInfo{ID: nodes[j].h.ID(), Addrs: nodes[j].h.Addrs()}); err != nil {
				t.Fatalf("connect %d->%d: %v", i, j, err)
			}
			if nodes[i].h.Network().Connectedness(nodes[j].h.ID()) != network.Connected {
				t.Fatalf("connect %d->%d: not connected after Connect returned", i, j)
			}
		}
	}
	deadline := time.Now().Add(20 * time.Second)
	for _, nd := range nodes {
		for nd.kad.RoutingTable().Size() < n-1 {
			if time.Now().After(deadline) {
				t.Fatalf("routing table not populated: size=%d want %d", nd.kad.RoutingTable().Size(), n-1)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	return nodes
}

func m5Key(t *testing.T) []byte {
	t.Helper()
	k, err := randomPrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// m5OwnedID returns the self-certifying resource ID for key and name.
func m5OwnedID(t *testing.T, key []byte, name string) string {
	t.Helper()
	id, err := ResourceIDFor(key, name)
	if err != nil {
		t.Fatalf("resource id: %v", err)
	}
	return id
}

// m5Terms are the offer terms the M5 tests sign with: no price and a fixed payout address.
func m5Terms() DirectoryTerms {
	return DirectoryTerms{PriceUSDMicro: 0, PayoutAddress: "knirv1m5testpayout"}
}

// m5Hostile makes n answer every directory request with raw and then close, and
// announces resourceID from n so a client's provider walk reaches it. It returns a
// counter of the requests served, so a test can prove the hostile record was fetched.
func m5Hostile(t *testing.T, n *m5Node, resourceID string, raw []byte) *atomic.Int64 {
	t.Helper()
	var served atomic.Int64
	n.h.SetStreamHandler(DirectoryProtocolID, func(s network.Stream) {
		defer s.Close()
		served.Add(1)
		_, _ = s.Write(raw)
	})
	c, err := createCIDFromServiceID(resourceID)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := n.kad.Provide(ctx, c, true); err != nil {
		t.Fatalf("hostile provide: %v", err)
	}
	return &served
}

// Rule (a1): a record signed by the owner under its own ID verifies, and the signer
// is the owner address carried in that ID.
func TestM5DirectoryRecordSignedAndVerified(t *testing.T) {
	now := time.Now()
	key := m5Key(t)
	id := m5OwnedID(t, key, "a1")
	rec, err := SignDirectoryRecord(key, m5Chain, id, []string{"/ip4/127.0.0.1/tcp/4001"}, 1, now.Add(time.Hour), m5Terms())
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	owner, err := VerifyDirectoryRecord(rec, m5Chain, now)
	if err != nil || owner == "" || owner != rec.Signature.Address {
		t.Fatalf("verify: owner=%q err=%v", owner, err)
	}
}

// Rule (a2): changing any signed field (gateway list, sequence) breaks the signature.
func TestM5DirectoryRecordTamperRejected(t *testing.T) {
	now := time.Now()
	key := m5Key(t)
	rec, err := SignDirectoryRecord(key, m5Chain, m5OwnedID(t, key, "a2"), []string{"/ip4/127.0.0.1/tcp/4001"}, 1, now.Add(time.Hour), m5Terms())
	if err != nil {
		t.Fatal(err)
	}
	swapped := rec
	swapped.Gateways = []string{"/ip4/127.0.0.1/tcp/6666"}
	if _, err := VerifyDirectoryRecord(swapped, m5Chain, now); !errors.Is(err, ErrRecordSignature) {
		t.Fatalf("swapped gateway: err=%v want ErrRecordSignature", err)
	}
	bumped := rec
	bumped.Seq = 99
	if _, err := VerifyDirectoryRecord(bumped, m5Chain, now); !errors.Is(err, ErrRecordSignature) {
		t.Fatalf("bumped seq: err=%v want ErrRecordSignature", err)
	}
	if _, err := VerifyDirectoryRecord(rec, "other-chain", now); !errors.Is(err, ErrRecordSignature) {
		t.Fatalf("wrong chain: err=%v want ErrRecordSignature", err)
	}
}

// Rule (a2b): rewriting Signature.Address (outside the signed envelope) to the owner's
// address does not help: the address must match the address derived from the public key.
func TestM5DirectoryRecordAddressFieldMustMatchKey(t *testing.T) {
	now := time.Now()
	ownerKey := m5Key(t)
	attackerKey := m5Key(t)
	ownerID := m5OwnedID(t, ownerKey, "a2b")
	forged, err := SignDirectoryRecord(attackerKey, m5Chain, ownerID, []string{"/ip4/127.0.0.1/tcp/666"}, 9, now.Add(time.Hour), m5Terms())
	if err != nil {
		t.Fatal(err)
	}
	owner, err := SignDirectoryRecord(ownerKey, m5Chain, ownerID, []string{"/ip4/127.0.0.1/tcp/1"}, 1, now.Add(time.Hour), m5Terms())
	if err != nil {
		t.Fatal(err)
	}
	forged.Signature.Address = owner.Signature.Address
	if _, err := VerifyDirectoryRecord(forged, m5Chain, now); !errors.Is(err, ErrRecordSignature) {
		t.Fatalf("spoofed Address field: err=%v want ErrRecordSignature", err)
	}
}

// Rule (a3): a record past its validity window is rejected as expired.
func TestM5DirectoryRecordExpiryEnforced(t *testing.T) {
	now := time.Now()
	key := m5Key(t)
	rec, err := SignDirectoryRecord(key, m5Chain, m5OwnedID(t, key, "a3"), []string{"/ip4/127.0.0.1/tcp/4001"}, 1, now.Add(time.Hour), m5Terms())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyDirectoryRecord(rec, m5Chain, now.Add(2*time.Hour)); !errors.Is(err, ErrRecordExpired) {
		t.Fatalf("expired record: err=%v want ErrRecordExpired", err)
	}
}

// Rule (a4): publish keeps only the highest sequence; an equal or lower sequence is
// refused. Runs on a two-node mesh so the provider announce has peers.
func TestM5DirectoryHigherSeqWins(t *testing.T) {
	nodes := m5Mesh(t, 2)
	g := nodes[0]
	key := m5Key(t)
	id := m5OwnedID(t, key, "a4")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	now := time.Now()
	r2, _ := SignDirectoryRecord(key, m5Chain, id, []string{"/ip4/127.0.0.1/tcp/1"}, 2, now.Add(time.Hour), m5Terms())
	r1, _ := SignDirectoryRecord(key, m5Chain, id, []string{"/ip4/127.0.0.1/tcp/2"}, 1, now.Add(time.Hour), m5Terms())
	if err := g.dir.Publish(ctx, r2, now); err != nil {
		t.Fatalf("publish seq 2: %v", err)
	}
	if err := g.dir.Publish(ctx, r1, now); !errors.Is(err, ErrRecordStaleSeq) {
		t.Fatalf("publish seq 1 after 2: err=%v want ErrRecordStaleSeq", err)
	}
	if got, ok := g.dir.Local(id); !ok || got.Seq != 2 {
		t.Fatalf("local record: ok=%v seq=%d want 2", ok, got.Seq)
	}
}

// Rule (b): once a newer root epoch is promoted, tickets from the older epoch are
// rejected. Epochs never move backwards, and expired tickets are rejected.
func TestM5EpochRejectsOlderTicketAfterPromotion(t *testing.T) {
	var gate EpochGate
	now := time.Now()
	exp := now.Add(time.Hour)
	old := Ticket{ID: "t-old", ResourceURI: "knirv://res", RootEpoch: 0, ExpiresAt: exp}
	if err := gate.Accept(old, now); err != nil {
		t.Fatalf("epoch 0 before promotion: %v", err)
	}
	if !gate.Promote(1) {
		t.Fatal("promote 1 reported no change")
	}
	if err := gate.Accept(old, now); !errors.Is(err, ErrStaleEpoch) {
		t.Fatalf("epoch 0 after promotion to 1: err=%v want ErrStaleEpoch", err)
	}
	fresh := Ticket{ID: "t-new", ResourceURI: "knirv://res", RootEpoch: 1, ExpiresAt: exp}
	if err := gate.Accept(fresh, now); err != nil {
		t.Fatalf("epoch 1 ticket: %v", err)
	}
	if gate.Promote(0) || gate.Promoted() != 1 {
		t.Fatalf("epoch moved backwards: promoted=%d", gate.Promoted())
	}
	expired := Ticket{ID: "t-exp", ResourceURI: "knirv://res", RootEpoch: 1, ExpiresAt: now.Add(-time.Second)}
	if err := gate.Accept(expired, now); !errors.Is(err, ErrTicketExpired) {
		t.Fatalf("expired ticket: err=%v want ErrTicketExpired", err)
	}
}

// Rule (c): three loopback nodes (root R, gateway G, client C). G publishes through
// the provider path. R, the root, goes down. C still finds G and fetches the signed
// record from it, verifies it, and gets the expected owner.
func TestM5TwoNodeLookupWorksWithRootDown(t *testing.T) {
	nodes := m5Mesh(t, 3)
	root, gw, client := nodes[0], nodes[1], nodes[2]
	key := m5Key(t)
	id := m5OwnedID(t, key, "c")
	now := time.Now()
	rec, err := SignDirectoryRecord(key, m5Chain, id, []string{"/ip4/127.0.0.1/tcp/4001"}, 7, now.Add(time.Hour), m5Terms())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := gw.dir.Publish(ctx, rec, now); err != nil {
		t.Fatalf("publish: %v", err)
	}

	// Root down.
	_ = root.kad.Close()
	_ = root.h.Close()

	got, err := client.dir.Lookup(ctx, id, now)
	if err != nil {
		t.Fatalf("lookup with root down: %v", err)
	}
	if got.Seq != 7 || got.Signature.Address != rec.Signature.Address {
		t.Fatalf("lookup returned seq=%d owner=%q", got.Seq, got.Signature.Address)
	}
	if _, ok := client.dir.Local(id); ok {
		t.Fatal("client should fetch the record from the gateway, not hold it locally")
	}
}

// Regression for F1 (V_M5Dht2 Probe A): a forger who signs under the victim's real ID
// is refused at Publish, and a fresh client that meets only the forger gets no record.
func TestM5ForgedRecordUnderRealIDRejected(t *testing.T) {
	nodes := m5Mesh(t, 2)
	client, attacker := nodes[0], nodes[1]
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	now := time.Now()
	victimKey := m5Key(t)
	id := m5OwnedID(t, victimKey, "probe-a")
	forged, err := SignDirectoryRecord(m5Key(t), m5Chain, id, []string{"/ip4/127.0.0.1/tcp/666"}, 9, now.Add(time.Hour), m5Terms())
	if err != nil {
		t.Fatal(err)
	}
	if err := attacker.dir.Publish(ctx, forged, now); !errors.Is(err, ErrIDNotSelfCertifying) {
		t.Fatalf("forged publish under real ID: err=%v want ErrIDNotSelfCertifying", err)
	}
	if _, err := client.dir.Lookup(ctx, id, now); !errors.Is(err, ErrNoDirectoryRecord) {
		t.Fatalf("fresh client lookup after forgery: err=%v want ErrNoDirectoryRecord", err)
	}
}

// Regression for F2 (V_M5Dht2 Probe C): with no TOFU pin, the owner's record is what a
// client returns once the owner publishes, even if the client first met a forger.
func TestM5NoTOFUPinOwnerStillResolves(t *testing.T) {
	nodes := m5Mesh(t, 3)
	client, attacker, owner := nodes[0], nodes[1], nodes[2]
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	now := time.Now()
	ownerKey := m5Key(t)
	id := m5OwnedID(t, ownerKey, "probe-c")
	forged, err := SignDirectoryRecord(m5Key(t), m5Chain, id, []string{"/ip4/127.0.0.1/tcp/666"}, 9, now.Add(time.Hour), m5Terms())
	if err != nil {
		t.Fatal(err)
	}
	if err := attacker.dir.Publish(ctx, forged, now); err == nil {
		t.Fatal("forger publish under victim ID was accepted")
	}
	if _, err := client.dir.Lookup(ctx, id, now); !errors.Is(err, ErrNoDirectoryRecord) {
		t.Fatalf("lookup before owner publishes: err=%v want ErrNoDirectoryRecord", err)
	}
	rec, err := SignDirectoryRecord(ownerKey, m5Chain, id, []string{"/ip4/127.0.0.1/tcp/1"}, 1, now.Add(time.Hour), m5Terms())
	if err != nil {
		t.Fatal(err)
	}
	if err := owner.dir.Publish(ctx, rec, now); err != nil {
		t.Fatalf("owner publish: %v", err)
	}
	got, err := client.dir.Lookup(ctx, id, now)
	if err != nil {
		t.Fatalf("lookup after owner publish: %v", err)
	}
	if got.Seq != 1 || got.Signature.Address != rec.Signature.Address {
		t.Fatalf("client did not return the owner record: seq=%d", got.Seq)
	}
}

// Hostile-provider path (V_M5Dht2 review question 4, end to end). An honest gateway
// serves the owner's seq 1 record. A hostile provider announces the same resource and
// serves a forged seq 9 record over DirectoryProtocolID. The forged record has a higher
// sequence, so a Lookup that skipped the verify in consider would return it. The
// client must return the honest record.
func TestM5HostileProviderForgedRecordDropped(t *testing.T) {
	nodes := m5Mesh(t, 3)
	client, gw, attacker := nodes[0], nodes[1], nodes[2]
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	now := time.Now()
	ownerKey := m5Key(t)
	id := m5OwnedID(t, ownerKey, "hostile")
	honest, err := SignDirectoryRecord(ownerKey, m5Chain, id, []string{"/ip4/127.0.0.1/tcp/1"}, 1, now.Add(time.Hour), m5Terms())
	if err != nil {
		t.Fatal(err)
	}
	if err := gw.dir.Publish(ctx, honest, now); err != nil {
		t.Fatalf("honest publish: %v", err)
	}
	forged, err := SignDirectoryRecord(m5Key(t), m5Chain, id, []string{"/ip4/127.0.0.1/tcp/666"}, 9, now.Add(time.Hour), m5Terms())
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(forged)
	if err != nil {
		t.Fatal(err)
	}
	served := m5Hostile(t, attacker, id, append(b, '\n'))

	got, err := client.dir.Lookup(ctx, id, now)
	if err != nil {
		t.Fatalf("lookup with hostile provider: %v", err)
	}
	if got.Seq != 1 || got.Signature.Address != honest.Signature.Address {
		t.Fatalf("hostile forged record was not dropped: seq=%d", got.Seq)
	}
	if served.Load() == 0 {
		t.Fatal("hostile provider never served the forged record; the drop was not exercised")
	}
}

// A Lookup whose providers accept the request but never answer returns within the
// Directory's overall lookup bound, not one stream timeout per provider. Three silent
// providers are used, so an unbounded fan-out would take several stream timeouts.
func TestM5LookupOverallDeadline(t *testing.T) {
	nodes := m5Mesh(t, 4)
	client := nodes[0]
	silent := nodes[1:]
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	now := time.Now()
	id := m5OwnedID(t, m5Key(t), "deadline")
	c, err := createCIDFromServiceID(id)
	if err != nil {
		t.Fatal(err)
	}
	var served atomic.Int64
	for _, n := range silent {
		n.h.SetStreamHandler(DirectoryProtocolID, func(s network.Stream) {
			defer s.Close()
			_, _ = readBoundedLine(s, maxResourceIDLen+2)
			served.Add(1)
			_, _ = s.Read(make([]byte, 1)) // never answer; block until the client gives up
		})
		if err := n.kad.Provide(ctx, c, true); err != nil {
			t.Fatalf("silent provide: %v", err)
		}
	}
	// Scaled bound: a short injected lookup timeout, asserted at 4x that value. One
	// stream timeout per silent provider would be directoryStreamTimeout (10 s) each, so
	// the bound still separates a bounded Lookup from an unbounded one.
	const lookupBound = 500 * time.Millisecond
	client.dir.lookupTimeout = lookupBound
	start := time.Now()
	_, err = client.dir.Lookup(ctx, id, now)
	elapsed := time.Since(start)
	if !errors.Is(err, ErrNoDirectoryRecord) {
		t.Fatalf("lookup of silent providers: err=%v want ErrNoDirectoryRecord", err)
	}
	if served.Load() == 0 {
		t.Fatal("no silent provider was contacted; the deadline was not exercised")
	}
	if elapsed >= 4*lookupBound {
		t.Fatalf("lookup took %v, want under %v (4x the %v lookup timeout)", elapsed, 4*lookupBound, lookupBound)
	}
}

// F3: a hostile provider that streams more than maxDirectoryRecordBytes without a
// newline is cut off with ErrLineTooLong, and fetch returns.
func TestM5FetchRejectsOversizeLine(t *testing.T) {
	nodes := m5Mesh(t, 2)
	client, attacker := nodes[0], nodes[1]
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	id := m5OwnedID(t, m5Key(t), "oversize")
	raw := bytes.Repeat([]byte("a"), maxDirectoryRecordBytes+1)
	attacker.h.SetStreamHandler(DirectoryProtocolID, func(s network.Stream) {
		defer s.Close()
		_, _ = s.Write(raw)
	})
	info := peer.AddrInfo{ID: attacker.h.ID(), Addrs: attacker.h.Addrs()}
	if _, err := client.dir.fetch(ctx, attacker.h.ID(), info, id); !errors.Is(err, ErrLineTooLong) {
		t.Fatalf("oversize reply: err=%v want ErrLineTooLong", err)
	}
}

// F3: a request line over the resource-id bound gets no answer; the server resets the
// stream instead of reading to an unbounded newline.
func TestM5ServeRejectsOversizeRequest(t *testing.T) {
	nodes := m5Mesh(t, 2)
	client, gw := nodes[0], nodes[1]
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s, err := client.h.NewStream(ctx, gw.h.ID(), DirectoryProtocolID)
	if err != nil {
		t.Fatalf("new stream: %v", err)
	}
	_, _ = s.Write(bytes.Repeat([]byte("x"), 4*maxResourceIDLen)) // no newline
	_ = s.CloseWrite()
	out, _ := io.ReadAll(s)
	_ = s.Reset()
	if len(out) != 0 {
		t.Fatalf("server answered an oversize request: %d bytes", len(out))
	}
}

// F3: the line reader accepts a line that fits the limit, counting the newline, and
// rejects one that does not, with or without a newline.
func TestM5ReadBoundedLine(t *testing.T) {
	line, err := readBoundedLine(bytes.NewReader([]byte("abc\n")), 4)
	if err != nil || string(line) != "abc\n" {
		t.Fatalf("fits limit: line=%q err=%v", line, err)
	}
	line, err = readBoundedLine(bytes.NewReader([]byte("abc")), 4)
	if err != nil || string(line) != "abc" {
		t.Fatalf("EOF before newline within limit: line=%q err=%v", line, err)
	}
	if _, err := readBoundedLine(bytes.NewReader([]byte("abcde\n")), 4); !errors.Is(err, ErrLineTooLong) {
		t.Fatalf("newline past limit: err=%v want ErrLineTooLong", err)
	}
	if _, err := readBoundedLine(bytes.NewReader([]byte("abcde")), 4); !errors.Is(err, ErrLineTooLong) {
		t.Fatalf("no newline past limit: err=%v want ErrLineTooLong", err)
	}
}

// Self-certified record from a second signer is accepted only under its own ID: a
// second owner's record cannot be served under the first owner's ID.
func TestM5SelfCertifiedRecordAcceptedOnlyUnderOwnID(t *testing.T) {
	now := time.Now()
	k1, k2 := m5Key(t), m5Key(t)
	id1 := m5OwnedID(t, k1, "shared-name")
	id2 := m5OwnedID(t, k2, "shared-name")
	if id1 == id2 {
		t.Fatal("distinct owners produced the same resource ID")
	}
	ok2, err := SignDirectoryRecord(k2, m5Chain, id2, []string{"/ip4/127.0.0.1/tcp/2"}, 1, now.Add(time.Hour), m5Terms())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyDirectoryRecord(ok2, m5Chain, now); err != nil {
		t.Fatalf("owner-2 record under own ID: %v", err)
	}
	cross, err := SignDirectoryRecord(k2, m5Chain, id1, []string{"/ip4/127.0.0.1/tcp/2"}, 1, now.Add(time.Hour), m5Terms())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyDirectoryRecord(cross, m5Chain, now); !errors.Is(err, ErrIDNotSelfCertifying) {
		t.Fatalf("owner-2 record under owner-1 ID: err=%v want ErrIDNotSelfCertifying", err)
	}
}

// ResourceIDFor rejects names that would make the ID ambiguous.
func TestM5ResourceIDForRejectsBadNames(t *testing.T) {
	key := m5Key(t)
	for _, name := range []string{"", "  ", "a/b"} {
		if _, err := ResourceIDFor(key, name); err == nil {
			t.Fatalf("name %q accepted", name)
		}
	}
}

// A record signed in the layout from before the terms fields is refused. Its signature
// covers a payload with no terms, so it does not verify under the current payload.
func TestM5DirectoryRecordWithoutTermsRefused(t *testing.T) {
	key := m5Key(t)
	id := m5OwnedID(t, key, "legacy")
	now := time.Now()
	type legacyPayload struct {
		ResourceID string   `json:"resource_id"`
		Gateways   []string `json:"gateways"`
		Seq        uint64   `json:"seq"`
		ExpiresAt  int64    `json:"expires_at_unix"`
	}
	payload, err := json.Marshal(legacyPayload{ResourceID: id, Gateways: []string{"/ip4/127.0.0.1/tcp/1"}, Seq: 1, ExpiresAt: now.Add(time.Hour).Unix()})
	if err != nil {
		t.Fatal(err)
	}
	signed, err := knirvsigning.SignMessage(key, knirvsigning.MessageEnvelope{
		SchemaVersion: knirvsigning.MessageSchemaVersion,
		Domain:        DirectoryDomain,
		Purpose:       DirectoryPurpose,
		ChainID:       m5Chain,
		Nonce:         "legacy",
		IssuedAtUnix:  now.Unix(),
		ExpiresAtUnix: now.Add(time.Hour).Unix(),
		Payload:       payload,
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := DirectoryRecord{ResourceID: id, Gateways: []string{"/ip4/127.0.0.1/tcp/1"}, Seq: 1, ExpiresAt: now.Add(time.Hour).Unix(), Signature: signed}
	if _, err := VerifyDirectoryRecord(rec, m5Chain, now); !errors.Is(err, ErrRecordSignature) {
		t.Fatalf("record without terms: err=%v want ErrRecordSignature", err)
	}
}

// The price and the payout address are inside the signature: changing either one after
// signing fails VerifyDirectoryRecord.
func TestM5DirectoryTermsTamperRejected(t *testing.T) {
	key := m5Key(t)
	id := m5OwnedID(t, key, "priced")
	now := time.Now()
	rec, err := SignDirectoryRecord(key, m5Chain, id, []string{"/ip4/127.0.0.1/tcp/4001"}, 1, now.Add(time.Hour), DirectoryTerms{PriceUSDMicro: 1500000, PayoutAddress: "knirv1payoutA"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyDirectoryRecord(rec, m5Chain, now); err != nil {
		t.Fatalf("signed record does not verify: %v", err)
	}
	cheaper := rec
	cheaper.Terms.PriceUSDMicro = 1
	if _, err := VerifyDirectoryRecord(cheaper, m5Chain, now); !errors.Is(err, ErrRecordSignature) {
		t.Fatalf("price changed after signing: err=%v want ErrRecordSignature", err)
	}
	moved := rec
	moved.Terms.PayoutAddress = "knirv1payoutB"
	if _, err := VerifyDirectoryRecord(moved, m5Chain, now); !errors.Is(err, ErrRecordSignature) {
		t.Fatalf("payout address changed after signing: err=%v want ErrRecordSignature", err)
	}
}

// The payout address is required and bounded. A zero price is accepted and means no price.
func TestM5DirectoryTermsRequiredAndBounded(t *testing.T) {
	key := m5Key(t)
	id := m5OwnedID(t, key, "bounded")
	now := time.Now()
	gw := []string{"/ip4/127.0.0.1/tcp/1"}
	if _, err := SignDirectoryRecord(key, m5Chain, id, gw, 1, now.Add(time.Hour), DirectoryTerms{}); !errors.Is(err, ErrRecordTerms) {
		t.Fatalf("empty payout address: err=%v want ErrRecordTerms", err)
	}
	long := string(bytes.Repeat([]byte("a"), maxPayoutAddressLen+1))
	if _, err := SignDirectoryRecord(key, m5Chain, id, gw, 1, now.Add(time.Hour), DirectoryTerms{PayoutAddress: long}); !errors.Is(err, ErrRecordTerms) {
		t.Fatalf("oversize payout address: err=%v want ErrRecordTerms", err)
	}
	free, err := SignDirectoryRecord(key, m5Chain, id, gw, 1, now.Add(time.Hour), DirectoryTerms{PriceUSDMicro: 0, PayoutAddress: "knirv1free"})
	if err != nil {
		t.Fatalf("zero price with payout: %v", err)
	}
	if _, err := VerifyDirectoryRecord(free, m5Chain, now); err != nil {
		t.Fatalf("zero-price record does not verify: %v", err)
	}
}

// The signed record serialises only the directory fields and the two terms fields. Any
// other key, such as a private address, balance, hold or ticket, would show up here.
func TestM5DirectoryRecordJSONKeysAllowlist(t *testing.T) {
	key := m5Key(t)
	id := m5OwnedID(t, key, "keys")
	rec, err := SignDirectoryRecord(key, m5Chain, id, []string{"/ip4/127.0.0.1/tcp/1"}, 1, time.Now().Add(time.Hour), DirectoryTerms{PriceUSDMicro: 5, PayoutAddress: "knirv1keys"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(b, &top); err != nil {
		t.Fatal(err)
	}
	wantTop := []string{"resource_id", "gateways", "seq", "expires_at_unix", "terms", "signature"}
	if len(top) != len(wantTop) {
		t.Fatalf("record has %d keys, want %d: %s", len(top), len(wantTop), b)
	}
	for _, k := range wantTop {
		if _, ok := top[k]; !ok {
			t.Fatalf("record has no %q key: %s", k, b)
		}
	}
	var terms map[string]json.RawMessage
	if err := json.Unmarshal(top["terms"], &terms); err != nil {
		t.Fatal(err)
	}
	wantTerms := []string{"price_usd_micro", "payout_address"}
	if len(terms) != len(wantTerms) {
		t.Fatalf("terms has %d keys, want %d: %s", len(terms), len(wantTerms), top["terms"])
	}
	for _, k := range wantTerms {
		if _, ok := terms[k]; !ok {
			t.Fatalf("terms has no %q key: %s", k, top["terms"])
		}
	}
}
