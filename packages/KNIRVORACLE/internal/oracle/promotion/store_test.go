package promotion

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// withSeams records the durable-write steps and can fail the file fsync.
func withSeams(t *testing.T, failFsync bool) *[]string {
	t.Helper()
	var steps []string
	oldF, oldO, oldD, oldR := fsyncFileFn, openDirFn, fsyncDirFn, renameFn
	fsyncFileFn = func(f *os.File) error {
		steps = append(steps, "fsync-file")
		if failFsync {
			return errors.New("injected fsync failure")
		}
		return f.Sync()
	}
	openDirFn = func(dir string) (*os.File, error) { return os.Open(dir) }
	fsyncDirFn = func(d *os.File) error { steps = append(steps, "fsync-dir"); return d.Sync() }
	renameFn = func(a, b string) error { steps = append(steps, "rename"); return os.Rename(a, b) }
	t.Cleanup(func() { fsyncFileFn, openDirFn, fsyncDirFn, renameFn = oldF, oldO, oldD, oldR })
	return &steps
}

func TestWriteRecordDurableOrder(t *testing.T) {
	dir := t.TempDir()
	steps := withSeams(t, false)
	r := validRecord(t)
	if err := WriteRecord(dir, r); err != nil {
		t.Fatalf("WriteRecord: %v", err)
	}
	got := strings.Join(*steps, ",")
	if got != "fsync-file,fsync-dir,rename,fsync-dir" {
		t.Fatalf("durable order %q", got)
	}
	back, err := ReadRecord(dir)
	if err != nil || back == nil || back.ToEpoch != 8 || len(back.Authorisation.Signatures) != 2 {
		t.Fatalf("ReadRecord: %+v %v", back, err)
	}
	fi, err := os.Stat(filepath.Join(dir, RecordFile))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("record mode: %v %v", fi, err)
	}
}

func TestWriteRecordFsyncFailureKeepsOldFile(t *testing.T) {
	dir := t.TempDir()
	first := validRecord(t)
	if err := WriteRecord(dir, first); err != nil {
		t.Fatal(err)
	}
	withSeams(t, true)
	second := first
	second.AbortedAtUnix, second.AbortReason = first.DecidedAtUnix+1, "operator cancel"
	if err := WriteRecord(dir, second); err == nil {
		t.Fatal("write with a failing fsync succeeded")
	}
	back, err := ReadRecord(dir)
	if err != nil || back.State() != StatePending {
		t.Fatalf("old record not kept: %+v %v", back, err)
	}
	if _, err := os.Stat(filepath.Join(dir, RecordFile+".tmp")); !os.IsNotExist(err) {
		t.Fatalf("temp file left behind: %v", err)
	}
}

func TestWriteRecordRefusesInvalid(t *testing.T) {
	dir := t.TempDir()
	r := validRecord(t)
	r.ToEpoch = 10
	if err := WriteRecord(dir, r); !errors.Is(err, ErrInvalidRecord) {
		t.Fatalf("invalid record written: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, RecordFile)); !os.IsNotExist(err) {
		t.Fatalf("file exists after a refused write: %v", err)
	}
}

func TestReadRecordCorruptFailsClosed(t *testing.T) {
	dir := t.TempDir()
	if rec, err := ReadRecord(dir); rec != nil || err != nil {
		t.Fatalf("missing file: %+v %v, want nil nil", rec, err)
	}
	for name, body := range map[string]string{
		"garbage":   "not json",
		"empty":     "",
		"truncated": `{"schema":"knirv.oracle.promotion.v1"`,
		"invalid":   `{"schema":"knirv.oracle.promotion.v1"}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, RecordFile), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		rec, err := ReadRecord(dir)
		if err == nil || rec != nil {
			t.Fatalf("%s: corrupt record read as %+v, %v", name, rec, err)
		}
	}
}

func TestHighWaterPersistsAcrossReopen(t *testing.T) {
	dir := t.TempDir()
	h, err := OpenHighWater(dir, testNet, testChain)
	if err != nil || h.Epoch() != 0 {
		t.Fatalf("fresh: %v %v", h, err)
	}
	for _, e := range []uint64{3, 4} {
		if err := h.Raise(e); err != nil {
			t.Fatalf("Raise(%d): %v", e, err)
		}
	}
	h2, err := OpenHighWater(dir, testNet, testChain)
	if err != nil || h2.Epoch() != 4 {
		t.Fatalf("reopen: %v %v, want 4", h2.Epoch(), err)
	}
}

// Kills "compare the epoch with itself instead of the persisted high-water"
// (design M2) at the E1 layer: a reopened high-water must still refuse.
func TestStaleEpochAgainstPersistedHighWater(t *testing.T) {
	dir := t.TempDir()
	h, _ := OpenHighWater(dir, testNet, testChain)
	if err := h.Raise(8); err != nil {
		t.Fatal(err)
	}
	h2, err := OpenHighWater(dir, testNet, testChain)
	if err != nil {
		t.Fatal(err)
	}
	if c := h2.Classify(7); c != ClassStale {
		t.Fatalf("epoch 7 against persisted 8: %s, want stale_epoch", c)
	}
	if c := h2.Classify(8); c != ClassSame {
		t.Fatalf("epoch 8 against persisted 8: %s, want same_epoch", c)
	}
}

func TestHighWaterNeverDecreases(t *testing.T) {
	dir := t.TempDir()
	h, _ := OpenHighWater(dir, testNet, testChain)
	if err := h.Raise(5); err != nil {
		t.Fatal(err)
	}
	if err := h.Raise(4); !errors.Is(err, ErrHighWaterDecrease) {
		t.Fatalf("Raise(4) after 5: %v, want ErrHighWaterDecrease", err)
	}
	if err := h.Raise(5); err != nil {
		t.Fatalf("Raise(equal) must be a no-op: %v", err)
	}
	if err := h.Raise(7); err == nil {
		t.Fatal("Raise jumped two epochs")
	}
	if err := h.Raise(0); !errors.Is(err, ErrEpochZero) {
		t.Fatalf("Raise(0): %v", err)
	}
	h2, _ := OpenHighWater(dir, testNet, testChain)
	if h.Epoch() != 5 || h2.Epoch() != 5 {
		t.Fatalf("memory %d disk %d, want 5", h.Epoch(), h2.Epoch())
	}
	if err := h.Bootstrap(3); err != nil || h.Epoch() != 5 {
		t.Fatalf("Bootstrap lower: %v %d", err, h.Epoch())
	}
}

// n3: an empty high-water accepts the first verified head; an existing one
// starts at max(persisted, snapshot head epoch).
func TestHighWaterBootstrap(t *testing.T) {
	dir := t.TempDir()
	h, _ := OpenHighWater(dir, testNet, testChain)
	if c := h.Classify(9); c != ClassNext {
		t.Fatalf("empty high-water, head 9: %s, want next_epoch", c)
	}
	if err := h.Bootstrap(9); err != nil || h.Epoch() != 9 {
		t.Fatalf("Bootstrap(9): %v %d", err, h.Epoch())
	}
	if err := h.Bootstrap(12); err != nil || h.Epoch() != 12 {
		t.Fatalf("Bootstrap(12) over 9: %v %d", err, h.Epoch())
	}
}

func TestClassifyEpoch(t *testing.T) {
	for _, tc := range []struct {
		hw, head uint64
		want     Class
	}{
		{0, 0, ClassInvalid},
		{5, 0, ClassInvalid},
		{0, 1, ClassNext},
		{0, 40, ClassNext},
		{5, 4, ClassStale},
		{5, 1, ClassStale},
		{5, 5, ClassSame},
		{5, 6, ClassNext},
		{5, 7, ClassGap},
		{5, ^uint64(0), ClassGap},
	} {
		if got := ClassifyEpoch(tc.hw, tc.head); got != tc.want {
			t.Fatalf("ClassifyEpoch(%d, %d) = %s, want %s", tc.hw, tc.head, got, tc.want)
		}
	}
}

func TestHighWaterRaiseFailureKeepsMemory(t *testing.T) {
	dir := t.TempDir()
	h, _ := OpenHighWater(dir, testNet, testChain)
	if err := h.Raise(2); err != nil {
		t.Fatal(err)
	}
	withSeams(t, true)
	if err := h.Raise(3); err == nil {
		t.Fatal("Raise with a failing fsync succeeded")
	}
	if h.Epoch() != 2 {
		t.Fatalf("memory moved to %d before disk", h.Epoch())
	}
}

func TestHighWaterWrongNetworkOrCorruptRefused(t *testing.T) {
	dir := t.TempDir()
	h, _ := OpenHighWater(dir, testNet, testChain)
	if err := h.Raise(3); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenHighWater(dir, "other", testChain); !errors.Is(err, ErrWrongNetwork) {
		t.Fatalf("other network: %v", err)
	}
	if _, err := OpenHighWater(dir, testNet, "other"); !errors.Is(err, ErrWrongNetwork) {
		t.Fatalf("other chain: %v", err)
	}
	p := filepath.Join(dir, HighWaterFile)
	for name, body := range map[string]string{
		"garbage":  "x",
		"zero":     `{"schema":"knirv.oracle.epoch-high-water.v2","network_id":"knirv-testnet","oracle_chain_id":"knirv-oracle-1","epoch":0}`,
		"schema":   `{"schema":"v0","network_id":"knirv-testnet","oracle_chain_id":"knirv-oracle-1","epoch":3}`,
		"unknown":  `{"schema":"knirv.oracle.epoch-high-water.v2","network_id":"knirv-testnet","oracle_chain_id":"knirv-oracle-1","epoch":3,"x":1}`,
		"trailing": `{"schema":"knirv.oracle.epoch-high-water.v2","network_id":"knirv-testnet","oracle_chain_id":"knirv-oracle-1","epoch":3}{}`,
	} {
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := OpenHighWater(dir, testNet, testChain); err == nil {
			t.Fatalf("%s high-water accepted", name)
		}
	}
}

func TestHighWaterConcurrentRaise(t *testing.T) {
	dir := t.TempDir()
	h, _ := OpenHighWater(dir, testNet, testChain)
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for e := uint64(1); e <= 20; e++ {
				_ = h.Raise(e)
				_ = h.Classify(e)
				_ = h.Epoch()
			}
		}()
	}
	wg.Wait()
	h2, err := OpenHighWater(dir, testNet, testChain)
	if err != nil || h.Epoch() != 20 || h2.Epoch() != 20 {
		t.Fatalf("after concurrent raises: memory %d disk %d %v, want 20", h.Epoch(), h2.Epoch(), err)
	}
}
