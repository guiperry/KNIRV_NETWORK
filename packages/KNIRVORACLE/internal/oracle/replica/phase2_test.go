package replica

// Regression tests for tla/FINDINGS.md M4 and L2 (phase 2).

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/guiperry/knirv-sdk-go/replication"
)

// M4 (DivergedOnlyOnFork): data that does not match a valid signed head is a
// source fault. It must not mark the follower diverged, and the next source is
// tried.
func TestPhase2SourceDataFaultDoesNotDiverge(t *testing.T) {
	good, anchor := signedSource(t)
	bad := good
	bad.leaves = []string{"00000000000000000000000000000000000000000000000000000000000000ff"}
	f, err := Open(filepath.Join(t.TempDir(), "replica.json"), anchor)
	if err != nil {
		t.Fatal(err)
	}
	useTestVerification(f)
	err = f.Sync(context.Background(), bad)
	if err == nil || errors.Is(err, replication.ErrDiverged) || !errors.Is(err, ErrGap) || !errors.Is(err, ErrSourceFault) {
		t.Fatalf("bad source data: err=%v, want a source fault (ErrGap), not ErrDiverged", err)
	}
	if f.Status().Diverged {
		t.Fatal("source data fault marked the follower diverged")
	}
	// Falls through to the next (honest) source.
	if err := f.SyncSources(context.Background(), []Source{bad, good}); err != nil {
		t.Fatalf("SyncSources did not fall through to the honest source: %v", err)
	}
	if got := f.Status(); got.Diverged || got.HeadSeq != 1 {
		t.Fatalf("status after honest source: %+v", got)
	}
}

// A real fork (conflicting signed head at the same sequence) still diverges.
func TestPhase2ConflictingSignedHeadStillDiverges(t *testing.T) {
	source, anchor := signedSource(t)
	f, err := Open(filepath.Join(t.TempDir(), "replica.json"), anchor)
	if err != nil {
		t.Fatal(err)
	}
	useTestVerification(f)
	if err := f.Sync(context.Background(), source); err != nil {
		t.Fatal(err)
	}
	source.head.Head.StateRoot = "other"
	if err := f.Sync(context.Background(), source); !errors.Is(err, replication.ErrDiverged) || !f.Status().Diverged {
		t.Fatalf("fork not detected: %v", err)
	}
}

// L2 (ForkStaysDetected): a failed divergence write is retried until durable,
// and the reopened follower is still diverged.
func TestPhase2DivergenceWriteRetriedUntilDurable(t *testing.T) {
	source, anchor := signedSource(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "replica.json")
	f, err := Open(path, anchor)
	if err != nil {
		t.Fatal(err)
	}
	useTestVerification(f)
	if err := f.Sync(context.Background(), source); err != nil {
		t.Fatal(err)
	}
	// Make the sidecar write fail.
	f.path = filepath.Join(dir, "missing", "replica.json")
	source.head.Head.MMRRoot = "different"
	if err := f.Sync(context.Background(), source); !errors.Is(err, replication.ErrDiverged) {
		t.Fatalf("fork: %v", err)
	}
	if f.StatusDurable() {
		t.Fatal("failed divergence write reported durable")
	}
	// Still failing: Sync refuses to do anything else.
	if err := f.Sync(context.Background(), source); err == nil || f.StatusDurable() {
		t.Fatalf("retry with a failing disk: err=%v durable=%v", err, f.StatusDurable())
	}
	// Disk recovers: the next Sync makes the divergence durable first.
	f.path = path
	if err := f.Sync(context.Background(), source); !errors.Is(err, replication.ErrDiverged) {
		t.Fatalf("after recovery: %v", err)
	}
	if !f.StatusDurable() {
		t.Fatal("divergence not made durable after the disk recovered")
	}
	reopened, err := Open(path, anchor)
	if err != nil {
		t.Fatal(err)
	}
	if !reopened.Status().Diverged {
		t.Fatalf("restart lost the divergence: %+v", reopened.Status())
	}
}
