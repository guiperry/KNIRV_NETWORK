package connection

import (
	"errors"
	"fmt"
	"math/big"
	"path/filepath"
	"sync"
	"testing"
)

// T-233 S2b: ReleaseCommitted is the one lowering write of the committed spend.

func relSetup(t *testing.T, path string, raise int64) (*Service, Connection) {
	t.Helper()
	st, err := OpenFileStore(path)
	if err != nil {
		t.Fatal(err)
	}
	s := scopeService(t, st, &countingVerifier{refs: fakeVerifier{"G1": scoped("g1", "cortex-a", "stem-1", res12, actI)}}, "rel")
	c := bindScoped(t, s, "G1")
	if raise > 0 {
		if err := s.RaiseCommitted(c.ConnectionID, big.NewInt(raise)); err != nil {
			t.Fatal(err)
		}
	}
	return s, c
}

func relReopen(t *testing.T, path string) *Service {
	t.Helper()
	st, err := OpenFileStore(path)
	if err != nil {
		t.Fatal(err)
	}
	return scopeService(t, st, &countingVerifier{refs: fakeVerifier{"G1": scoped("g1", "cortex-a", "stem-1", res12, actI)}}, "reopen")
}

func relCommitted(t *testing.T, s *Service, id string) int64 {
	t.Helper()
	v, err := s.Committed(id)
	if err != nil {
		t.Fatal(err)
	}
	return v.Int64()
}

func relRow(t *testing.T, s *Service, id string) Connection {
	t.Helper()
	c, ok, err := s.store.Get(id)
	if err != nil || !ok {
		t.Fatalf("get %s: %v %v", id, ok, err)
	}
	return c
}

func TestReleaseCommittedLowersByExactlyTheAmount(t *testing.T) {
	s, c := relSetup(t, filepath.Join(t.TempDir(), "c.json"), 100)
	rec, again, err := s.ReleaseCommitted(c.ConnectionID, "r1", big.NewInt(30), big.NewInt(70), testNow)
	if err != nil || again {
		t.Fatalf("committed after release: the release call failed: %v again=%v", err, again)
	}
	if got := relCommitted(t, s, c.ConnectionID); got != 70 {
		t.Fatalf("committed after release = %d, want 70 (100 - 30)", got)
	}
	want := CommitRelease{RequestID: "r1", Occurrence: 1, AmountBaseUnits: "30", BeforeBaseUnits: "100", AfterBaseUnits: "70", ReleasedAtUnix: testNow.Unix()}
	if rec != want {
		t.Fatalf("committed after release: record %+v, want %+v", rec, want)
	}
	// raising afterwards works from the lowered amount
	if err := s.RaiseCommitted(c.ConnectionID, big.NewInt(80)); err != nil || relCommitted(t, s, c.ConnectionID) != 80 {
		t.Fatalf("raise after release: %v", err)
	}
}

func TestReleaseCommittedIsIdempotentByRequestID(t *testing.T) {
	s, c := relSetup(t, filepath.Join(t.TempDir(), "c.json"), 100)
	if _, _, err := s.ReleaseCommitted(c.ConnectionID, "r1", big.NewInt(30), big.NewInt(70), testNow); err != nil {
		t.Fatal(err)
	}
	rec, again, err := s.ReleaseCommitted(c.ConnectionID, "r1", big.NewInt(30), big.NewInt(70), testNow.Add(1))
	if err != nil || !again || rec.AfterBaseUnits != "70" {
		t.Fatalf("second release of r1: %v again=%v rec=%+v; want the first record, again=true", err, again, rec)
	}
	if got, n := relCommitted(t, s, c.ConnectionID), len(relRow(t, s, c.ConnectionID).CommitReleases); got != 70 || n != 1 {
		t.Fatalf("second release of r1 changed state: committed %d, %d records", got, n)
	}
	if _, _, err := s.ReleaseCommitted(c.ConnectionID, "r1", big.NewInt(5), big.NewInt(70), testNow); !errors.Is(err, ErrReleaseConflict) {
		t.Fatalf("same request, other amount: %v, want ErrReleaseConflict", err)
	}
	if got := relCommitted(t, s, c.ConnectionID); got != 70 {
		t.Fatalf("same request, other amount changed committed to %d", got)
	}
}

func TestReleaseCommittedNeverBelowZero(t *testing.T) {
	s, c := relSetup(t, filepath.Join(t.TempDir(), "c.json"), 10)
	if _, _, err := s.ReleaseCommitted(c.ConnectionID, "r1", big.NewInt(11), big.NewInt(-1), testNow); !errors.Is(err, ErrReleaseUnderflow) {
		t.Fatalf("release below zero: %v, want ErrReleaseUnderflow", err)
	}
	if got, n := relCommitted(t, s, c.ConnectionID), len(relRow(t, s, c.ConnectionID).CommitReleases); got != 10 || n != 0 {
		t.Fatalf("release below zero changed state: committed %d, %d records", got, n)
	}
	if _, _, err := s.ReleaseCommitted(c.ConnectionID, "r2", big.NewInt(10), big.NewInt(0), testNow); err != nil || relCommitted(t, s, c.ConnectionID) != 0 {
		t.Fatalf("release to exactly zero: %v", err)
	}
}

func TestReleaseCommittedSurvivesRestartAndIsAudited(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.json")
	s, c := relSetup(t, path, 100)
	if _, _, err := s.ReleaseCommitted(c.ConnectionID, "r1", big.NewInt(30), big.NewInt(70), testNow); err != nil {
		t.Fatalf("release not persisted or not audited: %v", err)
	}
	s2 := relReopen(t, path)
	if got := relCommitted(t, s2, c.ConnectionID); got != 70 {
		t.Fatalf("release not persisted or not audited: committed %d after restart, want 70", got)
	}
	rs := relRow(t, s2, c.ConnectionID).CommitReleases
	want := CommitRelease{RequestID: "r1", Occurrence: 1, AmountBaseUnits: "30", BeforeBaseUnits: "100", AfterBaseUnits: "70", ReleasedAtUnix: testNow.Unix()}
	if len(rs) != 1 || rs[0] != want {
		t.Fatalf("release not persisted or not audited: log after restart %+v", rs)
	}
	// still idempotent after the restart
	if _, again, err := s2.ReleaseCommitted(c.ConnectionID, "r1", big.NewInt(30), big.NewInt(70), testNow); err != nil || !again || relCommitted(t, s2, c.ConnectionID) != 70 {
		t.Fatalf("release not persisted or not audited: repeat after restart %v again=%v", err, again)
	}
}

func TestStoreRefusesAnyOtherShrink(t *testing.T) {
	s, c := relSetup(t, filepath.Join(t.TempDir(), "c.json"), 100)
	if _, _, err := s.ReleaseCommitted(c.ConnectionID, "r1", big.NewInt(30), big.NewInt(70), testNow); err != nil {
		t.Fatal(err)
	}
	row := relRow(t, s, c.ConnectionID) // committed 70, one record
	try := func(what string, edit func(c *Connection)) {
		t.Helper()
		w := clone(&row)
		edit(&w)
		if err := s.store.Put(w); !errors.Is(err, ErrStoreConflict) {
			t.Errorf("%s: Put = %v, want ErrStoreConflict", what, err)
		}
	}
	try("shrink without a release record", func(c *Connection) { c.CommittedBaseUnits = "60" })
	try("mismatched release record accepted", func(c *Connection) {
		c.CommittedBaseUnits = "60"
		c.CommitReleases = append(c.CommitReleases, CommitRelease{RequestID: "r2", Occurrence: 1, AmountBaseUnits: "5", BeforeBaseUnits: "70", AfterBaseUnits: "65"})
	})
	try("mismatched release record accepted (before)", func(c *Connection) {
		c.CommittedBaseUnits = "60"
		c.CommitReleases = append(c.CommitReleases, CommitRelease{RequestID: "r2", Occurrence: 1, AmountBaseUnits: "15", BeforeBaseUnits: "75", AfterBaseUnits: "60"})
	})
	try("release log rewritten", func(c *Connection) {
		c.CommitReleases[0].ReleasedAtUnix++
	})
	try("release log shortened", func(c *Connection) { c.CommitReleases = nil })
	try("two releases in one write", func(c *Connection) {
		c.CommittedBaseUnits = "50"
		c.CommitReleases = append(c.CommitReleases,
			CommitRelease{RequestID: "r2", Occurrence: 1, AmountBaseUnits: "10", BeforeBaseUnits: "70", AfterBaseUnits: "60"},
			CommitRelease{RequestID: "r3", Occurrence: 1, AmountBaseUnits: "10", BeforeBaseUnits: "60", AfterBaseUnits: "50"})
	})
	try("duplicate request id in the log", func(c *Connection) {
		c.CommittedBaseUnits = "40"
		c.CommitReleases = append(c.CommitReleases, CommitRelease{RequestID: "r1", Occurrence: 1, AmountBaseUnits: "30", BeforeBaseUnits: "70", AfterBaseUnits: "40"})
	})
	if got, n := relCommitted(t, s, c.ConnectionID), len(relRow(t, s, c.ConnectionID).CommitReleases); got != 70 || n != 1 {
		t.Fatalf("a refused write changed state: committed %d, %d records", got, n)
	}
	// the one allowed shape still passes
	ok := clone(&row)
	ok.CommittedBaseUnits = "60"
	ok.CommitReleases = append(ok.CommitReleases, CommitRelease{RequestID: "r2", Occurrence: 1, AmountBaseUnits: "10", BeforeBaseUnits: "70", AfterBaseUnits: "60"})
	if err := s.store.Put(ok); err != nil {
		t.Fatalf("one matching release record refused: %v", err)
	}
}

func TestReleaseCommittedMismatchRefusedBeforeWrite(t *testing.T) {
	s, c := relSetup(t, filepath.Join(t.TempDir(), "c.json"), 100)
	if _, _, err := s.ReleaseCommitted(c.ConnectionID, "r1", big.NewInt(30), big.NewInt(71), testNow); !errors.Is(err, ErrReleaseMismatch) {
		t.Fatalf("expected-total mismatch: %v, want ErrReleaseMismatch", err)
	}
	if got, n := relCommitted(t, s, c.ConnectionID), len(relRow(t, s, c.ConnectionID).CommitReleases); got != 100 || n != 0 {
		t.Fatalf("expected-total mismatch wrote: committed %d, %d records", got, n)
	}
}

func TestReleaseCommittedRefusals(t *testing.T) {
	s, c := relSetup(t, filepath.Join(t.TempDir(), "c.json"), 100)
	for name, f := range map[string]func() error{
		"empty request id": func() error { _, _, e := s.ReleaseCommitted(c.ConnectionID, "", big.NewInt(1), nil, testNow); return e },
		"control char id": func() error {
			_, _, e := s.ReleaseCommitted(c.ConnectionID, "r\x00", big.NewInt(1), nil, testNow)
			return e
		},
		"nil amount": func() error { _, _, e := s.ReleaseCommitted(c.ConnectionID, "r1", nil, nil, testNow); return e },
		"nil wantAfter": func() error {
			_, _, e := s.ReleaseCommitted(c.ConnectionID, "r1", big.NewInt(1), nil, testNow)
			return e
		},
		"zero amount": func() error {
			_, _, e := s.ReleaseCommitted(c.ConnectionID, "r1", big.NewInt(0), nil, testNow)
			return e
		},
		"negative amount": func() error {
			_, _, e := s.ReleaseCommitted(c.ConnectionID, "r1", big.NewInt(-1), nil, testNow)
			return e
		},
	} {
		if err := f(); !errors.Is(err, ErrBadRelease) {
			t.Errorf("%s: %v, want ErrBadRelease", name, err)
		}
	}
	if _, _, err := s.ReleaseCommitted("nope", "r1", big.NewInt(1), big.NewInt(0), testNow); !errors.Is(err, ErrUnknownConnection) {
		t.Errorf("unknown connection: %v", err)
	}
	if err := s.Disconnect(c.ConnectionID, testNow); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ReleaseCommitted(c.ConnectionID, "r1", big.NewInt(1), big.NewInt(99), testNow); !errors.Is(err, ErrDisconnected) {
		t.Errorf("disconnected: %v, want ErrDisconnected", err)
	}
	if got := relCommitted(t, s, c.ConnectionID); got != 100 {
		t.Fatalf("a refused release changed committed to %d", got)
	}
}

func TestReleaseCommittedConcurrent(t *testing.T) {
	s, c := relSetup(t, filepath.Join(t.TempDir(), "c.json"), 1000)
	if _, _, err := s.ReleaseCommitted(c.ConnectionID, "r0", big.NewInt(10), big.NewInt(990), testNow); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 5; j++ {
				// a repeat of the applied release: a no-op
				if _, again, err := s.ReleaseCommitted(c.ConnectionID, "r0", big.NewInt(10), big.NewInt(990), testNow); err != nil || !again {
					t.Errorf("concurrent repeat: %v again=%v", err, again)
				}
				// a stale expectation: refused, nothing written
				if _, _, err := s.ReleaseCommitted(c.ConnectionID, fmt.Sprintf("x%d-%d", i, j), big.NewInt(10), big.NewInt(1), testNow); !errors.Is(err, ErrReleaseMismatch) {
					t.Errorf("concurrent stale release: %v, want ErrReleaseMismatch", err)
				}
				if _, err := s.Committed(c.ConnectionID); err != nil {
					t.Error(err)
				}
			}
		}(i)
	}
	wg.Wait()
	if got, n := relCommitted(t, s, c.ConnectionID), len(relRow(t, s, c.ConnectionID).CommitReleases); got != 990 || n != 1 {
		t.Fatalf("concurrent release: committed %d, %d records; want 990 and 1", got, n)
	}
}

// R1 (t2h V): release, re-ask of the same id, release again. The second release is
// a NEW occurrence (the state moved since the first), not a repeat, so the store
// lowers again and stays equal to the caller's total.
func TestReleaseAfterReaskReleasesAgain(t *testing.T) {
	s, c := relSetup(t, filepath.Join(t.TempDir(), "c.json"), 65)
	if _, _, err := s.ReleaseCommitted(c.ConnectionID, "r2", big.NewInt(40), big.NewInt(25), testNow); err != nil {
		t.Fatal(err)
	}
	if err := s.RaiseCommitted(c.ConnectionID, big.NewInt(65)); err != nil { // the re-ask of r2
		t.Fatal(err)
	}
	rec, again, err := s.ReleaseCommitted(c.ConnectionID, "r2", big.NewInt(40), big.NewInt(25), testNow)
	if err != nil || again || rec.Occurrence != 2 || relCommitted(t, s, c.ConnectionID) != 25 {
		t.Fatalf("re-asked request not released: %v again=%v occurrence=%d committed=%d; want a 2nd release to 25", err, again, rec.Occurrence, relCommitted(t, s, c.ConnectionID))
	}
	// and that second release is now itself the repeatable state
	if _, again, err := s.ReleaseCommitted(c.ConnectionID, "r2", big.NewInt(40), big.NewInt(25), testNow); err != nil || !again {
		t.Fatalf("repeat of the 2nd release: %v again=%v", err, again)
	}
	if n := len(relRow(t, s, c.ConnectionID).CommitReleases); n != 2 {
		t.Fatalf("re-asked request not released: %d records, want 2", n)
	}
}
