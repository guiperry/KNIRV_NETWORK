package wiring

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"knirv-server/internal/cortex/connection"
	"knirv-server/internal/proctor"
)

func commitReq(id, connID string, spend uint64) proctor.Request {
	return proctor.Request{RequestID: id, ConnectionID: connID, StemID: "stem-1", Resource: "record:note", Action: "invoke",
		MaxSpendNRN: spend, MaxUses: 2, TTL: 10 * time.Minute}
}

// openAll builds the three services over one connection file (a "process").
func openAll(t *testing.T, path string, pub []byte) (*connection.Service, *proctor.Service, *ProctorFacts) {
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
	svc, err := proctor.NewService(proctor.ServiceConfig{ServerID: "server-1", Facts: facts, Commits: commits})
	if err != nil {
		t.Fatal(err)
	}
	return conns, svc, facts
}

// The restart cannot re-open the grant's 500 NRN cap.
func TestCommittedSpendSurvivesARestartThroughTheConnectionFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "connections.json")
	raw, pub := signedGrant(t, sampleGrant())

	conns1, svc1, facts1 := openAll(t, path, pub)
	c, err := conns1.Bind(connection.BindRequest{CortexID: "cortex-1", StemID: "stem-1", Grant: raw}, base)
	if err != nil {
		t.Fatal(err)
	}
	p1, err := svc1.ProctorFor(c.ConnectionID)
	if err != nil {
		t.Fatal(err)
	}
	g1, _ := facts1.GrantRefFor(c.ConnectionID)
	if _, err := p1.Check(g1, commitReq("r1", c.ConnectionID, 495), base); err != nil {
		t.Fatal(err)
	}

	// Restart: new store handle, new services, no request records.
	_, svc2, facts2 := openAll(t, path, pub)
	p2, err := svc2.ProctorFor(c.ConnectionID)
	if err != nil {
		t.Fatal(err)
	}
	if p2.CommittedNRN() != 495 {
		t.Fatalf("committed after restart = %d NRN, want 495", p2.CommittedNRN())
	}
	g2, ok := facts2.GrantRefFor(c.ConnectionID)
	if !ok {
		t.Fatal("no facts after restart")
	}
	if _, err := p2.Check(g2, commitReq("r2", c.ConnectionID, 6), base); !errors.Is(err, proctor.ErrOverCap) {
		t.Fatalf("6 NRN with 5 left after a restart: %v, want ErrOverCap", err)
	}
	if _, err := p2.Check(g2, commitReq("r3", c.ConnectionID, 5), base); err != nil {
		t.Fatalf("the last 5 NRN: %v", err)
	}
	if _, err := p2.Check(g2, commitReq("r4", c.ConnectionID, 1), base); !errors.Is(err, proctor.ErrOverCap) {
		t.Fatalf("one past the cap: %v, want ErrOverCap", err)
	}
}

// If the Connection can no longer take the write, the request is refused.
func TestARefusedCommitWriteRefusesTheRequest(t *testing.T) {
	path := filepath.Join(t.TempDir(), "connections.json")
	raw, pub := signedGrant(t, sampleGrant())
	conns, svc, facts := openAll(t, path, pub)
	c, err := conns.Bind(connection.BindRequest{CortexID: "cortex-1", StemID: "stem-1", Grant: raw}, base)
	if err != nil {
		t.Fatal(err)
	}
	p, err := svc.ProctorFor(c.ConnectionID)
	if err != nil {
		t.Fatal(err)
	}
	g, _ := facts.GrantRefFor(c.ConnectionID)
	if err := conns.Disconnect(c.ConnectionID, base); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Check(g, commitReq("r1", c.ConnectionID, 5), base); !errors.Is(err, proctor.ErrCommitStore) {
		t.Fatalf("check on a disconnected connection: %v, want ErrCommitStore", err)
	}
	if p.CommittedBaseUnits().Sign() != 0 || len(p.Requests()) != 0 {
		t.Fatal("a refused request left state behind")
	}
}

func TestConnectionCommitsRefusesNilAndNeverLowers(t *testing.T) {
	if _, err := NewConnectionCommits(nil); !errors.Is(err, ErrNoConnections) {
		t.Fatalf("nil service: %v", err)
	}
	raw, pub := signedGrant(t, sampleGrant())
	conns, _, _ := openAll(t, filepath.Join(t.TempDir(), "connections.json"), pub)
	c, err := conns.Bind(connection.BindRequest{CortexID: "cortex-1", StemID: "stem-1", Grant: raw}, base)
	if err != nil {
		t.Fatal(err)
	}
	cc, _ := NewConnectionCommits(conns)
	nineteen := proctor.NRNToBaseUnits(19)
	if err := cc.SaveCommitted(c.ConnectionID, nineteen); err != nil {
		t.Fatal(err)
	}
	if err := cc.SaveCommitted(c.ConnectionID, proctor.NRNToBaseUnits(18)); !errors.Is(err, connection.ErrCommittedLower) {
		t.Fatalf("lowering: %v, want ErrCommittedLower", err)
	}
	if got, err := cc.LoadCommitted(c.ConnectionID); err != nil || got.Cmp(nineteen) != 0 {
		t.Fatalf("load = %v, %v; want 19 NRN in base units (does not fit a uint64)", got, err)
	}
}
