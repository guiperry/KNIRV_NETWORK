package computeruse

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// seqCore builds a Core whose verifier hands out a fresh request_id on every
// call, so one Core can handle several requests in a test.
func seqCore(t *testing.T, audit AuditSink) *Core {
	t.Helper()
	n := 0
	v := verifyFunc(func([]byte, time.Time) (Action, Grant, error) {
		n++
		a := shellAction(fmt.Sprintf("seq-%d", n))
		return a, fullGrant(), nil
	})
	c, err := NewCore(Config{
		Verifier: v,
		Audit:    audit,
		Drivers:  []Driver{&HostShellDriver{Runner: &fakeRunner{}}},
		Clock:    testClock,
	})
	if err != nil {
		t.Fatalf("NewCore: %v", err)
	}
	return c
}

func TestSurfaceIndicatorFollowsSession(t *testing.T) {
	audit := &memAudit{}
	c := seqCore(t, audit)
	s, err := NewSurface(c, audit)
	if err != nil {
		t.Fatal(err)
	}
	if st := s.State(); st.Controlled {
		t.Fatalf("indicator on before any grant: %+v", st)
	}
	if _, err := c.Handle([]byte("x")); err != nil {
		t.Fatalf("granted action refused: %v", err)
	}
	if st := s.State(); !st.Controlled || st.Sessions != 1 {
		t.Fatalf("indicator should show after grant, got %+v", st)
	}
	s.Stop()
	if st := s.State(); st.Controlled || st.Sessions != 0 {
		t.Fatalf("indicator should clear on stop, got %+v", st)
	}
}

func TestSurfaceStopIsNotALock(t *testing.T) {
	audit := &memAudit{}
	c := seqCore(t, audit)
	s, _ := NewSurface(c, audit)
	if _, err := c.Handle([]byte("x")); err != nil {
		t.Fatal(err)
	}
	s.Stop()
	if _, err := c.Handle([]byte("x")); err != nil {
		t.Fatalf("after local Stop the Controller should be able to start again: %v", err)
	}
	if !strings.Contains(strings.Join(audit.kinds(), ","), EventStop) {
		t.Fatalf("local stop not audited: %v", audit.kinds())
	}
}

func TestSurfaceRevokeHoldsUntilEnable(t *testing.T) {
	audit := &memAudit{}
	c := seqCore(t, audit)
	s, _ := NewSurface(c, audit)
	if _, err := c.Handle([]byte("x")); err != nil {
		t.Fatal(err)
	}
	s.Revoke()
	st := s.State()
	if !st.LocalOff || st.Controlled || st.Sessions != 0 {
		t.Fatalf("revoke should set local off and end sessions, got %+v", st)
	}
	if _, err := c.Handle([]byte("x")); err == nil {
		t.Fatal("Controller must not run an action while local off is held")
	}
	s.Enable()
	if s.State().LocalOff {
		t.Fatal("Enable should clear local off")
	}
	if _, err := c.Handle([]byte("x")); err != nil {
		t.Fatalf("after Enable a new signed request should run: %v", err)
	}
}

func TestReadAuditNewestFirstAndBounded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	fa := NewFileAudit(path)
	for _, k := range []string{EventStart, EventDone, EventStop, EventRevoke} {
		fa.Record(Event{Time: testNow, Kind: k, App: "host-shell", Action: "shell"})
	}
	evs, err := ReadAudit(path, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 2 || evs[0].Kind != EventRevoke || evs[1].Kind != EventStop {
		t.Fatalf("want newest two, newest first, got %+v", evs)
	}
}

func TestReadAuditSkipsMalformedAndMissing(t *testing.T) {
	dir := t.TempDir()
	missing, err := ReadAudit(filepath.Join(dir, "none.jsonl"), 10)
	if err != nil || len(missing) != 0 {
		t.Fatalf("missing file should be empty log, got %v %v", missing, err)
	}
	path := filepath.Join(dir, "a.jsonl")
	body := "not json\n{\"kind\":\"done\"}\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	evs, err := ReadAudit(path, 10)
	if err != nil || len(evs) != 1 || evs[0].Kind != EventDone {
		t.Fatalf("want one valid event, got %+v %v", evs, err)
	}
}

func TestReadAuditRejectsNonPositiveLimit(t *testing.T) {
	if _, err := ReadAudit("x", 0); err == nil {
		t.Fatal("limit 0 must be an error")
	}
}

func TestEventLineHoldsNoArgv(t *testing.T) {
	e := Event{Kind: EventStart, App: "host-shell", Action: "shell", Risk: RiskExec, Requester: "controller-1"}
	line := e.Line()
	if !strings.Contains(line, "host-shell/shell") || !strings.Contains(line, "risk=exec") {
		t.Fatalf("line missing fields: %s", line)
	}
	if strings.Contains(line, "argv") || strings.Contains(line, "echo") {
		t.Fatalf("line leaked args: %s", line)
	}
}
