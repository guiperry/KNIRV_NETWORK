package replica

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/guiperry/knirv-sdk-go/replication"
	"github.com/knirvcorp/knirvoracle/internal/oracle/promotion"
)

// T-222 E2 (design §3.6, T2, n3): the follower refuses heads from a stale
// epoch, never marks them diverged, and its state root does not move.

func fencedFollower(t *testing.T, dir string) (*Follower, *promotion.HighWater) {
	t.Helper()
	f, err := Open(filepath.Join(dir, "replica_state.json"), "root")
	if err != nil {
		t.Fatal(err)
	}
	useTestVerification(f)
	hw, err := promotion.OpenHighWater(dir, "testnet", "oracle-test")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.SetEpochHighWater(hw); err != nil {
		t.Fatal(err)
	}
	return f, hw
}

// promoted syncs epoch 1 / seq 1, then the promoted active's epoch 2 / seq 2.
func promoted(t *testing.T, f *Follower, source fakeSource) fakeSource {
	t.Helper()
	if err := f.Sync(context.Background(), source); err != nil {
		t.Fatalf("sync epoch 1: %v", err)
	}
	next := source
	next.head.Head.Epoch = 2
	next.head.Head.Seq = 2
	next.head.Head.PrevHeadHash = "head-1"
	if err := f.Sync(context.Background(), next); err != nil {
		t.Fatalf("sync promoted epoch 2: %v", err)
	}
	return next
}

func TestStaleEpochHeadRefusedStateRootKept(t *testing.T) {
	source, _ := signedSource(t)
	f, hw := fencedFollower(t, t.TempDir())
	newActive := promoted(t, f, source)
	if hw.Epoch() != 2 {
		t.Fatalf("high-water after promotion = %d, want 2", hw.Epoch())
	}
	before := f.Snapshot()

	// The fenced old active keeps signing epoch-1 heads with the same key: one
	// at the promoted head's sequence (a "fork" by sequence alone) and one
	// extending it. Both are refused by the epoch rule only.
	for name, h := range map[string]replication.Head{
		"same sequence": func() replication.Head { x := newActive.head.Head; x.Epoch = 1; x.MMRRoot = "00"; return x }(),
		"extending": func() replication.Head {
			x := newActive.head.Head
			x.Epoch = 1
			x.Seq = 3
			x.PrevHeadHash = "head-1"
			return x
		}(),
	} {
		old := newActive
		old.head = replication.SignedHead{Head: h}
		err := f.Sync(context.Background(), old)
		if !errors.Is(err, ErrStaleEpoch) {
			t.Fatalf("%s: old-active epoch-1 head: err = %v, want ErrStaleEpoch", name, err)
		}
		if errors.Is(err, replication.ErrDiverged) {
			t.Fatalf("%s: stale head reported as divergence: %v", name, err)
		}
		st := f.Status()
		if st.Diverged {
			t.Fatalf("%s: stale head marked the follower diverged", name)
		}
		if st.EpochRefusal != "stale_epoch" || st.EpochHighWater != 2 {
			t.Fatalf("%s: status = %+v, want epoch_refusal stale_epoch at high-water 2", name, st)
		}
		after := f.Snapshot()
		if after.Head.Head != before.Head.Head || after.Head.Head.StateRoot != before.Head.Head.StateRoot || len(after.Records) != len(before.Records) {
			t.Fatalf("%s: state moved on a stale head: before=%+v after=%+v", name, before.Head.Head, after.Head.Head)
		}
	}
	// The current chain still follows, and an applied head clears the refusal.
	next := newActive
	next.head.Head.Seq = 3
	next.head.Head.PrevHeadHash = "head-1"
	if err := f.Sync(context.Background(), next); err != nil {
		t.Fatalf("epoch-2 successor after refusals: %v", err)
	}
	if st := f.Status(); st.EpochRefusal != "" || st.HeadSeq != 3 {
		t.Fatalf("status after applying epoch 2 seq 3 = %+v", st)
	}
}

func TestEpochHighWaterSurvivesRestart(t *testing.T) {
	source, _ := signedSource(t)
	dir := t.TempDir()
	f, _ := fencedFollower(t, dir)
	newActive := promoted(t, f, source)

	// A restarted standby reads the persisted high-water: an epoch-1 head
	// that a fresh in-memory value would accept is still refused.
	f2, hw2 := fencedFollower(t, dir)
	if hw2.Epoch() != 2 {
		t.Fatalf("reopened high-water = %d, want 2", hw2.Epoch())
	}
	old := newActive
	old.head.Head.Epoch = 1
	old.head.Head.Seq = 3
	old.head.Head.PrevHeadHash = "head-1"
	if err := f2.Sync(context.Background(), old); !errors.Is(err, ErrStaleEpoch) {
		t.Fatalf("after restart, old-active head: err = %v, want ErrStaleEpoch", err)
	}
	if got := f2.Snapshot().Head.Head.Seq; got != 2 {
		t.Fatalf("after restart, mirror head seq = %d, want 2", got)
	}
}

func TestEpochGapNotApplied(t *testing.T) {
	source, _ := signedSource(t)
	f, hw := fencedFollower(t, t.TempDir())
	if err := f.Sync(context.Background(), source); err != nil {
		t.Fatal(err)
	}
	skip := source
	skip.head.Head.Epoch = 3
	skip.head.Head.Seq = 2
	skip.head.Head.PrevHeadHash = "head-1"
	err := f.Sync(context.Background(), skip)
	if !errors.Is(err, ErrEpochGap) {
		t.Fatalf("epoch 1 -> 3: err = %v, want ErrEpochGap", err)
	}
	if st := f.Status(); st.Diverged || st.HeadSeq != 1 || st.EpochRefusal != "epoch_gap" {
		t.Fatalf("epoch gap: status = %+v, want head 1, not diverged, epoch_gap", st)
	}
	if hw.Epoch() != 1 {
		t.Fatalf("epoch gap raised the high-water to %d", hw.Epoch())
	}
}

func TestEpochZeroHeadRefused(t *testing.T) {
	source, _ := signedSource(t)
	f, hw := fencedFollower(t, t.TempDir())
	zero := source
	zero.head.Head.Epoch = 0
	if err := f.Sync(context.Background(), zero); !errors.Is(err, ErrEpochInvalid) {
		t.Fatalf("epoch 0 head: err = %v, want ErrEpochInvalid", err)
	}
	if f.Status().HeadSeq != 0 || hw.Epoch() != 0 {
		t.Fatalf("epoch 0 head moved the mirror or the high-water: %+v hw=%d", f.Status(), hw.Epoch())
	}
}

func TestEpochHighWaterBootstrapsFromSnapshot(t *testing.T) {
	source, _ := signedSource(t)
	dir := t.TempDir()
	f, _ := fencedFollower(t, dir)
	newActive := promoted(t, f, source)

	// Lose the high-water file (e.g. a crash between the durable apply and
	// Raise, or a restore): n3 starts at max(persisted, snapshot head epoch).
	if err := os.Rename(filepath.Join(dir, promotion.HighWaterFile), filepath.Join(dir, "moved-aside.json")); err != nil {
		t.Fatal(err)
	}
	f2, hw2 := fencedFollower(t, dir)
	if hw2.Epoch() != 2 {
		t.Fatalf("bootstrapped high-water = %d, want the snapshot head epoch 2", hw2.Epoch())
	}
	old := newActive
	old.head.Head.Epoch = 1
	old.head.Head.Seq = 3
	old.head.Head.PrevHeadHash = "head-1"
	if err := f2.Sync(context.Background(), old); !errors.Is(err, ErrStaleEpoch) {
		t.Fatalf("bootstrapped follower, old-active head: err = %v, want ErrStaleEpoch", err)
	}
}

func TestStaleSourceSkippedForCurrentSource(t *testing.T) {
	source, _ := signedSource(t)
	f, _ := fencedFollower(t, t.TempDir())
	newActive := promoted(t, f, source)
	stale := newActive
	stale.head.Head.Epoch = 1
	stale.head.Head.Seq = 3
	stale.head.Head.PrevHeadHash = "head-1"
	current := newActive
	current.head.Head.Seq = 3
	current.head.Head.PrevHeadHash = "head-1"
	if err := f.SyncSources(context.Background(), []Source{stale, current}); err != nil {
		t.Fatalf("stale first source must not stop the pull: %v", err)
	}
	if st := f.Status(); st.HeadSeq != 3 || st.Diverged || st.Paused {
		t.Fatalf("status = %+v, want head 3 from the current source", st)
	}
}
