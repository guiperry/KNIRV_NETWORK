package proctor

import (
	"bytes"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// T-235 K5 tests. Synthetic data only; the Proctor holds no keys, so a "signed
// envelope" here is opaque bytes.

type fakeSink struct {
	mu        sync.Mutex
	autos     []AutoDispute
	payers    []PayerDispute
	failAuto  error
	failPayer error
	onAuto    func() // called inside ReconcilerDispute (lock-free check)
}

func (f *fakeSink) ReconcilerDispute(d AutoDispute) error {
	if f.onAuto != nil {
		f.onAuto()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failAuto != nil {
		return f.failAuto
	}
	f.autos = append(f.autos, d)
	return nil
}

func (f *fakeSink) PayerDispute(d PayerDispute) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failPayer != nil {
		return f.failPayer
	}
	f.payers = append(f.payers, d)
	return nil
}

func (f *fakeSink) counts() (int, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.autos), len(f.payers)
}

func sinkReconciler(t *testing.T, s *fakeSink) *Reconciler {
	t.Helper()
	return newTestReconciler(t, Config{Sink: s})
}

// Each of the four findings raises exactly one automatic dispute, with the Connection
// of the issued ticket (not of the receipt) and the finding's kind.
func TestAutoDisputeRaisedForTheFourKinds(t *testing.T) {
	cases := []struct {
		name string
		kind FindingKind
		run  func(t *testing.T, r *Reconciler)
	}{
		{"mismatch", FindingMismatch, func(t *testing.T, r *Reconciler) {
			mustIssue(t, r, ticket("tk-1"))
			rc := receipt("rc-1", "tk-1", 1)
			rc.Resource = "knirv://skill/other"
			wantOneFinding(t, r.MatchReceipt(rc, t0.Add(time.Minute)), FindingMismatch)
		}},
		{"overuse", FindingOveruse, func(t *testing.T, r *Reconciler) {
			mustIssue(t, r, ticket("tk-1"))
			for i, id := range []string{"rc-1", "rc-2"} {
				if f := r.MatchReceipt(receipt(id, "tk-1", 1), t0.Add(time.Duration(i+1)*time.Second)); len(f) != 0 {
					t.Fatalf("setup receipt %s: %+v", id, f)
				}
			}
			wantOneFinding(t, r.MatchReceipt(receipt("rc-3", "tk-1", 1), t0.Add(time.Minute)), FindingOveruse)
		}},
		{"overspend", FindingOverspend, func(t *testing.T, r *Reconciler) {
			mustIssue(t, r, ticket("tk-1"))
			wantOneFinding(t, r.MatchReceipt(receipt("rc-1", "tk-1", 11), t0.Add(time.Minute)), FindingOverspend)
		}},
		{"late_receipt", FindingLateReceipt, func(t *testing.T, r *Reconciler) {
			mustIssue(t, r, ticket("tk-1"))
			late := t0.Add(5*time.Minute + testWindow + time.Second)
			r.Sweep(late)
			wantOneFinding(t, r.MatchReceipt(receipt("rc-1", "tk-1", 1), late), FindingLateReceipt)
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := &fakeSink{}
			r := sinkReconciler(t, s)
			c.run(t, r)
			a, _ := s.counts()
			if a != 1 {
				t.Fatalf("want exactly one automatic dispute, got %d", a)
			}
			d := s.autos[0]
			if d.Kind != c.kind || d.TicketID != "tk-1" || d.ConnectionID != "conn-1" || d.ReceiptID == "" || d.Reason == "" {
				t.Fatalf("dispute = %+v", d)
			}
		})
	}
}

// The other findings and a clean receipt raise nothing.
func TestAutoDisputeOnlyForTheFourKinds(t *testing.T) {
	s := &fakeSink{}
	r := sinkReconciler(t, s)
	mustIssue(t, r, ticket("tk-1"))
	if f := r.MatchReceipt(receipt("rc-1", "tk-1", 1), t0.Add(time.Minute)); len(f) != 0 {
		t.Fatalf("clean receipt: %+v", f)
	}
	r.MatchReceipt(receipt("rc-1", "tk-1", 1), t0.Add(time.Minute))    // duplicate
	r.MatchReceipt(receipt("rc-9", "tk-nope", 1), t0.Add(time.Minute)) // unknown ticket
	bad := receipt("rc-2", "tk-1", 1)
	bad.AmountBase = "01" // malformed
	r.MatchReceipt(bad, t0.Add(time.Minute))
	out := receipt("rc-3", "tk-1", 1)
	out.DeliveredAt = t0.Add(-time.Hour) // outside window
	r.MatchReceipt(out, t0.Add(time.Minute))
	if a, p := s.counts(); a != 0 || p != 0 {
		t.Fatalf("unexpected dispute sent: autos=%d payers=%d (%+v)", a, p, s.autos)
	}
}

// The same receipt reported twice is sent once.
func TestAutoDisputeOncePerReceipt(t *testing.T) {
	s := &fakeSink{}
	r := sinkReconciler(t, s)
	mustIssue(t, r, ticket("tk-1"))
	for i := 0; i < 3; i++ {
		r.MatchReceipt(receipt("rc-1", "tk-1", 11), t0.Add(time.Minute+time.Duration(i)*time.Second))
	}
	if a, _ := s.counts(); a != 1 {
		t.Fatalf("the sink got %d disputes for one receipt, want 1", a)
	}
}

// A sink that refuses: a finding is kept, nothing is lost, and RetryDisputes sends it once.
func TestAutoDisputeSinkFailureKeptAndRetried(t *testing.T) {
	s := &fakeSink{failAuto: errors.New("oracle down")}
	r := sinkReconciler(t, s)
	mustIssue(t, r, ticket("tk-1"))
	wantOneFinding(t, r.MatchReceipt(receipt("rc-1", "tk-1", 11), t0.Add(time.Minute)), FindingOverspend) // result unchanged
	kept, _ := r.Findings()
	var notFwd int
	for _, f := range kept {
		if f.Kind == FindingDisputeNotForwarded && f.ReceiptID == "rc-1" && strings.Contains(f.Detail, "oracle down") {
			notFwd++
		}
	}
	if notFwd != 1 {
		t.Fatalf("want one dispute_not_forwarded finding, got %d in %+v", notFwd, kept)
	}
	if left := r.RetryDisputes(); left != 1 {
		t.Fatalf("a retry against a still-failing sink must keep it unsent, left=%d", left)
	}
	s.mu.Lock()
	s.failAuto = nil
	s.mu.Unlock()
	if left := r.RetryDisputes(); left != 0 {
		t.Fatalf("left = %d after the sink recovered", left)
	}
	if left := r.RetryDisputes(); left != 0 {
		t.Fatalf("left = %d on a second retry", left)
	}
	if a, _ := s.counts(); a != 1 {
		t.Fatalf("the dispute was sent %d times, want 1", a)
	}
}

func TestAutoDisputeWithoutSinkOnlyRecordsFindings(t *testing.T) {
	r := newTestReconciler(t, Config{})
	mustIssue(t, r, ticket("tk-1"))
	wantOneFinding(t, r.MatchReceipt(receipt("rc-1", "tk-1", 11), t0.Add(time.Minute)), FindingOverspend)
	if left := r.RetryDisputes(); left != 0 {
		t.Fatalf("left = %d", left)
	}
	if err := r.ForwardPayerDispute("tk-1", "rc-1", []byte("x"), t0); !errors.Is(err, ErrNoDisputeSink) {
		t.Fatalf("want ErrNoDisputeSink, got %v", err)
	}
}

// The sink runs with the Reconciler unlocked: it may read the state without deadlock.
func TestSinkIsCalledWithoutTheLock(t *testing.T) {
	s := &fakeSink{}
	r := sinkReconciler(t, s)
	mustIssue(t, r, ticket("tk-1"))
	s.onAuto = func() { r.State("tk-1"); r.Findings() }
	done := make(chan struct{})
	go func() {
		r.MatchReceipt(receipt("rc-1", "tk-1", 11), t0.Add(time.Minute))
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("MatchReceipt deadlocked: the sink was called with the lock held")
	}
}

func matchOneReceipt(t *testing.T, r *Reconciler) {
	t.Helper()
	mustIssue(t, r, ticket("tk-1"))
	if f := r.MatchReceipt(receipt("rc-1", "tk-1", 4), t0.Add(time.Minute)); len(f) != 0 {
		t.Fatalf("setup: %+v", f)
	}
}

// The signed envelope reaches the sink byte for byte, with the ticket's Connection, and only
// then is the receipt marked disputed here.
func TestForwardPayerDisputeBytesUnchanged(t *testing.T) {
	s := &fakeSink{}
	r := sinkReconciler(t, s)
	matchOneReceipt(t, r)
	env := []byte{0x0a, 0x10, 0xff, 0x00, 'k', 'n', 'i', 'r', 'v'}
	want := append([]byte(nil), env...)
	if err := r.ForwardPayerDispute("tk-1", "rc-1", env, t0.Add(2*time.Minute)); err != nil {
		t.Fatalf("ForwardPayerDispute: %v", err)
	}
	env[0] = 0xee // the caller reuses its buffer
	_, p := s.counts()
	if p != 1 {
		t.Fatalf("sink got %d payer disputes", p)
	}
	got := s.payers[0]
	if !bytes.Equal(got.Signed, want) || got.TicketID != "tk-1" || got.ConnectionID != "conn-1" || got.ReceiptID != "rc-1" {
		t.Fatalf("forwarded %+v, want the envelope %x unchanged", got, want)
	}
	if st := mustState(t, r, "tk-1"); st.Status != StatusDisputed {
		t.Fatalf("status = %s, want disputed", st.Status)
	}
}

// A sink refusal (the Oracle did not accept the signature) changes nothing here.
func TestForwardPayerDisputeRefusedChangesNothing(t *testing.T) {
	s := &fakeSink{failPayer: errors.New("bad signature")}
	r := sinkReconciler(t, s)
	matchOneReceipt(t, r)
	err := r.ForwardPayerDispute("tk-1", "rc-1", []byte("env"), t0.Add(2*time.Minute))
	if !errors.Is(err, ErrDisputeNotForwarded) {
		t.Fatalf("want ErrDisputeNotForwarded, got %v", err)
	}
	if st := mustState(t, r, "tk-1"); st.Status != StatusMatched {
		t.Fatalf("status = %s: a refused dispute must not mark the receipt disputed", st.Status)
	}
	kept, _ := r.Findings()
	for _, f := range kept {
		if f.Kind == FindingDispute {
			t.Fatalf("a dispute finding was recorded for a refused dispute: %+v", f)
		}
	}
}

func TestForwardPayerDisputeGuards(t *testing.T) {
	s := &fakeSink{}
	r := sinkReconciler(t, s)
	matchOneReceipt(t, r)
	if err := r.ForwardPayerDispute("tk-1", "rc-1", nil, t0.Add(2*time.Minute)); !errors.Is(err, ErrNoSignedEnvelope) {
		t.Errorf("empty envelope: %v", err)
	}
	if err := r.ForwardPayerDispute("tk-1", "rc-x", []byte("e"), t0.Add(2*time.Minute)); !errors.Is(err, ErrUnknownReceipt) {
		t.Errorf("unknown receipt: %v", err)
	}
	if err := r.ForwardPayerDispute("tk-x", "rc-1", []byte("e"), t0.Add(2*time.Minute)); !errors.Is(err, ErrUnknownReceipt) {
		t.Errorf("unknown ticket: %v", err)
	}
	if _, p := s.counts(); p != 0 {
		t.Fatalf("a guarded call reached the sink (%d)", p)
	}
	// A second valid dispute for the same receipt is a no-op and sends nothing more.
	if err := r.ForwardPayerDispute("tk-1", "rc-1", []byte("e"), t0.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := r.ForwardPayerDispute("tk-1", "rc-1", []byte("e"), t0.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, p := s.counts(); p != 1 {
		t.Fatalf("sink got %d payer disputes for one receipt, want 1", p)
	}
}

// Amounts are base-unit decimal strings: no uint64 ceiling, exact at the cap.
func TestAmountsAreBaseUnitsBeyondUint64(t *testing.T) {
	r := newTestReconciler(t, Config{})
	tk := ticket("tk-big")
	tk.MaxSpendBase = "18446744073709551621" // 2^64 + 5
	tk.MaxUses = 3
	mustIssue(t, r, tk)
	rc := receipt("rc-1", "tk-big", 0)
	rc.AmountBase = "18446744073709551616" // 2^64
	if f := r.MatchReceipt(rc, t0.Add(time.Minute)); len(f) != 0 {
		t.Fatalf("2^64 within the cap: %+v", f)
	}
	if st := mustState(t, r, "tk-big"); st.SpentBase != "18446744073709551616" {
		t.Fatalf("spent = %s", st.SpentBase)
	}
	exact := receipt("rc-2", "tk-big", 5) // exactly the 5 left
	if f := r.MatchReceipt(exact, t0.Add(time.Minute)); len(f) != 0 {
		t.Fatalf("spending exactly the cap must be accepted: %+v", f)
	}
	one := receipt("rc-3", "tk-big", 1)
	wantOneFinding(t, r.MatchReceipt(one, t0.Add(time.Minute)), FindingOverspend)
	if st := mustState(t, r, "tk-big"); st.SpentBase != "18446744073709551621" {
		t.Fatalf("spent = %s after the refused receipt", st.SpentBase)
	}
}

func TestAmountsMustBeCanonical(t *testing.T) {
	bad := []string{"", "01", "-1", "+1", "1.5", "1e3", " 1", "1 ", "1,000", "０１", strings.Repeat("9", MaxAmountDigits+1)}
	for _, a := range bad {
		tk := ticket("tk-" + strconv.Itoa(len(a)))
		tk.MaxSpendBase = a
		r := newTestReconciler(t, Config{})
		if err := r.RecordIssued(tk); !errors.Is(err, ErrAmountShape) {
			t.Errorf("max spend %q: want ErrAmountShape, got %v", a, err)
		}
		r2 := newTestReconciler(t, Config{})
		mustIssue(t, r2, ticket("tk-1"))
		rc := receipt("rc-1", "tk-1", 1)
		rc.AmountBase = a
		if f := r2.MatchReceipt(rc, t0.Add(time.Minute)); len(f) != 1 || f[0].Kind != FindingMalformedReceipt {
			t.Errorf("receipt amount %q: findings %+v, want malformed_receipt", a, f)
		}
	}
	for _, a := range []string{"0", "1", "10", strings.Repeat("9", MaxAmountDigits)} {
		tk := ticket("tk-ok")
		tk.MaxSpendBase = a
		if err := newTestReconciler(t, Config{}).RecordIssued(tk); err != nil {
			t.Errorf("max spend %q: %v", a, err)
		}
	}
}

// The Oracle decides the window, not this Reconciler: a dispute after the local match window
// is still forwarded, and is recorded here only when the sink accepts it (R2).
func TestForwardPayerDisputeForwardsAfterLocalWindow(t *testing.T) {
	late := t0.Add(time.Minute + testWindow + time.Hour)
	s := &fakeSink{failPayer: errors.New("oracle: window closed")}
	r := sinkReconciler(t, s)
	matchOneReceipt(t, r)
	err := r.ForwardPayerDispute("tk-1", "rc-1", []byte("env"), late)
	if !errors.Is(err, ErrDisputeNotForwarded) || errors.Is(err, ErrDisputeWindowClosed) {
		t.Fatalf("the sink must be asked, and its refusal reported: %v", err)
	}
	if st := mustState(t, r, "tk-1"); st.Status != StatusMatched {
		t.Fatalf("status = %s after a refused dispute", st.Status)
	}
	s.mu.Lock()
	s.failPayer = nil
	s.mu.Unlock()
	if err := r.ForwardPayerDispute("tk-1", "rc-1", []byte("env"), late); err != nil {
		t.Fatalf("a dispute the Oracle accepts must succeed after the local window: %v", err)
	}
	if st := mustState(t, r, "tk-1"); st.Status != StatusDisputed {
		t.Fatalf("status = %s, want disputed", st.Status)
	}
	if _, p := s.counts(); p != 1 {
		t.Fatalf("sink accepted %d payer disputes, want 1", p)
	}
}

// The sent set is bounded (R3): a flood of rejected receipts cannot grow it without limit.
func TestSentSetIsBounded(t *testing.T) {
	s := &fakeSink{}
	r := newTestReconciler(t, Config{Sink: s, MaxTickets: 2, MaxUsesPerTicket: 2}) // bound = 4
	mustIssue(t, r, ticket("tk-1"))
	for i := 0; i < 10; i++ {
		id := "rc-" + strconv.Itoa(i)
		wantOneFinding(t, r.MatchReceipt(receipt(id, "tk-1", 11), t0.Add(time.Minute)), FindingOverspend)
	}
	if a, _ := s.counts(); a != 10 {
		t.Fatalf("every distinct receipt must be sent once, got %d", a)
	}
	r.mu.Lock()
	n, order := len(r.sent), len(r.sentOrder)
	r.mu.Unlock()
	if n != 4 || order != 4 {
		t.Fatalf("sent=%d order=%d, want both bounded at 4", n, order)
	}
	// The newest keys are the ones kept: re-reporting the newest sends nothing more.
	r.MatchReceipt(receipt("rc-9", "tk-1", 11), t0.Add(time.Minute))
	if a, _ := s.counts(); a != 10 {
		t.Fatalf("a kept key was sent again: %d", a)
	}
}

// DisputesDropped counts refused disputes lost to a full retry table (N1).
func TestDisputesDroppedIsCounted(t *testing.T) {
	s := &fakeSink{failAuto: errors.New("oracle down")}
	r := newTestReconciler(t, Config{Sink: s, MaxFindings: 2})
	mustIssue(t, r, ticket("tk-1"))
	for i := 0; i < 5; i++ {
		r.MatchReceipt(receipt("rc-"+strconv.Itoa(i), "tk-1", 11), t0.Add(time.Minute))
	}
	if got := r.DisputesDropped(); got != 3 {
		t.Fatalf("dropped = %d, want 3 (5 refused, room for 2)", got)
	}
}

// Two concurrent payer disputes for one receipt reach the sink once (N2).
func TestPayerDisputeConcurrentSendsOnce(t *testing.T) {
	g := &gatedSink{entered: make(chan struct{}, 4), gate: make(chan struct{})}
	r := newTestReconciler(t, Config{Sink: g})
	matchOneReceipt(t, r)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); _ = r.ForwardPayerDispute("tk-1", "rc-1", []byte("e"), t0.Add(2*time.Minute)) }()
	<-g.entered // the first call is inside the sink
	wg.Add(1)
	go func() { defer wg.Done(); _ = r.ForwardPayerDispute("tk-1", "rc-1", []byte("e"), t0.Add(2*time.Minute)) }()
	second := false
	select {
	case <-g.entered:
		second = true
	case <-time.After(300 * time.Millisecond):
	}
	close(g.gate)
	wg.Wait()
	if second || g.sends() != 1 {
		t.Fatalf("the concurrent payer dispute reached the sink twice (second entered=%v sends=%d)", second, g.sends())
	}
}

// gatedSink blocks PayerDispute until the gate closes, to hold one call in flight.
type gatedSink struct {
	entered chan struct{}
	gate    chan struct{}
	mu      sync.Mutex
	n       int
}

func (g *gatedSink) ReconcilerDispute(AutoDispute) error { return nil }
func (g *gatedSink) PayerDispute(PayerDispute) error {
	g.entered <- struct{}{}
	<-g.gate
	g.mu.Lock()
	g.n++
	g.mu.Unlock()
	return nil
}
func (g *gatedSink) sends() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.n
}
