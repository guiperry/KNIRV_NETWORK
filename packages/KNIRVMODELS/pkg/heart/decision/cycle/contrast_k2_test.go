package cycle

// T-276 (K2): class-scoped ledger keys, contrast lines and the contrast log.
// Helpers g2Bronze, g2Materialize and g2Outbox come from g2_ledger_test.go.

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"knirvmodels/pkg/hashing/schema"
)

func k2Admitted(t *testing.T) (work string, eps []schema.SupervisionEpisode) {
	t.Helper()
	bronze, work := t.TempDir(), t.TempDir()
	g2Bronze(t, bronze, 3)
	return work, g2Materialize(t, bronze, work)
}

// TestAdmissionRecordClassRoundTrip: class and confirmation digest survive a JSON
// round trip, and a legacy line with no class still reads as gold.
func TestAdmissionRecordClassRoundTrip(t *testing.T) {
	in := AdmissionRecord{Kind: KindAdmit, EpisodeID: "e1", Class: LedgerClassContrast, ConfirmationDigest: "d1", AdmittedAt: time.Unix(1, 0).UTC()}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var out AdmissionRecord
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	if out.Class != LedgerClassContrast || out.ConfirmationDigest != "d1" {
		t.Fatalf("round trip lost class or digest: %+v", out)
	}
	work, _ := k2Admitted(t)
	st, err := readLedger(filepath.Join(work, LedgerFile))
	if err != nil {
		t.Fatal(err)
	}
	if len(st.admitted) == 0 || len(st.contrast) != 0 {
		t.Fatalf("legacy gold lines read wrong: gold=%d contrast=%d", len(st.admitted), len(st.contrast))
	}
}

// TestContentKeyClassScoped: the same episode keys differently per class and per
// override key; gold keeps the legacy ContentKey.
func TestContentKeyClassScoped(t *testing.T) {
	_, eps := k2Admitted(t)
	ep := eps[0]
	if ContentKeyFor(ep, LedgerClassGold, "") != ContentKey(ep) {
		t.Fatal("gold content key changed: legacy tombstones would stop matching")
	}
	if ContentKeyFor(ep, LedgerClassContrast, "") == ContentKey(ep) {
		t.Fatal("contrast key equals the gold key")
	}
	if ContentKeyFor(ep, LedgerClassContrast, "o1") == ContentKeyFor(ep, LedgerClassContrast, "o2") {
		t.Fatal("override key does not scope the contrast key")
	}
}

// TestTombstoneClassScoped: a gold withdrawal does not remove a contrast
// admission of the same episode; a contrast record is written after it.
func TestTombstoneClassScoped(t *testing.T) {
	work, eps := k2Admitted(t)
	ep := eps[0]
	if err := Withdraw(work, ep.EpisodeID, "gold label wrong"); err != nil {
		t.Fatal(err)
	}
	if err := RecordContrast(work, ep, "owner_override", "digest-1", "", time.Unix(2, 0)); err != nil {
		t.Fatalf("contrast after gold withdrawal refused: %v", err)
	}
	st, err := readLedger(filepath.Join(work, LedgerFile))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := st.contrast[ep.EpisodeID]; !ok {
		t.Fatal("gold withdrawal removed the contrast admission")
	}
	if st.withdrawn(ep.EpisodeID, LedgerClassContrast, ContentKeyFor(ep, LedgerClassContrast, "")) {
		t.Fatal("gold tombstone matched the contrast class")
	}
}

// TestContrastLedgerAtomicWithAdmit: a failure in either write leaves neither line.
func TestContrastLedgerAtomicWithAdmit(t *testing.T) {
	t.Run("contrast log fails", func(t *testing.T) {
		work, eps := k2Admitted(t)
		old := contrastAppend
		contrastAppend = func(string, []any) error { return errors.New("injected contrast log failure") }
		defer func() { contrastAppend = old }()
		if err := RecordContrast(work, eps[1], "owner_override", "d", "", time.Unix(3, 0)); err == nil {
			t.Fatal("contrast log failure not reported")
		}
		st, _ := readLedger(filepath.Join(work, LedgerFile))
		if len(st.contrast) != 0 {
			t.Fatal("ledger has a contrast line after a contrast log failure")
		}
	})
	t.Run("ledger fails rolls back the log", func(t *testing.T) {
		work, eps := k2Admitted(t)
		old := contrastLedgerAppend
		contrastLedgerAppend = func(string, []any) error { return errors.New("injected ledger failure") }
		defer func() { contrastLedgerAppend = old }()
		if err := RecordContrast(work, eps[1], "owner_override", "d", "", time.Unix(3, 0)); err == nil {
			t.Fatal("ledger failure not reported")
		}
		if n, err := fileSize(filepath.Join(work, ContrastFile)); err != nil || n != 0 {
			t.Fatalf("contrast log kept a line after a ledger failure: size=%d err=%v", n, err)
		}
	})
}

// TestOutboxNeverGetsContrast: a contrast admission never produces an outbox line.
func TestOutboxNeverGetsContrast(t *testing.T) {
	work, eps := k2Admitted(t)
	before, _ := g2Outbox(t, work) // eps[2] already has its gold entry
	if err := RecordContrast(work, eps[2], "owner_override", "d", "", time.Unix(4, 0)); err != nil {
		t.Fatal(err)
	}
	pending, _ := g2Outbox(t, work)
	if pending[eps[2].EpisodeID] != before[eps[2].EpisodeID] {
		t.Fatal("contrast admission was enqueued to the feed outbox")
	}
}

// TestContrastRefusedWithoutDigest: no owner confirmation digest, no contrast line.
func TestContrastRefusedWithoutDigest(t *testing.T) {
	work, eps := k2Admitted(t)
	if err := RecordContrast(work, eps[1], "owner_override", "", "", time.Unix(5, 0)); !errors.Is(err, ErrContrastUnconfirmed) {
		t.Fatalf("missing digest: %v, want ErrContrastUnconfirmed", err)
	}
	if _, err := os.Stat(filepath.Join(work, ContrastFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("contrast log written without a digest")
	}
}
