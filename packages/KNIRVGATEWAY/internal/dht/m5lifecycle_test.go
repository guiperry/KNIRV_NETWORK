package dht

// M5 DHT lifecycle tests (round-3 unit 8, scratch). Loopback only, same helpers as
// m5dht_test.go. Every signature is verified at the real clock; a shifted clock is
// used only where the record's own expiry field decides the outcome.

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"
	"time"
)

func TestM5LifecycleNeedsRenewal(t *testing.T) {
	now := time.Now()
	rec := DirectoryRecord{ExpiresAt: now.Add(time.Hour).Unix()}
	if NeedsRenewal(rec, now, 30*time.Minute) {
		t.Fatal("record with an hour left needs no renewal at a 30 minute margin")
	}
	if !NeedsRenewal(rec, now, 2*time.Hour) {
		t.Fatal("record with an hour left needs renewal at a 2 hour margin")
	}
	if !NeedsRenewal(rec, now.Add(time.Hour), 0) {
		t.Fatal("record at its expiry second needs renewal at zero margin")
	}
	if NeedsRenewal(rec, now.Add(time.Hour-2*time.Second), 0) {
		t.Fatal("record two seconds before expiry needs no renewal at zero margin")
	}
}

// A renewal carries the next sequence and the new expiry, keeps or replaces the
// gateway list, and verifies. Only the owner key can renew.
func TestM5LifecycleRenewAdvancesSeqAndExpiry(t *testing.T) {
	now := time.Now()
	key := m5Key(t)
	id := m5OwnedID(t, key, "renew")
	prev, err := SignDirectoryRecord(key, m5Chain, id, []string{"/ip4/127.0.0.1/tcp/1"}, 3, now.Add(10*time.Minute), m5Terms())
	if err != nil {
		t.Fatal(err)
	}

	kept, err := RenewDirectoryRecord(key, m5Chain, prev, nil, now, time.Hour)
	if err != nil {
		t.Fatalf("renew: %v", err)
	}
	if kept.Seq != 4 || kept.ExpiresAt != now.Add(time.Hour).Unix() || kept.ResourceID != id {
		t.Fatalf("renewed record: seq=%d expires=%d id=%q", kept.Seq, kept.ExpiresAt, kept.ResourceID)
	}
	if len(kept.Gateways) != 1 || kept.Gateways[0] != "/ip4/127.0.0.1/tcp/1" {
		t.Fatalf("gateways not kept: %v", kept.Gateways)
	}
	if _, err := VerifyDirectoryRecord(kept, m5Chain, now); err != nil {
		t.Fatalf("renewed record does not verify: %v", err)
	}

	moved, err := RenewDirectoryRecord(key, m5Chain, prev, []string{"/ip4/127.0.0.1/tcp/2"}, now, time.Hour)
	if err != nil {
		t.Fatalf("renew with new gateways: %v", err)
	}
	if len(moved.Gateways) != 1 || moved.Gateways[0] != "/ip4/127.0.0.1/tcp/2" {
		t.Fatalf("gateways not replaced: %v", moved.Gateways)
	}

	if _, err := RenewDirectoryRecord(m5Key(t), m5Chain, prev, nil, now, time.Hour); !errors.Is(err, ErrIDNotSelfCertifying) {
		t.Fatalf("renew with another key: err=%v want ErrIDNotSelfCertifying", err)
	}
	if _, err := RenewDirectoryRecord(key, m5Chain, prev, nil, now, 0); !errors.Is(err, ErrRenewTTL) {
		t.Fatalf("renew with zero ttl: err=%v want ErrRenewTTL", err)
	}
	last := prev
	last.Seq = math.MaxUint64
	if _, err := RenewDirectoryRecord(key, m5Chain, last, nil, now, time.Hour); !errors.Is(err, ErrSeqExhausted) {
		t.Fatalf("renew at the last sequence: err=%v want ErrSeqExhausted", err)
	}
}

// Before expiry the owner's record is re-signed with seq+1 and Lookup keeps resolving.
// A record that is not due, and a due record of another owner, are left alone.
func TestM5LifecycleRenewBeforeExpiryKeepsLookupResolving(t *testing.T) {
	nodes := m5Mesh(t, 2)
	gw, client := nodes[0], nodes[1]
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	now := time.Now()

	key := m5Key(t)
	id := m5OwnedID(t, key, "due")
	rec, err := SignDirectoryRecord(key, m5Chain, id, []string{"/ip4/127.0.0.1/tcp/4001"}, 1, now.Add(10*time.Minute), m5Terms())
	if err != nil {
		t.Fatal(err)
	}
	if err := gw.dir.Publish(ctx, rec, now); err != nil {
		t.Fatalf("publish: %v", err)
	}
	otherKey := m5Key(t)
	otherID := m5OwnedID(t, otherKey, "other")
	other, err := SignDirectoryRecord(otherKey, m5Chain, otherID, []string{"/ip4/127.0.0.1/tcp/4002"}, 5, now.Add(10*time.Minute), m5Terms())
	if err != nil {
		t.Fatal(err)
	}
	if err := gw.dir.Publish(ctx, other, now); err != nil {
		t.Fatalf("publish other: %v", err)
	}

	renewed, err := gw.dir.RenewDue(ctx, key, now, 30*time.Minute, time.Hour)
	if err != nil {
		t.Fatalf("renew due: %v", err)
	}
	if len(renewed) != 1 || renewed[0].ResourceID != id || renewed[0].Seq != 2 {
		t.Fatalf("renewed = %+v, want only %q at seq 2", renewed, id)
	}
	if got, _ := gw.dir.Local(otherID); got.Seq != 5 {
		t.Fatalf("another owner's record was changed: seq=%d want 5", got.Seq)
	}

	got, err := client.dir.Lookup(ctx, id, now)
	if err != nil {
		t.Fatalf("lookup after renewal: %v", err)
	}
	if got.Seq != 2 || got.ExpiresAt != now.Add(time.Hour).Unix() {
		t.Fatalf("lookup returned seq=%d expires=%d, want seq 2 and the new expiry", got.Seq, got.ExpiresAt)
	}

	again, err := gw.dir.RenewDue(ctx, key, now, 30*time.Minute, time.Hour)
	if err != nil || len(again) != 0 {
		t.Fatalf("second renew pass: renewed=%d err=%v, want nothing due", len(again), err)
	}
	if got, _ := gw.dir.Local(id); got.Seq != 2 {
		t.Fatalf("local seq=%d after second pass, want 2", got.Seq)
	}
}

// The first gateway dies. The owner republishes through a second gateway with a new
// gateway list, and a client's Lookup returns the new record.
func TestM5LifecycleRepublishThroughSecondGatewayAfterDeath(t *testing.T) {
	nodes := m5Mesh(t, 3)
	gw1, gw2, client := nodes[0], nodes[1], nodes[2]
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	now := time.Now()

	key := m5Key(t)
	id := m5OwnedID(t, key, "move")
	rec, err := SignDirectoryRecord(key, m5Chain, id, []string{"/ip4/127.0.0.1/tcp/4001"}, 1, now.Add(time.Hour), m5Terms())
	if err != nil {
		t.Fatal(err)
	}
	if err := gw1.dir.Publish(ctx, rec, now); err != nil {
		t.Fatalf("publish on first gateway: %v", err)
	}

	// First gateway down.
	_ = gw1.kad.Close()
	_ = gw1.h.Close()

	next, err := gw2.dir.Republish(ctx, key, rec, []string{"/ip4/127.0.0.1/tcp/4002"}, now, time.Hour)
	if err != nil {
		t.Fatalf("republish on second gateway: %v", err)
	}
	if next.Seq != 2 {
		t.Fatalf("republished seq=%d want 2", next.Seq)
	}

	got, err := client.dir.Lookup(ctx, id, now)
	if err != nil {
		t.Fatalf("lookup after gateway death: %v", err)
	}
	if got.Seq != 2 || len(got.Gateways) != 1 || got.Gateways[0] != "/ip4/127.0.0.1/tcp/4002" {
		t.Fatalf("lookup returned seq=%d gateways=%v, want seq 2 on the second gateway", got.Seq, got.Gateways)
	}
}

// A record that was not re-signed is rejected once it expires: it does not verify,
// Lookup does not return it, and it is no longer announced.
func TestM5LifecycleExpiredNotRenewedRejected(t *testing.T) {
	nodes := m5Mesh(t, 2)
	gw, client := nodes[0], nodes[1]
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	now := time.Now()
	later := now.Add(2 * time.Hour)

	key := m5Key(t)
	id := m5OwnedID(t, key, "lapsed")
	rec, err := SignDirectoryRecord(key, m5Chain, id, []string{"/ip4/127.0.0.1/tcp/4001"}, 1, now.Add(time.Hour), m5Terms())
	if err != nil {
		t.Fatal(err)
	}
	if err := gw.dir.Publish(ctx, rec, now); err != nil {
		t.Fatalf("publish: %v", err)
	}

	if _, err := VerifyDirectoryRecord(rec, m5Chain, later); !errors.Is(err, ErrRecordExpired) {
		t.Fatalf("verify after expiry: err=%v want ErrRecordExpired", err)
	}
	if _, err := client.dir.Lookup(ctx, id, later); !errors.Is(err, ErrNoDirectoryRecord) {
		t.Fatalf("lookup after expiry: err=%v want ErrNoDirectoryRecord", err)
	}
	if _, err := gw.dir.Lookup(ctx, id, later); !errors.Is(err, ErrNoDirectoryRecord) {
		t.Fatalf("lookup on the holder after expiry: err=%v want ErrNoDirectoryRecord", err)
	}
	if due := gw.dir.Expiring(later, 0); len(due) != 1 || due[0].ResourceID != id {
		t.Fatalf("expiring after expiry = %+v, want the lapsed record", due)
	}
	if n, err := gw.dir.Reannounce(ctx, later); n != 0 || err != nil {
		t.Fatalf("reannounce after expiry: announced=%d err=%v, want 0 and no error", n, err)
	}
}

// Running the republish twice leaves one record at the renewed sequence, and
// announcing twice does not change the store.
func TestM5LifecycleRepublishTwiceLeavesOneRecord(t *testing.T) {
	nodes := m5Mesh(t, 2)
	gw := nodes[0]
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	now := time.Now()

	key := m5Key(t)
	id := m5OwnedID(t, key, "twice")
	rec, err := SignDirectoryRecord(key, m5Chain, id, []string{"/ip4/127.0.0.1/tcp/4001"}, 1, now.Add(time.Hour), m5Terms())
	if err != nil {
		t.Fatal(err)
	}
	if err := gw.dir.Publish(ctx, rec, now); err != nil {
		t.Fatalf("publish: %v", err)
	}
	if _, err := gw.dir.Republish(ctx, key, rec, nil, now, time.Hour); err != nil {
		t.Fatalf("first republish: %v", err)
	}
	if _, err := gw.dir.Republish(ctx, key, rec, nil, now, time.Hour); !errors.Is(err, ErrRecordStaleSeq) {
		t.Fatalf("second republish from the same record: err=%v want ErrRecordStaleSeq", err)
	}
	for i := 0; i < 2; i++ {
		if n, err := gw.dir.Reannounce(ctx, now); n != 1 || err != nil {
			t.Fatalf("reannounce %d: announced=%d err=%v, want 1 and no error", i, n, err)
		}
	}
	gw.dir.mu.Lock()
	held := len(gw.dir.records)
	gw.dir.mu.Unlock()
	if held != 1 {
		t.Fatalf("store holds %d records, want 1", held)
	}
	if got, _ := gw.dir.Local(id); got.Seq != 2 {
		t.Fatalf("local seq=%d want 2", got.Seq)
	}

	// Expiring hands out copies: changing one does not change the held record.
	due := gw.dir.Expiring(now, 2*time.Hour)
	if len(due) != 1 {
		t.Fatalf("expiring = %d records, want 1", len(due))
	}
	due[0].Gateways[0] = "/ip4/127.0.0.1/tcp/6666"
	if got, _ := gw.dir.Local(id); got.Gateways[0] != "/ip4/127.0.0.1/tcp/4001" {
		t.Fatalf("held gateways changed through an Expiring copy: %v", got.Gateways)
	}
}

// One due record whose first announce fails does not stop the renewal of the others.
// The failed record is stored at seq+1, the recovery step announces it again, and the
// returned error names the failure.
func TestM5LifecycleRenewDueContinuesPastFailedAnnounce(t *testing.T) {
	nodes := m5Mesh(t, 2)
	gw, client := nodes[0], nodes[1]
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	now := time.Now()

	key := m5Key(t)
	idA := m5OwnedID(t, key, "fail-a")
	idB := m5OwnedID(t, key, "fail-b")
	for _, id := range []string{idA, idB} {
		rec, err := SignDirectoryRecord(key, m5Chain, id, []string{"/ip4/127.0.0.1/tcp/4001"}, 1, now.Add(10*time.Minute), m5Terms())
		if err != nil {
			t.Fatal(err)
		}
		if err := gw.dir.Publish(ctx, rec, now); err != nil {
			t.Fatalf("publish %s: %v", id, err)
		}
	}

	errInjected := errors.New("injected announce failure")
	failed := false
	gw.dir.announce = func(ctx context.Context, id string) error {
		if id == idA && !failed {
			failed = true
			return errInjected
		}
		c, err := createCIDFromServiceID(id)
		if err != nil {
			return err
		}
		return gw.kad.Provide(ctx, c, true)
	}

	renewed, err := gw.dir.RenewDue(ctx, key, now, 30*time.Minute, time.Hour)
	if !errors.Is(err, errInjected) {
		t.Fatalf("renew due: err=%v, want the injected announce failure", err)
	}
	if !strings.Contains(err.Error(), idA) {
		t.Fatalf("renew due error does not name %q: %v", idA, err)
	}
	if len(renewed) != 1 || renewed[0].ResourceID != idB || renewed[0].Seq != 2 {
		t.Fatalf("renewed = %+v, want only %q at seq 2", renewed, idB)
	}
	if got, _ := gw.dir.Local(idA); got.Seq != 2 {
		t.Fatalf("stored record %q seq=%d, want 2 (stored before the announce failed)", idA, got.Seq)
	}
	for _, id := range []string{idA, idB} {
		got, err := client.dir.Lookup(ctx, id, now)
		if err != nil {
			t.Fatalf("lookup %q after recovery: %v", id, err)
		}
		if got.Seq != 2 {
			t.Fatalf("lookup %q returned seq=%d, want 2", id, got.Seq)
		}
	}

	again, err := gw.dir.RenewDue(ctx, key, now, 30*time.Minute, time.Hour)
	if err != nil || len(again) != 0 {
		t.Fatalf("second renew pass: renewed=%d err=%v, want nothing due", len(again), err)
	}
}
