package wiring

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"knirv-server/internal/cortex/connection"
	"knirv-server/internal/proctor"
)

// T-233 S2b end to end: Proctor.Release reaches the production store through
// ConnectionCommits.ReleaseCommitted, keyed by request id, persisted and logged.

type relAudit struct{ lines []string }

func (a *relAudit) logf(format string, args ...any) {
	a.lines = append(a.lines, fmt.Sprintf(format, args...))
}

func openAllRel(t *testing.T, path string, pub []byte, audit *relAudit) (*connection.Service, *proctor.Service, *ProctorFacts) {
	t.Helper()
	st, err := connection.OpenFileStore(path)
	if err != nil {
		t.Fatal(err)
	}
	conns, err := connection.NewServiceWithStore("server-1", newVerifier(t, pub), nil, st)
	if err != nil {
		t.Fatal(err)
	}
	facts, err := NewProctorFacts(conns, func() time.Time { return base })
	if err != nil {
		t.Fatal(err)
	}
	commits, err := NewConnectionCommits(conns)
	if err != nil {
		t.Fatal(err)
	}
	if audit != nil {
		commits.SetAuditLog(audit.logf)
	}
	svc, err := proctor.NewService(proctor.ServiceConfig{ServerID: "server-1", Facts: facts, Commits: commits})
	if err != nil {
		t.Fatal(err)
	}
	return conns, svc, facts
}

func TestProctorReleaseLowersTheConnectionStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "connections.json")
	raw, pub := signedGrant(t, sampleGrant())
	audit := &relAudit{}
	conns, svc, facts := openAllRel(t, path, pub, audit)
	c, err := conns.Bind(connection.BindRequest{CortexID: "cortex-1", StemID: "stem-1", Grant: raw}, base)
	if err != nil {
		t.Fatal(err)
	}
	p, err := svc.ProctorFor(c.ConnectionID)
	if err != nil {
		t.Fatal(err)
	}
	g, _ := facts.GrantRefFor(c.ConnectionID)
	for _, r := range []struct {
		id    string
		spend uint64
	}{{"r1", 25}, {"r2", 10}} {
		if _, err := p.Check(g, commitReq(r.id, c.ConnectionID, r.spend), base); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.Release("r2"); err != nil {
		t.Fatalf("proctor release did not reach the connection store: %v", err)
	}
	stored, err := conns.Committed(c.ConnectionID)
	if err != nil || stored.Cmp(proctor.NRNToBaseUnits(25)) != 0 {
		t.Fatalf("proctor release did not reach the connection store: stored %v, %v; want 25 NRN", stored, err)
	}
	if err := p.Release("r2"); err != nil {
		t.Fatalf("second release: %v", err)
	}
	if len(audit.lines) != 1 || !strings.Contains(audit.lines[0], "request r2") || !strings.Contains(audit.lines[0], c.ConnectionID) {
		t.Fatalf("audit line missing or repeated: %q", audit.lines)
	}

	// Restart: the lowered amount and the release record are on disk.
	conns2, svc2, facts2 := openAllRel(t, path, pub, nil)
	p2, err := svc2.ProctorFor(c.ConnectionID)
	if err != nil {
		t.Fatal(err)
	}
	if p2.CommittedNRN() != 25 {
		t.Fatalf("release lost on restart: committed %d NRN, want 25", p2.CommittedNRN())
	}
	g2, _ := facts2.GrantRefFor(c.ConnectionID)
	if _, err := p2.Check(g2, commitReq("r3", c.ConnectionID, 475), base); err != nil {
		t.Fatalf("release lost on restart: the released 10 NRN are not usable: %v", err)
	}
	if cur, _ := conns2.Committed(c.ConnectionID); cur.Cmp(proctor.NRNToBaseUnits(500)) != 0 {
		t.Fatalf("committed after the re-ask = %s, want 500 NRN", cur)
	}
}

func TestProctorReleaseOfTicketedNeverLowersTheStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "connections.json")
	raw, pub := signedGrant(t, sampleGrant())
	audit := &relAudit{}
	conns, svc, facts := openAllRel(t, path, pub, audit)
	c, err := conns.Bind(connection.BindRequest{CortexID: "cortex-1", StemID: "stem-1", Grant: raw}, base)
	if err != nil {
		t.Fatal(err)
	}
	p, err := svc.ProctorFor(c.ConnectionID)
	if err != nil {
		t.Fatal(err)
	}
	g, _ := facts.GrantRefFor(c.ConnectionID)
	if _, err := p.Check(g, commitReq("r1", c.ConnectionID, 25), base); err != nil {
		t.Fatal(err)
	}
	if err := p.MarkTicketed("r1"); err != nil {
		t.Fatal(err)
	}
	if err := p.Release("r1"); !errors.Is(err, proctor.ErrTicketed) {
		t.Fatalf("ticketed request released: %v, want ErrTicketed", err)
	}
	if cur, _ := conns.Committed(c.ConnectionID); cur.Cmp(proctor.NRNToBaseUnits(25)) != 0 || len(audit.lines) != 0 {
		t.Fatalf("ticketed request released: stored %s, audit %q", cur, audit.lines)
	}
}

func TestSaveCommittedStaysGrowOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "connections.json")
	raw, pub := signedGrant(t, sampleGrant())
	conns, _, _ := openAllRel(t, path, pub, nil)
	c, err := conns.Bind(connection.BindRequest{CortexID: "cortex-1", StemID: "stem-1", Grant: raw}, base)
	if err != nil {
		t.Fatal(err)
	}
	cc, err := NewConnectionCommits(conns)
	if err != nil {
		t.Fatal(err)
	}
	if err := cc.SaveCommitted(c.ConnectionID, proctor.NRNToBaseUnits(19)); err != nil {
		t.Fatal(err)
	}
	if err := cc.SaveCommitted(c.ConnectionID, proctor.NRNToBaseUnits(18)); !errors.Is(err, connection.ErrCommittedLower) {
		t.Fatalf("SaveCommitted lowered the store: %v, want ErrCommittedLower", err)
	}
}

// R1 (t2h V): release -> re-ask of the same id -> release, through the real
// ConnectionCommits. The store must equal the Proctor's total after every step.
func TestProctorReleaseReaskReleaseStaysInStep(t *testing.T) {
	path := filepath.Join(t.TempDir(), "connections.json")
	raw, pub := signedGrant(t, sampleGrant())
	conns, svc, facts := openAllRel(t, path, pub, nil)
	c, err := conns.Bind(connection.BindRequest{CortexID: "cortex-1", StemID: "stem-1", Grant: raw}, base)
	if err != nil {
		t.Fatal(err)
	}
	p, err := svc.ProctorFor(c.ConnectionID)
	if err != nil {
		t.Fatal(err)
	}
	g, _ := facts.GrantRefFor(c.ConnectionID)
	inStep := func(step string, wantNRN uint64) {
		t.Helper()
		stored, err := conns.Committed(c.ConnectionID)
		if err != nil || p.CommittedNRN() != wantNRN || stored.Cmp(p.CommittedBaseUnits()) != 0 {
			t.Fatalf("store and proctor diverged after %s: store %v (%v), proctor %d NRN, want %d", step, stored, err, p.CommittedNRN(), wantNRN)
		}
	}
	steps := []struct {
		name string
		do   func() error
		want uint64
	}{
		{"ask r1", func() error { _, e := p.Check(g, commitReq("r1", c.ConnectionID, 25), base); return e }, 25},
		{"ask r2", func() error { _, e := p.Check(g, commitReq("r2", c.ConnectionID, 40), base); return e }, 65},
		{"release r2", func() error { return p.Release("r2") }, 25},
		{"re-ask r2", func() error { _, e := p.Check(g, commitReq("r2", c.ConnectionID, 40), base); return e }, 65},
		{"release r2 again", func() error { return p.Release("r2") }, 25},
		{"ask r3", func() error { _, e := p.Check(g, commitReq("r3", c.ConnectionID, 475), base); return e }, 500},
	}
	for _, st := range steps {
		if err := st.do(); err != nil {
			t.Fatalf("store and proctor diverged: %s: %v", st.name, err)
		}
		inStep(st.name, st.want)
	}
	// restart: the store keeps the in-step total
	_, svc2, _ := openAllRel(t, path, pub, nil)
	p2, err := svc2.ProctorFor(c.ConnectionID)
	if err != nil || p2.CommittedNRN() != 500 {
		t.Fatalf("store and proctor diverged after restart: %v %d NRN, want 500", err, p2.CommittedNRN())
	}
}
