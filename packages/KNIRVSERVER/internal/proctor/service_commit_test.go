package proctor

import (
	"errors"
	"math/big"
	"testing"
)

// Q508 X5: the committed spend is saved BEFORE a request is recorded, restored when a
// Proctor is created again after a restart, and a store failure refuses (fail closed).

type commitFake struct {
	m        map[string]*big.Int
	loadErr  error
	saveErr  error
	loadNeg  bool
	saves    int
	lastSave *big.Int
}

func (c *commitFake) LoadCommitted(id string) (*big.Int, error) {
	if c.loadErr != nil {
		return nil, c.loadErr
	}
	if c.loadNeg {
		return big.NewInt(-1), nil
	}
	if v, ok := c.m[id]; ok {
		return new(big.Int).Set(v), nil
	}
	return nil, nil // nothing stored yet
}

func (c *commitFake) SaveCommitted(id string, total *big.Int) error {
	if c.saveErr != nil {
		return c.saveErr
	}
	c.saves++
	c.lastSave = new(big.Int).Set(total)
	c.m[id] = new(big.Int).Set(total)
	return nil
}

func commitProctor(t *testing.T, cs *commitFake) (*Proctor, GrantRef) {
	t.Helper()
	g := svcGrant("conn-a", "proctor-a", "cortex-a") // cap 100 NRN
	s, err := NewService(ServiceConfig{ServerID: "server-1", Facts: svcFacts{"conn-a": g}, Commits: cs})
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.ProctorFor("conn-a")
	if err != nil {
		t.Fatalf("ProctorFor: %v", err)
	}
	return p, g
}

func TestCommittedSpendIsSavedFirstAndSurvivesARestart(t *testing.T) {
	cs := &commitFake{m: map[string]*big.Int{}}
	p, g := commitProctor(t, cs)
	if _, err := p.Check(g, svcReq("r1", "conn-a", 60), svcNow); err != nil {
		t.Fatal(err)
	}
	if cs.lastSave.Cmp(NRNToBaseUnits(60)) != 0 {
		t.Fatalf("saved %s, want 60 NRN in base units", cs.lastSave)
	}
	if _, err := p.Check(g, svcReq("r2", "conn-a", 30), svcNow); err != nil {
		t.Fatal(err)
	}
	if cs.lastSave.Cmp(NRNToBaseUnits(90)) != 0 {
		t.Fatalf("saved %s, want 90 NRN in base units (a running total)", cs.lastSave)
	}

	// "Restart": a new Service and Proctor over the same store, no request records.
	p2, g2 := commitProctor(t, cs)
	if p2.CommittedBaseUnits().Cmp(NRNToBaseUnits(90)) != 0 || p2.CommittedNRN() != 90 {
		t.Fatalf("restored committed = %s (%d NRN), want 90", p2.CommittedBaseUnits(), p2.CommittedNRN())
	}
	if _, err := p2.Check(g2, svcReq("r3", "conn-a", 11), svcNow); !errors.Is(err, ErrOverCap) {
		t.Fatalf("11 NRN with 10 left after a restart: %v, want ErrOverCap (the cap stays used)", err)
	}
	if _, err := p2.Check(g2, svcReq("r4", "conn-a", 10), svcNow); err != nil {
		t.Fatalf("the last 10 NRN: %v", err)
	}
	if _, err := p2.Check(g2, svcReq("r5", "conn-a", 1), svcNow); !errors.Is(err, ErrOverCap) {
		t.Fatalf("one past the cap: %v, want ErrOverCap", err)
	}
}

func TestSaveFailureRefusesTheRequestAndRecordsNothing(t *testing.T) {
	cs := &commitFake{m: map[string]*big.Int{}, saveErr: errors.New("disk full")}
	p, g := commitProctor(t, cs)
	if _, err := p.Check(g, svcReq("r1", "conn-a", 5), svcNow); !errors.Is(err, ErrCommitStore) {
		t.Fatalf("save failure: %v, want ErrCommitStore", err)
	}
	if len(p.Requests()) != 0 || p.CommittedBaseUnits().Sign() != 0 {
		t.Fatalf("a refused request left state behind: %d records, committed %s", len(p.Requests()), p.CommittedBaseUnits())
	}
	// The same request id works once the store is back (nothing half-recorded).
	cs.saveErr = nil
	if _, err := p.Check(g, svcReq("r1", "conn-a", 5), svcNow); err != nil {
		t.Fatalf("retry after the store recovered: %v", err)
	}
	if p.CommittedBaseUnits().Cmp(NRNToBaseUnits(5)) != 0 {
		t.Fatalf("committed = %s", p.CommittedBaseUnits())
	}
}

func TestLoadFailureOrNonsenseRefusesTheConnection(t *testing.T) {
	for name, cs := range map[string]*commitFake{
		"load error":      {m: map[string]*big.Int{}, loadErr: errors.New("unreadable")},
		"negative amount": {m: map[string]*big.Int{}, loadNeg: true},
	} {
		g := svcGrant("conn-a", "proctor-a", "cortex-a")
		s, err := NewService(ServiceConfig{ServerID: "server-1", Facts: svcFacts{"conn-a": g}, Commits: cs})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.ProctorFor("conn-a"); !errors.Is(err, ErrCommitStore) {
			t.Errorf("%s: %v, want ErrCommitStore", name, err)
		}
	}
}

func TestOnlyRealSpendIsSavedOnce(t *testing.T) {
	cs := &commitFake{m: map[string]*big.Int{}}
	p, g := commitProctor(t, cs)
	if _, err := p.Check(g, svcReq("zero", "conn-a", 0), svcNow); err != nil {
		t.Fatal(err)
	}
	if cs.saves != 0 {
		t.Fatalf("a zero-spend request wrote to the store (%d saves)", cs.saves)
	}
	if _, err := p.Check(g, svcReq("r1", "conn-a", 5), svcNow); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Check(g, svcReq("r1", "conn-a", 5), svcNow); err != nil { // a retry
		t.Fatal(err)
	}
	if cs.saves != 1 {
		t.Fatalf("a retry saved again: %d saves, want 1", cs.saves)
	}
	if _, err := p.Check(g, svcReq("big", "conn-a", 101), svcNow); !errors.Is(err, ErrOverCap) {
		t.Fatal(err)
	}
	bad := svcReq("scope", "conn-a", 1)
	bad.Resource = "knirv://skill/other"
	if _, err := p.Check(g, bad, svcNow); !errors.Is(err, ErrOutOfScope) {
		t.Fatal(err)
	}
	if cs.saves != 1 {
		t.Fatalf("a refused request saved: %d saves, want 1", cs.saves)
	}
}
