package proctor

import (
	"errors"
	"fmt"
	"math/big"
	"sync"
	"testing"
)

// T-233 S2a (SUP 22:57): Release(requestID) undoes one recorded request that never
// reached the broker, so a Decision whose feed record failed charges nothing.

// raiseOnlyStore behaves like the production CommitStore today
// (wiring.ConnectionCommits -> connection.RaiseCommitted): a lower value is refused.
type raiseOnlyStore struct{ commitFake }

func (r *raiseOnlyStore) SaveCommitted(id string, total *big.Int) error {
	if cur, ok := r.m[id]; ok && total.Cmp(cur) < 0 {
		return errors.New("committed amount can only grow")
	}
	return r.commitFake.SaveCommitted(id, total)
}

func relCheck(t *testing.T, p *Proctor, g GrantRef, id string, spend uint64) {
	t.Helper()
	if _, err := p.Check(g, svcReq(id, "conn-a", spend), svcNow); err != nil {
		t.Fatalf("Check %s: %v", id, err)
	}
}

func relIDs(p *Proctor) string {
	out := ""
	for _, d := range p.Requests() {
		out += d.Ticket.RequestID + ","
	}
	return out
}

func TestReleaseTwiceIsANoOp(t *testing.T) {
	cs := &commitFake{m: map[string]*big.Int{}}
	p, g := commitProctor(t, cs)
	relCheck(t, p, g, "r1", 25)
	relCheck(t, p, g, "r2", 10)
	if err := p.Release("r2"); err != nil {
		t.Fatalf("first release: %v", err)
	}
	saves := cs.saves
	if err := p.Release("r2"); err != nil {
		t.Fatalf("double release: second call returned %v, want a no-op", err)
	}
	if p.CommittedNRN() != 25 || cs.saves != saves || relIDs(p) != "r1," {
		t.Fatalf("double release: second call changed state: committed %d, saves %d->%d, records %s", p.CommittedNRN(), saves, cs.saves, relIDs(p))
	}
}

func TestReleaseDropsTheRecordExactly(t *testing.T) {
	p, g := svcOne(t)
	relCheck(t, p, g, "r1", 25)
	relCheck(t, p, g, "r2", 10)
	relCheck(t, p, g, "r3", 0) // a zero-spend request releases without a store write
	if err := p.Release("r2"); err != nil {
		t.Fatal(err)
	}
	if err := p.Release("r3"); err != nil {
		t.Fatal(err)
	}
	if got := relIDs(p); got != "r1," {
		t.Fatalf("released request still recorded (or another dropped): records %s, want r1,", got)
	}
	if p.CommittedNRN() != 25 {
		t.Fatalf("committed after release = %d, want 25", p.CommittedNRN())
	}
}

func TestReleaseRefusesATicketedRequest(t *testing.T) {
	cs := &commitFake{m: map[string]*big.Int{}}
	p, g := commitProctor(t, cs)
	relCheck(t, p, g, "r1", 25)
	if err := p.MarkTicketed("r1"); err != nil {
		t.Fatal(err)
	}
	if err := p.MarkTicketed("r1"); err != nil {
		t.Fatalf("marking twice: %v, want harmless", err)
	}
	saves := cs.saves
	if err := p.Release("r1"); !errors.Is(err, ErrTicketed) {
		t.Fatalf("ticketed request released: %v, want ErrTicketed", err)
	}
	if p.CommittedNRN() != 25 || relIDs(p) != "r1," || cs.saves != saves {
		t.Fatalf("ticketed request released: committed %d, records %s, saves %d->%d", p.CommittedNRN(), relIDs(p), saves, cs.saves)
	}
}

func TestReleaseSurvivesARestart(t *testing.T) {
	cs := &commitFake{m: map[string]*big.Int{}}
	p, g := commitProctor(t, cs)
	relCheck(t, p, g, "r1", 25)
	pre := p.CommittedBaseUnits()
	relCheck(t, p, g, "r2", 40)
	if err := p.Release("r2"); err != nil {
		t.Fatal(err)
	}
	// "Restart": a new Service and Proctor over the same store.
	p2, g2 := commitProctor(t, cs)
	if got := p2.CommittedBaseUnits(); got.Cmp(pre) != 0 {
		t.Fatalf("release lost on restart: committed %s after reopen, want the pre-call %s", got, pre)
	}
	if _, err := p2.Check(g2, svcReq("r9", "conn-a", 75), svcNow); err != nil {
		t.Fatalf("release lost on restart: the released 40 NRN are not usable again: %v", err)
	}
}

func TestReleaseStoreFailureChangesNothing(t *testing.T) {
	cs := &commitFake{m: map[string]*big.Int{}}
	p, g := commitProctor(t, cs)
	relCheck(t, p, g, "r1", 25)
	relCheck(t, p, g, "r2", 10)
	cs.saveErr = errors.New("disk full")
	if err := p.Release("r2"); !errors.Is(err, ErrCommitStore) {
		t.Fatalf("store failure: %v, want ErrCommitStore", err)
	}
	if p.CommittedNRN() != 35 || relIDs(p) != "r1,r2," {
		t.Fatalf("store failure changed state: committed %d, records %s", p.CommittedNRN(), relIDs(p))
	}
	cs.saveErr = nil
	if err := p.Release("r2"); err != nil || p.CommittedNRN() != 25 {
		t.Fatalf("release after the store is back: %v, committed %d", err, p.CommittedNRN())
	}

	// A raise-only store (today's production store) refuses the lower value: Release
	// fails closed and the charge stands.
	ro := &raiseOnlyStore{commitFake{m: map[string]*big.Int{}}}
	g3 := svcGrant("conn-a", "proctor-a", "cortex-a")
	s3, err := NewService(ServiceConfig{ServerID: "server-1", Facts: svcFacts{"conn-a": g3}, Commits: ro})
	if err != nil {
		t.Fatal(err)
	}
	p3, err := s3.ProctorFor("conn-a")
	if err != nil {
		t.Fatal(err)
	}
	relCheck(t, p3, g3, "r1", 25)
	if err := p3.Release("r1"); !errors.Is(err, ErrCommitStore) {
		t.Fatalf("store failure: raise-only store: %v, want ErrCommitStore", err)
	}
	if p3.CommittedNRN() != 25 || relIDs(p3) != "r1," || ro.m["conn-a"].Cmp(NRNToBaseUnits(25)) != 0 {
		t.Fatalf("store failure changed state: raise-only store: committed %d, records %s, stored %s", p3.CommittedNRN(), relIDs(p3), ro.m["conn-a"])
	}
}

func TestReleaseLowersCommittedByExactlyTheRequest(t *testing.T) {
	cs := &commitFake{m: map[string]*big.Int{}}
	p, g := commitProctor(t, cs)
	relCheck(t, p, g, "r1", 25)
	relCheck(t, p, g, "r2", 10)
	if err := p.Release("r2"); err != nil {
		t.Fatal(err)
	}
	want := NRNToBaseUnits(25)
	if p.CommittedBaseUnits().Cmp(want) != 0 || cs.lastSave.Cmp(want) != 0 {
		t.Fatalf("committed after release = %s (saved %s), want %s", p.CommittedBaseUnits(), cs.lastSave, want)
	}
	// the cap room is really back: 75 more fit, 76 do not
	if _, err := p.Check(g, svcReq("r3", "conn-a", 76), svcNow); !errors.Is(err, ErrOverCap) {
		t.Fatalf("committed after release too low: 76 NRN with 75 left: %v, want ErrOverCap", err)
	}
	relCheck(t, p, g, "r4", 75)
}

func TestReleaseFreesTheTableSlot(t *testing.T) {
	g := svcGrant("conn-a", "proctor-a", "cortex-a")
	s, err := NewService(ServiceConfig{ServerID: "server-1", Facts: svcFacts{"conn-a": g}, MaxRequests: 2})
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.ProctorFor("conn-a")
	if err != nil {
		t.Fatal(err)
	}
	relCheck(t, p, g, "r1", 1)
	relCheck(t, p, g, "r2", 1)
	if err := p.Release("r2"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Check(g, svcReq("r3", "conn-a", 1), svcNow); err != nil {
		t.Fatalf("table slot not freed by release: %v", err)
	}
	if _, err := p.Check(g, svcReq("r4", "conn-a", 1), svcNow); !errors.Is(err, ErrRequestTableFull) {
		t.Fatalf("table bound lost: %v, want ErrRequestTableFull", err)
	}
}

func TestReleaseNeverGoesBelowZero(t *testing.T) {
	p, g := svcOne(t)
	relCheck(t, p, g, "r1", 25)
	// An inconsistent total (less than the recorded ask) must refuse, never go negative.
	p.svc.mu.Lock()
	p.committed = NRNToBaseUnits(10)
	p.svc.mu.Unlock()
	if err := p.Release("r1"); !errors.Is(err, ErrReleaseUnderflow) {
		t.Fatalf("release below zero: %v, want ErrReleaseUnderflow", err)
	}
	if c := p.CommittedBaseUnits(); c.Sign() < 0 || c.Cmp(NRNToBaseUnits(10)) != 0 || relIDs(p) != "r1," {
		t.Fatalf("release below zero changed state: committed %s, records %s", c, relIDs(p))
	}
}

func TestReleaseRefusesAnUnknownRequest(t *testing.T) {
	p, g := svcOne(t)
	relCheck(t, p, g, "r1", 25)
	if err := p.Release("nope"); !errors.Is(err, ErrUnknownRequest) {
		t.Fatalf("unknown request released: %v, want ErrUnknownRequest", err)
	}
	if p.CommittedNRN() != 25 || relIDs(p) != "r1," {
		t.Fatalf("unknown request released: committed %d, records %s", p.CommittedNRN(), relIDs(p))
	}
}

func TestMarkTicketedRefusesAnUnknownRequest(t *testing.T) {
	p, g := svcOne(t)
	if err := p.MarkTicketed("r1"); !errors.Is(err, ErrUnknownRequest) {
		t.Fatalf("unknown request marked: %v, want ErrUnknownRequest", err)
	}
	relCheck(t, p, g, "r1", 25)
	if err := p.Release("r1"); err != nil {
		t.Fatalf("unknown request marked: a mark made before the request blocks its release: %v", err)
	}
}

func TestReleaseAfterAReaskReleasesAgain(t *testing.T) {
	p, g := svcOne(t)
	relCheck(t, p, g, "r1", 25)
	if err := p.Release("r1"); err != nil {
		t.Fatal(err)
	}
	relCheck(t, p, g, "r1", 25) // the caller retries the ask after a failed record
	if err := p.Release("r1"); err != nil {
		t.Fatal(err)
	}
	if p.CommittedNRN() != 0 || relIDs(p) != "" {
		t.Fatalf("re-asked request not released: committed %d, records %s", p.CommittedNRN(), relIDs(p))
	}
}

func TestReleaseConcurrentWithChecks(t *testing.T) {
	cs := &commitFake{m: map[string]*big.Int{}}
	p, g := commitProctor(t, cs)
	// commitFake is only called under the Service lock, so it needs no lock of its own.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				id := fmt.Sprintf("r%d-%d", i, j)
				if _, err := p.Check(g, svcReq(id, "conn-a", 5), svcNow); err != nil {
					continue // over the cap: fine
				}
				if j%2 == 0 {
					if err := p.Release(id); err != nil {
						t.Errorf("release %s: %v", id, err)
					}
				}
			}
		}(i)
	}
	wg.Wait()
	sum := new(big.Int)
	for _, d := range p.Requests() {
		sum.Add(sum, NRNToBaseUnits(d.Hold.AmountNRN))
	}
	if p.CommittedBaseUnits().Cmp(sum) != 0 || sum.Cmp(NRNToBaseUnits(100)) > 0 || cs.m["conn-a"].Cmp(sum) != 0 {
		t.Fatalf("concurrent release: committed %s, recorded sum %s, stored %s (cap 100 NRN)", p.CommittedBaseUnits(), sum, cs.m["conn-a"])
	}
}
