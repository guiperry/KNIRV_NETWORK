package tunnel

// T-218 seam tests. Every node is in-process: a libp2p host listening on 127.0.0.1 only,
// a Kademlia DHT on it, and the real dht.Directory on top. No root, no bootstrap, no
// registry service. Owner keys are 32 random bytes made per test (no real key, no file).
// Records are signed and verified only by the existing dht.SignDirectoryRecord /
// dht.VerifyDirectoryRecord; the seam adds no crypto.

import (
	"context"
	"crypto/rand"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/dht"
	libp2p "github.com/libp2p/go-libp2p"
	kaddht "github.com/libp2p/go-libp2p-kad-dht"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/peer"
	"go.uber.org/zap"
)

const t218Chain = "knirv-t218-dir-test"

var t218Gateways = []string{"/ip4/127.0.0.1/tcp/4001"}

// t218Node is one in-process gateway: a loopback libp2p host, its DHT and its directory.
type t218Node struct {
	h    host.Host
	kad  *kaddht.IpfsDHT
	dir  *dht.Directory
	once sync.Once
}

func t218NewNode(t *testing.T) *t218Node {
	t.Helper()
	h, err := libp2p.New(
		libp2p.ListenAddrStrings("/ip4/127.0.0.1/tcp/0"),
		libp2p.DisableRelay(),
	)
	if err != nil {
		t.Fatalf("host: %v", err)
	}
	kad, err := kaddht.New(context.Background(), h, kaddht.Mode(kaddht.ModeServer))
	if err != nil {
		_ = h.Close()
		t.Fatalf("dht: %v", err)
	}
	n := &t218Node{h: h, kad: kad, dir: dht.NewDirectory(h, kad, t218Chain)}
	t.Cleanup(n.close)
	return n
}

// close stops the node, as a gateway restart does. It is safe to call more than once.
func (n *t218Node) close() {
	n.once.Do(func() { _ = n.kad.Close(); _ = n.h.Close() })
}

// t218Link dials from -> to (one direction only, so there is no simultaneous open) and
// waits until each is in the other's routing table, so a provider announce from one
// reaches the other.
func t218Link(t *testing.T, from, to *t218Node) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := from.h.Connect(ctx, peer.AddrInfo{ID: to.h.ID(), Addrs: to.h.Addrs()}); err != nil {
		t.Fatalf("connect: %v", err)
	}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if from.kad.RoutingTable().Find(to.h.ID()) != "" && to.kad.RoutingTable().Find(from.h.ID()) != "" {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("the two gateways did not enter each other's routing table")
}

func t218Key(t *testing.T) []byte {
	t.Helper()
	k := make([]byte, 32)
	if _, err := rand.Read(k); err != nil {
		t.Fatal(err)
	}
	return k
}

// t218Record signs a record for "<owner of key>/name" with the existing directory signer.
func t218Record(t *testing.T, key []byte, name string, seq uint64) (string, dht.DirectoryRecord) {
	t.Helper()
	id, err := dht.ResourceIDFor(key, name)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := dht.SignDirectoryRecord(key, t218Chain, id, t218Gateways, seq, time.Now().Add(time.Hour), dht.DirectoryTerms{PayoutAddress: "knirv1t218payout"})
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	return id, rec
}

func t218Registry(d *dht.Directory) *RegistryManager {
	rm := NewRegistryManager(zap.NewNop())
	rm.SetResourceDirectory(d)
	return rm
}

// t218CheckResolved requires the resolved record to be exactly the published one and to
// verify under the existing directory rules.
func t218CheckResolved(t *testing.T, where string, got dht.DirectoryRecord, err error, id string, seq uint64) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: lookup of %s: %v", where, id, err)
	}
	if got.ResourceID != id || got.Seq != seq || len(got.Gateways) != 1 || got.Gateways[0] != t218Gateways[0] {
		t.Fatalf("%s: resolved %+v, want resource %s seq %d gateways %v", where, got, id, seq, t218Gateways)
	}
	if _, err := dht.VerifyDirectoryRecord(got, t218Chain, time.Now()); err != nil {
		t.Fatalf("%s: resolved record does not verify: %v", where, err)
	}
}

// t218CheckNotFound requires a typed not-found and a zero record: never a wrong or partial one.
func t218CheckNotFound(t *testing.T, where string, got dht.DirectoryRecord, err error) {
	t.Helper()
	if !errors.Is(err, dht.ErrNoDirectoryRecord) {
		t.Fatalf("%s: err = %v, want dht.ErrNoDirectoryRecord", where, err)
	}
	if got.ResourceID != "" || got.Seq != 0 || got.Gateways != nil || got.ExpiresAt != 0 || got.Signature.Address != "" || got.Terms.PayoutAddress != "" {
		t.Fatalf("%s: a not-found lookup returned a record: %+v", where, got)
	}
}

// Hard line 1: a record published through gateway A's registry is resolved through
// gateway B's registry over loopback. B does not store the record it only resolved.
func TestResourceDirectoryPublishOnOneGatewayResolvesOnAnother(t *testing.T) {
	a, b := t218NewNode(t), t218NewNode(t)
	t218Link(t, b, a)
	ra, rb := t218Registry(a.dir), t218Registry(b.dir)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	id, rec := t218Record(t, t218Key(t), "t218", 3)
	if err := ra.PublishResource(ctx, rec); err != nil {
		t.Fatalf("publish on gateway A: %v", err)
	}
	got, err := rb.LookupResource(ctx, id)
	t218CheckResolved(t, "gateway B", got, err, id, 3)
	if _, ok := b.dir.Local(id); ok {
		t.Fatal("gateway B stored the record it only resolved")
	}
}

// Hard line 2: a lookup of a resource nobody published is a typed not-found with a zero
// record, never a wrong or partial record. That holds for the same name under another
// owner, another name under the same owner, on the publishing gateway and on another one.
func TestResourceDirectoryUnknownResourceIsNotFound(t *testing.T) {
	a, b := t218NewNode(t), t218NewNode(t)
	t218Link(t, b, a)
	ra, rb := t218Registry(a.dir), t218Registry(b.dir)

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	owner := t218Key(t)
	_, rec := t218Record(t, owner, "t218", 1)
	if err := ra.PublishResource(ctx, rec); err != nil {
		t.Fatalf("publish on gateway A: %v", err)
	}
	otherOwnerSameName, err := dht.ResourceIDFor(t218Key(t), "t218")
	if err != nil {
		t.Fatal(err)
	}
	sameOwnerOtherName, err := dht.ResourceIDFor(owner, "t218-never-published")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		where string
		rm    *RegistryManager
		id    string
	}{
		{"gateway B, other owner same name", rb, otherOwnerSameName},
		{"gateway B, same owner other name", rb, sameOwnerOtherName},
		{"gateway A, other owner same name", ra, otherOwnerSameName},
	} {
		got, err := c.rm.LookupResource(ctx, c.id)
		t218CheckNotFound(t, c.where, got, err)
	}
}

// Hard line 4: the record lives in the directory, not in registry memory. A fresh
// registry attached to the directory resolves it again, and so does a fresh gateway B
// (new host, new DHT, new directory, new registry) that joins after a restart.
// Scope: dht.Directory keeps its records in memory, so the record survives restarts of
// the registry and of any other gateway; a restart of the gateway that holds it needs a
// re-publish (not in this unit).
func TestResourceDirectoryRecordSurvivesRegistryRestart(t *testing.T) {
	a, b := t218NewNode(t), t218NewNode(t)
	t218Link(t, b, a)

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	id, rec := t218Record(t, t218Key(t), "t218-restart", 7)
	if err := t218Registry(a.dir).PublishResource(ctx, rec); err != nil {
		t.Fatalf("publish on gateway A: %v", err)
	}

	// The publishing registry is gone; a fresh registry on the same directory reloads it.
	got, err := t218Registry(a.dir).LookupResource(ctx, id)
	t218CheckResolved(t, "fresh registry on gateway A", got, err, id, 7)

	// Gateway B restarts: everything of B is new; it rejoins and resolves the record.
	b.close()
	b2 := t218NewNode(t)
	t218Link(t, b2, a)
	got, err = t218Registry(b2.dir).LookupResource(ctx, id)
	t218CheckResolved(t, "restarted gateway B", got, err, id, 7)
}

// Hard line 5: without an attached directory (or with a nil *dht.Directory) the registry
// behaves as today: both calls refuse with ErrNoResourceDirectory and nothing panics.
func TestResourceDirectoryNotAttached(t *testing.T) {
	rm := NewRegistryManager(zap.NewNop())
	ctx := context.Background()
	if err := rm.PublishResource(ctx, dht.DirectoryRecord{}); !errors.Is(err, ErrNoResourceDirectory) {
		t.Fatalf("publish without a directory = %v", err)
	}
	if _, err := rm.LookupResource(ctx, "x/y"); !errors.Is(err, ErrNoResourceDirectory) {
		t.Fatalf("lookup without a directory = %v", err)
	}
	var nilDir *dht.Directory
	rm.SetResourceDirectory(nilDir)
	if _, err := rm.LookupResource(ctx, "x/y"); !errors.Is(err, ErrNoResourceDirectory) {
		t.Fatalf("lookup with a nil *dht.Directory = %v", err)
	}
}
