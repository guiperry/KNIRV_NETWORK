package cycle

// T-236 G2: idempotent admission ledger, withdrawal tombstones, the feed outbox
// and the AdmissionSink hook. Synthetic Bronze only.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"knirvmodels/pkg/hashing/schema"
)

// g2Line is one admissible Bronze event (verified, tests passed, no override).
func g2Line(id, request, collectedAt string) string {
	return fmt.Sprintf(`{"event_id":"%s","session_id":"g2s-%s","instance_id":"i","sequence":1,"event_kind":"gate","source_scope":"cli","tenant_scope":"local","workspace":{"fingerprint":"g2f"},"task":{"request":"%s","intent":"review","risk":"low"},"state_before":{"phase":"develop","budget":{}},"policy_bundle_hash":"p","trace":{"agent":"a","proposal":"ok"},"decision":{"recommended_action":"request_review","next_phase":"develop_review"},"outcome":{"verified":true,"tests_passed":true},"license":"operator-generated","collected_at":"%s"}`+"\n", id, id, request, collectedAt)
}

// g2Bronze writes n admissible events with distinct content to dir/g2.jsonl.
func g2Bronze(t *testing.T, dir string, n int) {
	t.Helper()
	var b strings.Builder
	for i := 0; i < n; i++ {
		b.WriteString(g2Line(fmt.Sprintf("g2e%d", i), fmt.Sprintf("g2 task %d", i), "2026-01-01T00:00:00Z"))
	}
	if err := os.WriteFile(filepath.Join(dir, "g2.jsonl"), []byte(b.String()), 0o640); err != nil {
		t.Fatal(err)
	}
}

// g2Materialize runs the real gold step and returns the gold episodes.
func g2Materialize(t *testing.T, bronze, work string) []schema.SupervisionEpisode {
	t.Helper()
	gold := filepath.Join(work, "gold.jsonl")
	if _, err := materialize(bronze, gold); err != nil {
		t.Fatal(err)
	}
	return m6GoldEpisodes(t, gold)
}

// g2Kinds counts ledger lines by kind and admit lines by episode id.
func g2Kinds(t *testing.T, work string) (admits map[string]int, withdraws int, raw []byte) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(work, LedgerFile))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	admits = map[string]int{}
	for _, l := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if l == "" {
			continue
		}
		var h struct {
			Kind      string `json:"kind"`
			EpisodeID string `json:"episode_id"`
		}
		if err := json.Unmarshal([]byte(l), &h); err != nil {
			t.Fatal(err)
		}
		switch h.Kind {
		case KindAdmit, "":
			admits[h.EpisodeID]++
		case KindWithdraw:
			withdraws++
		}
	}
	return admits, withdraws, raw
}

// g2Outbox counts pending and ack lines per episode id.
func g2Outbox(t *testing.T, work string) (pending, acks map[string]int) {
	t.Helper()
	pending, acks = map[string]int{}, map[string]int{}
	raw, err := os.ReadFile(filepath.Join(work, OutboxFile))
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var ol outboxLine
		if err := json.Unmarshal([]byte(l), &ol); err != nil {
			t.Fatal(err)
		}
		if ol.Kind == outboxPending {
			pending[ol.EpisodeID]++
		} else {
			acks[ol.EpisodeID]++
		}
	}
	return
}

// g2Sink records what it receives; failN > 0 fails that many calls first.
type g2Sink struct {
	mu    sync.Mutex
	got   []AdmissionRecord
	failN int
}

func (s *g2Sink) Admitted(_ context.Context, rec AdmissionRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failN > 0 {
		s.failN--
		return errors.New("feed unavailable")
	}
	s.got = append(s.got, rec)
	return nil
}

func (s *g2Sink) ids() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var ids []string
	for _, r := range s.got {
		ids = append(ids, r.EpisodeID)
	}
	return ids
}

// A retry (another cycle, or recordAdmissions again) writes each admission once.
func TestLedgerRetryWritesOnce(t *testing.T) {
	bronze, work := t.TempDir(), t.TempDir()
	g2Bronze(t, bronze, 3)
	eps := g2Materialize(t, bronze, work)
	g2Materialize(t, bronze, work)
	if err := recordAdmissions(filepath.Join(work, LedgerFile), eps); err != nil {
		t.Fatal(err)
	}
	admits, _, _ := g2Kinds(t, work)
	pending, _ := g2Outbox(t, work)
	if len(admits) != 3 || len(pending) != 3 {
		t.Fatalf("ledger not idempotent: %d ids, %d pending; want 3, 3", len(admits), len(pending))
	}
	for id, n := range admits {
		if n != 1 || pending[id] != 1 {
			t.Fatalf("ledger not idempotent: %s admitted %d times, %d pending lines", id, n, pending[id])
		}
	}
}

// Concurrent retries in one process still write each admission once (-race).
func TestLedgerConcurrentRetriesWriteOnce(t *testing.T) {
	bronze, work := t.TempDir(), t.TempDir()
	g2Bronze(t, bronze, 4)
	eps := g2Materialize(t, bronze, t.TempDir())
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- recordAdmissions(filepath.Join(work, LedgerFile), eps)
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	admits, _, _ := g2Kinds(t, work)
	pending, _ := g2Outbox(t, work)
	for _, ep := range eps {
		if admits[ep.EpisodeID] != 1 || pending[ep.EpisodeID] != 1 {
			t.Fatalf("concurrent retries: %s admitted %d times, %d pending lines; want 1, 1", ep.EpisodeID, admits[ep.EpisodeID], pending[ep.EpisodeID])
		}
	}
}

// A tombstone takes the episode out of the next gold set.
func TestWithdrawDropsFromNextGold(t *testing.T) {
	bronze, work := t.TempDir(), t.TempDir()
	g2Bronze(t, bronze, 3)
	eps := g2Materialize(t, bronze, work)
	gone := eps[0].EpisodeID
	if err := Withdraw(work, gone, "operator: wrong label"); err != nil {
		t.Fatal(err)
	}
	next := g2Materialize(t, bronze, work)
	if len(next) != 2 {
		t.Fatalf("withdrawn episode back in gold: %d episodes, want 2", len(next))
	}
	for _, ep := range next {
		if ep.EpisodeID == gone {
			t.Fatalf("withdrawn episode back in gold: %s", gone)
		}
	}
}

// Withdrawal appends; the admit line and every earlier byte of the ledger stay.
func TestWithdrawKeepsHistory(t *testing.T) {
	bronze, work := t.TempDir(), t.TempDir()
	g2Bronze(t, bronze, 2)
	eps := g2Materialize(t, bronze, work)
	_, _, before := g2Kinds(t, work)
	if err := Withdraw(work, eps[1].EpisodeID, "operator: wrong label"); err != nil {
		t.Fatal(err)
	}
	admits, withdraws, after := g2Kinds(t, work)
	if !bytes.HasPrefix(after, before) || admits[eps[1].EpisodeID] != 1 || withdraws != 1 {
		t.Fatalf("withdraw rewrote the ledger: prefix kept=%v, admit lines=%d, tombstones=%d", bytes.HasPrefix(after, before), admits[eps[1].EpisodeID], withdraws)
	}
}

// A withdrawn episode is never admitted again when offered directly to the
// ledger: neither the same id nor the same content under a new id.
func TestWithdrawnNeverReadmitted(t *testing.T) {
	bronze, work := t.TempDir(), t.TempDir()
	g2Bronze(t, bronze, 2)
	eps := g2Materialize(t, bronze, work)
	if err := Withdraw(work, eps[0].EpisodeID, "operator: wrong label"); err != nil {
		t.Fatal(err)
	}
	twin := eps[0]
	twin.Provenance.CreatedAt = twin.Provenance.CreatedAt.Add(24 * time.Hour)
	twin.EpisodeID = twin.ComputeEpisodeID()
	if twin.EpisodeID == eps[0].EpisodeID {
		t.Fatal("twin must get a new episode id")
	}
	_, _, before := g2Kinds(t, work)
	if err := recordAdmissions(filepath.Join(work, LedgerFile), append(eps, twin)); err != nil {
		t.Fatal(err)
	}
	_, _, after := g2Kinds(t, work)
	if !bytes.Equal(before, after) {
		t.Fatalf("withdrawn episode admitted again:\n%s", after[len(before):])
	}
}

// The same content under a new episode id (here: another collection time) stays
// withdrawn: the tombstone also carries the content key.
func TestWithdrawSurvivesEpisodeIDDrift(t *testing.T) {
	bronze, work := t.TempDir(), t.TempDir()
	file := filepath.Join(bronze, "g2.jsonl")
	if err := os.WriteFile(file, []byte(g2Line("g2drift", "g2 drift task", "2026-01-01T00:00:00Z")), 0o640); err != nil {
		t.Fatal(err)
	}
	eps := g2Materialize(t, bronze, work)
	if err := Withdraw(work, eps[0].EpisodeID, "operator: wrong label"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(g2Line("g2drift", "g2 drift task", "2026-02-02T00:00:00Z")), 0o640); err != nil {
		t.Fatal(err)
	}
	n, err := materialize(bronze, filepath.Join(work, "gold.jsonl"))
	if !errors.Is(err, errAllWithdrawn) || n != 0 {
		t.Fatalf("tombstone lost when the episode id changed: n=%d err=%v", n, err)
	}
}

// Withdraw refuses an unknown id and an empty reason, and writes one tombstone
// however often it is repeated.
func TestWithdrawIdempotentAndRefusesUnknown(t *testing.T) {
	bronze, work := t.TempDir(), t.TempDir()
	g2Bronze(t, bronze, 1)
	eps := g2Materialize(t, bronze, work)
	if err := Withdraw(work, "sha256:not-admitted", "x"); !errors.Is(err, ErrNotAdmitted) {
		t.Fatalf("unknown id: %v, want ErrNotAdmitted", err)
	}
	if err := Withdraw(work, eps[0].EpisodeID, ""); err == nil {
		t.Fatal("withdraw without a reason accepted")
	}
	for i := 0; i < 3; i++ {
		if err := Withdraw(work, eps[0].EpisodeID, "operator: wrong label"); err != nil {
			t.Fatal(err)
		}
	}
	if _, withdraws, _ := g2Kinds(t, work); withdraws != 1 {
		t.Fatalf("repeated withdraw wrote %d tombstones, want 1", withdraws)
	}
}

// The ledger takes only what the G1 predicate admits: no line, no outbox entry.
func TestLedgerRefusesInadmissibleEpisode(t *testing.T) {
	work := t.TempDir()
	ep := schema.SupervisionEpisode{EpisodeID: "sha256:g2-unverified", Outcome: schema.OutcomeLabel{Verified: true}}
	err := recordAdmissions(filepath.Join(work, LedgerFile), []schema.SupervisionEpisode{ep})
	admits, _, _ := g2Kinds(t, work)
	pending, _ := g2Outbox(t, work)
	if err == nil || len(admits) != 0 || len(pending) != 0 {
		t.Fatalf("inadmissible episode recorded: err=%v admits=%d pending=%d", err, len(admits), len(pending))
	}
}

// g2BlockOutbox makes the outbox unwritable (a directory in its place).
func g2BlockOutbox(t *testing.T, work string) {
	t.Helper()
	if err := os.Mkdir(filepath.Join(work, OutboxFile), 0o750); err != nil {
		t.Fatal(err)
	}
}

// An outbox that cannot be written fails the gold step (after the ledger line).
func TestOutboxWriteFailureFailsClosed(t *testing.T) {
	bronze, work := t.TempDir(), t.TempDir()
	g2Bronze(t, bronze, 2)
	g2BlockOutbox(t, work)
	_, err := materialize(bronze, filepath.Join(work, "gold.jsonl"))
	if err == nil || !strings.Contains(err.Error(), "feed outbox") {
		t.Fatalf("outbox failure did not fail the cycle: %v", err)
	}
	if admits, _, _ := g2Kinds(t, work); len(admits) != 2 {
		t.Fatalf("ledger must be written before the outbox: %d admits, want 2", len(admits))
	}
}

// The sink only ever sees records with a pending outbox line on disk.
func TestSinkOnlyAfterDurableOutbox(t *testing.T) {
	bronze, work := t.TempDir(), t.TempDir()
	g2Bronze(t, bronze, 2)
	g2BlockOutbox(t, work)
	materialize(bronze, filepath.Join(work, "gold.jsonl")) // fails at the outbox; checked above
	sink := &g2Sink{}
	deliverOutbox(context.Background(), work, sink)
	if got := sink.ids(); len(got) != 0 {
		t.Fatalf("sink called without a durable outbox line: %v", got)
	}
}

// After a failed outbox write, the next cycle queues the missing lines.
func TestOutboxRepairsAfterFailedWrite(t *testing.T) {
	bronze, work := t.TempDir(), t.TempDir()
	g2Bronze(t, bronze, 2)
	g2BlockOutbox(t, work)
	materialize(bronze, filepath.Join(work, "gold.jsonl"))
	if err := os.Remove(filepath.Join(work, OutboxFile)); err != nil {
		t.Fatal(err)
	}
	g2Materialize(t, bronze, work)
	sink := &g2Sink{}
	if n, err := deliverOutbox(context.Background(), work, sink); err != nil || n != 2 {
		t.Fatalf("outbox not repaired: sent %d, %v; want 2", n, err)
	}
}

// A sink failure leaves the record pending; the next delivery sends each
// record exactly once, in admission order, and a third sends nothing.
func TestSinkFailureRetriesNextCycle(t *testing.T) {
	bronze, work := t.TempDir(), t.TempDir()
	g2Bronze(t, bronze, 3)
	g2Materialize(t, bronze, work)
	sink := &g2Sink{failN: 1}
	if n, err := deliverOutbox(context.Background(), work, sink); err == nil || n != 0 {
		t.Fatalf("first delivery: sent %d, err %v; want 0 and the sink error", n, err)
	}
	if _, acks := g2Outbox(t, work); len(acks) != 0 {
		t.Fatalf("failed delivery was acked: %v", acks)
	}
	if n, err := deliverOutbox(context.Background(), work, sink); err != nil || n != 3 {
		t.Fatalf("retry: sent %d, %v; want 3", n, err)
	}
	if n, _ := deliverOutbox(context.Background(), work, sink); n != 0 {
		t.Fatalf("record sent twice: third delivery sent %d", n)
	}
	pending, acks := g2Outbox(t, work)
	got := sink.ids()
	if len(got) != 3 || len(acks) != 3 {
		t.Fatalf("record sent twice or lost: sink %v, acks %v", got, acks)
	}
	for i, id := range got {
		if pending[id] != 1 || acks[id] != 1 || (i > 0 && got[i-1] == id) {
			t.Fatalf("record sent twice or lost: %s pending %d acks %d", id, pending[id], acks[id])
		}
	}
}

// A record withdrawn before it was published is never sent.
func TestWithdrawnBeforePublishNeverSent(t *testing.T) {
	bronze, work := t.TempDir(), t.TempDir()
	g2Bronze(t, bronze, 2)
	eps := g2Materialize(t, bronze, work)
	if err := Withdraw(work, eps[0].EpisodeID, "operator: wrong label"); err != nil {
		t.Fatal(err)
	}
	sink := &g2Sink{}
	if _, err := deliverOutbox(context.Background(), work, sink); err != nil {
		t.Fatal(err)
	}
	for _, id := range sink.ids() {
		if id == eps[0].EpisodeID {
			t.Fatalf("withdrawn record published: %s", id)
		}
	}
	if len(sink.ids()) != 1 {
		t.Fatalf("sink got %v, want only the other record", sink.ids())
	}
}

// Run wires the sink: two cycles over the same Bronze publish each admission once,
// with the reason and gate that admitted it.
func TestRunPublishesOnceAcrossCycles(t *testing.T) {
	bin, _ := fakeTrainer(t, 0)
	c := cfg(t, bin)
	c.Force = true
	sink := &g2Sink{}
	c.Sink = sink
	bronze(t, c.BronzeDir, 3)
	st, err := Run(context.Background(), c)
	if err != nil || st.Published != 3 {
		t.Fatalf("Run did not publish: %+v %v", st, err)
	}
	if st2, err := Run(context.Background(), c); err != nil || st2.Published != 0 {
		t.Fatalf("Run published again: %+v %v", st2, err)
	}
	if len(sink.ids()) != 3 {
		t.Fatalf("Run did not publish each admission once: %v", sink.ids())
	}
	for _, r := range sink.got {
		if r.Kind != KindAdmit || r.Reason != "test_passed" || r.Gate != admissionGate || r.ContentKey == "" {
			t.Fatalf("published record incomplete: %+v", r)
		}
	}
}

// A pre-G2 ledger (no kind, admissions duplicated each cycle) is read as is:
// nothing is admitted twice and every id gets exactly one outbox line.
func TestLedgerReadsLegacyLines(t *testing.T) {
	bronze, work := t.TempDir(), t.TempDir()
	g2Bronze(t, bronze, 2)
	eps := g2Materialize(t, bronze, t.TempDir())
	var legacy strings.Builder
	for i := 0; i < 2; i++ {
		for _, ep := range eps {
			fmt.Fprintf(&legacy, `{"episode_id":%q,"source":"cli","verified":true,"tests_passed":true,"human_override":false,"reason":"test_passed","gate":"verified-outcome-v2","admitted_at":"2026-01-01T00:00:00Z"}`+"\n", ep.EpisodeID)
		}
	}
	if err := os.WriteFile(filepath.Join(work, LedgerFile), []byte(legacy.String()), 0o640); err != nil {
		t.Fatal(err)
	}
	g2Materialize(t, bronze, work)
	admits, _, raw := g2Kinds(t, work)
	pending, _ := g2Outbox(t, work)
	if string(raw) != legacy.String() {
		t.Fatalf("legacy ledger re-admitted or rewritten:\n%s", raw)
	}
	for _, ep := range eps {
		if admits[ep.EpisodeID] != 2 || pending[ep.EpisodeID] != 1 {
			t.Fatalf("legacy id %s: %d ledger lines, %d pending; want 2 (as found), 1", ep.EpisodeID, admits[ep.EpisodeID], pending[ep.EpisodeID])
		}
	}
}

// A damaged ledger stops the gold step before gold is written.
func TestCorruptLedgerFailsClosed(t *testing.T) {
	bronze, work := t.TempDir(), t.TempDir()
	g2Bronze(t, bronze, 1)
	if err := os.WriteFile(filepath.Join(work, LedgerFile), []byte("{\"kind\":\"admit\",\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	_, err := materialize(bronze, filepath.Join(work, "gold.jsonl"))
	if _, statErr := os.Stat(filepath.Join(work, "gold.jsonl")); err == nil || statErr == nil {
		t.Fatalf("corrupt ledger did not fail closed: err=%v, gold written=%v", err, statErr == nil)
	}
}

// --- SUP 22:26 hard lines (one named test each) ---

// g2Restart drops every in-process ledger state, as a new process would have.
func g2Restart() {
	ledgerLocks.Range(func(k, _ any) bool { ledgerLocks.Delete(k); return true })
}

// g2GoldLines maps episode_id -> its exact gold.jsonl line.
func g2GoldLines(t *testing.T, gold string) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(gold)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, l := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var h struct {
			EpisodeID string `json:"episode_id"`
		}
		if err := json.Unmarshal([]byte(l), &h); err != nil {
			t.Fatal(err)
		}
		out[h.EpisodeID] = l
	}
	return out
}

// HL1: re-running a cycle on the same episodes writes no duplicate admission.
func TestRerunCycleWritesNoDuplicateAdmission(t *testing.T) {
	bin, _ := fakeTrainer(t, 0)
	c := cfg(t, bin)
	c.Force = true
	bronze(t, c.BronzeDir, 3)
	for i := 0; i < 3; i++ {
		if _, err := Run(context.Background(), c); err != nil {
			t.Fatal(err)
		}
	}
	admits, _, _ := g2Kinds(t, c.WorkDir)
	pending, _ := g2Outbox(t, c.WorkDir)
	if len(admits) != 3 {
		t.Fatalf("duplicate admission after re-run: %d ids, want 3", len(admits))
	}
	for id, n := range admits {
		if n != 1 || pending[id] != 1 {
			t.Fatalf("duplicate admission after re-run: %s has %d admit lines, %d pending lines", id, n, pending[id])
		}
	}
}

// HL2: a withdrawn episode never reaches gold, and its tombstone survives a restart.
func TestTombstoneSurvivesRestart(t *testing.T) {
	bin, _ := fakeTrainer(t, 0)
	c := cfg(t, bin)
	c.Force = true
	bronze(t, c.BronzeDir, 3)
	gold := filepath.Join(c.WorkDir, "gold.jsonl")
	if _, err := Run(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	gone := m6GoldEpisodes(t, gold)[0].EpisodeID
	if err := Withdraw(c.WorkDir, gone, "operator: wrong label"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		g2Restart()
		st, err := Run(context.Background(), c)
		if err != nil || st.Episodes != 2 {
			t.Fatalf("withdrawn episode back in gold after restart: %+v %v", st, err)
		}
		if _, back := g2GoldLines(t, gold)[gone]; back {
			t.Fatalf("withdrawn episode back in gold after restart: %s", gone)
		}
	}
	if _, withdraws, _ := g2Kinds(t, c.WorkDir); withdraws != 1 {
		t.Fatalf("tombstone lost or duplicated across restarts: %d tombstones", withdraws)
	}
}

// g2IdemSink is an idempotent feed: it stores one record per episode id however
// often the same record is published, and counts every call.
type g2IdemSink struct {
	mu    sync.Mutex
	calls map[string]int
	store map[string]AdmissionRecord
	failN int
	onOK  func()
}

func (s *g2IdemSink) Admitted(_ context.Context, rec AdmissionRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls[rec.EpisodeID]++
	if s.failN > 0 {
		s.failN--
		return errors.New("feed unavailable")
	}
	s.store[rec.EpisodeID] = rec
	if s.onOK != nil {
		f := s.onOK
		s.onOK = nil
		f()
	}
	return nil
}

// HL3: delivery is at-least-once (a send whose outcome is unknown is repeated) and,
// with an idempotent sink, a duplicate publish is still one record.
func TestOutboxAtLeastOnceIdempotentSink(t *testing.T) {
	bronze, work := t.TempDir(), t.TempDir()
	g2Bronze(t, bronze, 3)
	eps := g2Materialize(t, bronze, work)
	outbox := filepath.Join(work, OutboxFile)
	sink := &g2IdemSink{calls: map[string]int{}, store: map[string]AdmissionRecord{}, failN: 1}
	// 1. the feed is down: nothing acked
	if _, err := deliverOutbox(context.Background(), work, sink); err == nil {
		t.Fatal("first delivery: want the sink error")
	}
	// 2. the feed accepts, but the ack cannot be written (outcome unknown to us)
	sink.onOK = func() {
		if err := os.Chmod(outbox, 0o444); err != nil {
			t.Error(err)
		}
	}
	if _, err := deliverOutbox(context.Background(), work, sink); err == nil {
		t.Fatal("second delivery: want the ack write error")
	}
	if err := os.Chmod(outbox, 0o640); err != nil {
		t.Fatal(err)
	}
	// 3. a later cycle re-sends what has no ack; 4. then nothing is left
	if _, err := deliverOutbox(context.Background(), work, sink); err != nil {
		t.Fatal(err)
	}
	if n, err := deliverOutbox(context.Background(), work, sink); err != nil || n != 0 {
		t.Fatalf("fourth delivery sent %d, %v; want 0", n, err)
	}
	_, acks := g2Outbox(t, work)
	if len(sink.store) != len(eps) {
		t.Fatalf("at-least-once broken: feed holds %d records, want %d (calls %v)", len(sink.store), len(eps), sink.calls)
	}
	for _, ep := range eps {
		if _, ok := sink.store[ep.EpisodeID]; !ok || acks[ep.EpisodeID] != 1 {
			t.Fatalf("at-least-once broken: %s stored=%v acks=%d", ep.EpisodeID, ok, acks[ep.EpisodeID])
		}
	}
	first := eps[0].EpisodeID
	for _, ep := range eps {
		if sink.calls[ep.EpisodeID] > 1 {
			first = ep.EpisodeID
			break
		}
	}
	if sink.calls[first] < 3 {
		t.Fatalf("at-least-once broken: the unacked record was sent %d times, want 3 (fail, accepted-unacked, resend)", sink.calls[first])
	}
}

// HL4: existing gold records are never rewritten. Every earlier state of the
// ledger (including pre-G2 lines) stays a byte prefix of every later state, and a
// regenerated gold.jsonl keeps each surviving episode's line byte-identical.
func TestExistingGoldRecordsNeverRewritten(t *testing.T) {
	bronze, work := t.TempDir(), t.TempDir()
	g2Bronze(t, bronze, 2)
	eps := g2Materialize(t, bronze, t.TempDir())
	var legacy strings.Builder
	for i := 0; i < 2; i++ {
		for _, ep := range eps {
			fmt.Fprintf(&legacy, `{"episode_id":%q,"source":"cli","verified":true,"tests_passed":true,"human_override":false,"reason":"test_passed","gate":"verified-outcome-v2","admitted_at":"2026-01-01T00:00:00Z"}`+"\n", ep.EpisodeID)
		}
	}
	ledger := filepath.Join(work, LedgerFile)
	if err := os.WriteFile(ledger, []byte(legacy.String()), 0o640); err != nil {
		t.Fatal(err)
	}
	gold := filepath.Join(work, "gold.jsonl")
	prev := []byte(legacy.String())
	step := func(what string) {
		t.Helper()
		cur, err := os.ReadFile(ledger)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.HasPrefix(cur, prev) {
			t.Fatalf("existing gold record rewritten at %s:\nbefore:\n%s\nafter:\n%s", what, prev, cur)
		}
		prev = cur
	}
	g2Materialize(t, bronze, work)
	step("first cycle")
	first := g2GoldLines(t, gold)
	f, err := os.OpenFile(filepath.Join(bronze, "g2.jsonl"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(g2Line("g2new", "g2 new task", "2026-01-02T00:00:00Z")); err != nil {
		t.Fatal(err)
	}
	f.Close()
	g2Materialize(t, bronze, work)
	step("cycle with a new episode")
	lines := g2GoldLines(t, gold)
	var added string
	for id := range lines {
		if _, old := first[id]; !old {
			added = id
		}
	}
	if added == "" {
		t.Fatal("new episode not admitted")
	}
	if err := Withdraw(work, added, "operator: wrong label"); err != nil {
		t.Fatal(err)
	}
	step("withdraw")
	g2Materialize(t, bronze, work)
	step("cycle after withdraw")
	last := g2GoldLines(t, gold)
	for id, l := range first {
		if last[id] != l {
			t.Fatalf("existing gold record rewritten in gold.jsonl: %s\nbefore %s\nafter  %s", id, l, last[id])
		}
	}
}
