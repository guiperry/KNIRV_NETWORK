package computeruse

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"knirv-installer/internal/hostallowlist"
)

type verifyFunc func(raw []byte, now time.Time) (Action, Grant, error)

func (f verifyFunc) VerifyRequest(raw []byte, now time.Time) (Action, Grant, error) {
	return f(raw, now)
}

type fakeRunner struct {
	mu    sync.Mutex
	calls [][]string
}

func (r *fakeRunner) Run(ctx context.Context, argv []string) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, argv)
	return []byte("hi\n"), nil
}

func (r *fakeRunner) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.calls)
}

type memAudit struct {
	mu     sync.Mutex
	events []Event
}

func (m *memAudit) Record(e Event) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.events = append(m.events, e)
}

func (m *memAudit) kinds() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, 0, len(m.events))
	for _, e := range m.events {
		out = append(out, e.Kind)
	}
	return out
}

var testNow = time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

func testClock() time.Time { return testNow }

func shellAction(reqID string) Action {
	return Action{
		App:       "host-shell",
		Action:    "shell",
		Args:      json.RawMessage(`{"argv":["echo","hi"]}`),
		RequestID: reqID,
		SessionID: "s1",
		Requester: "controller-1",
		ExpiresAt: testNow.Add(time.Minute),
	}
}

func fullGrant() Grant {
	return Grant{Mode: ModeFull, PairingID: "p1", Issuer: "controller-1", Nonce: "n1", ExpiresAt: testNow.Add(time.Hour)}
}

// newTestCore builds a Core whose verifier returns the given action and grant.
// verifyErr, when set, makes verification fail (unpaired or bad signature).
func newTestCore(t *testing.T, act Action, g Grant, verifyErr error, policy *hostallowlist.Policy, runner CommandRunner, audit AuditSink) *Core {
	t.Helper()
	v := verifyFunc(func([]byte, time.Time) (Action, Grant, error) {
		return act, g, verifyErr
	})
	c, err := NewCore(Config{
		Verifier: v,
		Policy:   policy,
		Audit:    audit,
		Drivers:  []Driver{&HostShellDriver{Runner: runner}},
		Clock:    testClock,
	})
	if err != nil {
		t.Fatalf("NewCore: %v", err)
	}
	return c
}

func TestUnpairedOrBadSignatureRefused(t *testing.T) {
	runner := &fakeRunner{}
	c := newTestCore(t, shellAction("r1"), fullGrant(), errors.New("bad signature"), nil, runner, nil)
	if _, err := c.Handle([]byte("x")); !errors.Is(err, ErrRefused) {
		t.Fatalf("want ErrRefused, got %v", err)
	}
	if runner.count() != 0 {
		t.Fatalf("driver ran on a failed verification")
	}
}

func TestNoneGrantDeniesAll(t *testing.T) {
	runner := &fakeRunner{}
	g := Grant{Mode: ModeNone, ExpiresAt: testNow.Add(time.Hour)}
	c := newTestCore(t, shellAction("r1"), g, nil, nil, runner, nil)
	if _, err := c.Handle([]byte("x")); !errors.Is(err, ErrRefused) {
		t.Fatalf("want ErrRefused under none, got %v", err)
	}
	if runner.count() != 0 {
		t.Fatalf("driver ran under none grant")
	}
}

func TestFullGrantRunsWithoutPrompt(t *testing.T) {
	runner := &fakeRunner{}
	c := newTestCore(t, shellAction("r1"), fullGrant(), nil, nil, runner, nil)
	res, err := c.Handle([]byte("x"))
	if err != nil {
		t.Fatalf("full grant refused: %v", err)
	}
	if !res.OK || runner.count() != 1 {
		t.Fatalf("want one run and OK, got ok=%v runs=%d", res.OK, runner.count())
	}
}

func TestReplayRejected(t *testing.T) {
	runner := &fakeRunner{}
	c := newTestCore(t, shellAction("r1"), fullGrant(), nil, nil, runner, nil)
	if _, err := c.Handle([]byte("x")); err != nil {
		t.Fatalf("first request: %v", err)
	}
	if _, err := c.Handle([]byte("x")); !errors.Is(err, ErrRefused) {
		t.Fatalf("replay not refused: %v", err)
	}
	if runner.count() != 1 {
		t.Fatalf("replay ran the driver, runs=%d", runner.count())
	}
}

func TestExpiredRequestRefused(t *testing.T) {
	runner := &fakeRunner{}
	act := shellAction("r1")
	act.ExpiresAt = testNow.Add(-time.Second)
	c := newTestCore(t, act, fullGrant(), nil, nil, runner, nil)
	if _, err := c.Handle([]byte("x")); !errors.Is(err, ErrRefused) {
		t.Fatalf("expired request not refused: %v", err)
	}
	if runner.count() != 0 {
		t.Fatalf("driver ran on expired request")
	}
}

func TestRestrictedNeedsAllowList(t *testing.T) {
	g := fullGrant()
	g.Mode = ModeRestricted

	runner := &fakeRunner{}
	c := newTestCore(t, shellAction("r1"), g, nil, hostallowlist.Deny(), runner, nil)
	if _, err := c.Handle([]byte("x")); !errors.Is(err, ErrRefused) {
		t.Fatalf("restricted with deny-all list must refuse: %v", err)
	}

	pol, err := hostallowlist.Parse([]byte(`{"version":1,"rules":[{"app":"host-shell","actions":["shell"]}]}`))
	if err != nil {
		t.Fatalf("parse allow-list: %v", err)
	}
	runner2 := &fakeRunner{}
	c2 := newTestCore(t, shellAction("r2"), g, nil, pol, runner2, nil)
	if _, err := c2.Handle([]byte("x")); err != nil {
		t.Fatalf("listed pair refused under restricted: %v", err)
	}
}

func TestUnknownActionFailsClosed(t *testing.T) {
	runner := &fakeRunner{}
	act := shellAction("r1")
	act.Action = "launch_missiles"
	c := newTestCore(t, act, fullGrant(), nil, nil, runner, nil)
	if _, err := c.Handle([]byte("x")); err == nil {
		t.Fatalf("unknown action must be refused")
	}
	if runner.count() != 0 {
		t.Fatalf("unknown action reached the runner")
	}
}

func TestLocalOffWinsAndRequestCannotReverseIt(t *testing.T) {
	runner := &fakeRunner{}
	audit := &memAudit{}
	c := newTestCore(t, shellAction("r1"), fullGrant(), nil, nil, runner, audit)
	c.SetLocalOff(true)

	if _, err := c.Handle([]byte("x")); !errors.Is(err, ErrRefused) {
		t.Fatalf("full grant must not beat local off: %v", err)
	}
	if runner.count() != 0 {
		t.Fatalf("driver ran while local off")
	}

	// A request naming local_on cannot clear the lock: no driver serves it,
	// and local off refuses it before any driver lookup.
	onAct := shellAction("r2")
	onAct.Action = "local_on"
	c2 := newTestCore(t, onAct, fullGrant(), nil, nil, runner, audit)
	c2.SetLocalOff(true)
	if _, err := c2.Handle([]byte("x")); err == nil {
		t.Fatalf("local_on request must be refused")
	}
	if !c2.LocalOff() {
		t.Fatalf("a request cleared local off")
	}
}

func TestStopCancelsRunningActionOnly(t *testing.T) {
	started := make(chan struct{})
	block := &blockDriver{started: started}
	act := Action{App: "blocker", Action: "wait", RequestID: "r1", SessionID: "s1", ExpiresAt: testNow.Add(time.Minute)}
	v := verifyFunc(func([]byte, time.Time) (Action, Grant, error) { return act, fullGrant(), nil })
	c, err := NewCore(Config{Verifier: v, Drivers: []Driver{block}, Clock: testClock})
	if err != nil {
		t.Fatalf("NewCore: %v", err)
	}

	done := make(chan error, 1)
	go func() {
		_, err := c.Handle([]byte("x"))
		done <- err
	}()
	<-started
	c.Stop("s1")
	select {
	case err := <-done:
		if err == nil {
			t.Fatalf("stopped action returned success")
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("stop did not end the running action")
	}
}

type blockDriver struct{ started chan struct{} }

func (d *blockDriver) App() string { return "blocker" }

func (d *blockDriver) Perform(ctx context.Context, a Action) (Result, error) {
	close(d.started)
	<-ctx.Done()
	return Result{}, ctx.Err()
}

func TestAuditRecordsRefusal(t *testing.T) {
	audit := &memAudit{}
	c := newTestCore(t, shellAction("r1"), fullGrant(), errors.New("bad"), nil, &fakeRunner{}, audit)
	_, _ = c.Handle([]byte("x"))
	kinds := audit.kinds()
	if len(kinds) != 1 || kinds[0] != EventRefused {
		t.Fatalf("want one refused event, got %v", kinds)
	}
}

func TestReplayCacheBoundedFailsClosed(t *testing.T) {
	runner := &fakeRunner{}
	c := newTestCore(t, shellAction("r1"), fullGrant(), nil, nil, runner, nil)
	c.mu.Lock()
	for i := 0; i < MaxSeenRequests; i++ {
		c.seen["fill-"+strconv.Itoa(i)] = testNow.Add(time.Hour)
	}
	c.mu.Unlock()
	if _, err := c.Handle([]byte("x")); !errors.Is(err, ErrRefused) {
		t.Fatalf("full replay cache must refuse: %v", err)
	}
	if runner.count() != 0 {
		t.Fatalf("driver ran with a full replay cache")
	}
}

func TestArgsMustBeArgvObject(t *testing.T) {
	for _, raw := range []string{`"ls -la"`, `{"cmd":"ls"}`, `{"argv":[]}`, `{"argv":[""]}`} {
		runner := &fakeRunner{}
		act := shellAction("r1")
		act.Args = json.RawMessage(raw)
		c := newTestCore(t, act, fullGrant(), nil, nil, runner, nil)
		if _, err := c.Handle([]byte("x")); err == nil {
			t.Fatalf("args %s must be refused", raw)
		}
		if runner.count() != 0 {
			t.Fatalf("args %s reached the runner", raw)
		}
	}
}

func TestOutputCappedAtMaxBytes(t *testing.T) {
	var buf bytes.Buffer
	w := &limitedWriter{buf: &buf, max: MaxOutputBytes}
	big := make([]byte, 2*MaxOutputBytes)
	n, err := w.Write(big)
	if err != nil || n != len(big) {
		t.Fatalf("write reported n=%d err=%v; want full length, nil", n, err)
	}
	if _, err := w.Write(big); err != nil {
		t.Fatalf("second write: %v", err)
	}
	if buf.Len() != MaxOutputBytes {
		t.Fatalf("kept %d bytes, want cap %d", buf.Len(), MaxOutputBytes)
	}
}

func TestCommandEnvHasNoHostSecrets(t *testing.T) {
	t.Setenv("KNIRV_TOKEN", "secret-value-xyz")
	for _, kv := range minimalEnv() {
		if strings.HasPrefix(kv, "KNIRV_TOKEN=") || strings.Contains(kv, "secret-value-xyz") {
			t.Fatalf("host secret leaked into command env: %q", kv)
		}
	}
}

func TestAuditFileIs0600AndHoldsNoArgv(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.log")
	audit := NewFileAudit(path)
	c := newTestCore(t, shellAction("r1"), fullGrant(), nil, nil, &fakeRunner{}, audit)
	if _, err := c.Handle([]byte("x")); err != nil {
		t.Fatalf("run: %v", err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat audit: %v", err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("audit mode %o, want 0600", st.Mode().Perm())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read audit: %v", err)
	}
	if strings.Contains(string(data), "echo") {
		t.Fatalf("audit holds argv: %s", data)
	}
}
