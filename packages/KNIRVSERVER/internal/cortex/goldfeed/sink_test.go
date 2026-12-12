package goldfeed

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"

	"knirv-server/internal/cortex/feedwire"
	"knirv-server/internal/cortex/releasefeed"
)

// Synthetic keys only (bytes.Repeat); SDK canonical signing through releasefeed.

const testChainID = "knirv-test-1"

func testKey(b byte) []byte { return bytes.Repeat([]byte{b}, 32) }

func addressOf(t *testing.T, key []byte) string {
	t.Helper()
	signed, err := knirvsigning.SignMessage(key, knirvsigning.MessageEnvelope{
		SchemaVersion: knirvsigning.MessageSchemaVersion, Domain: releasefeed.SigningDomain, Purpose: "test-probe",
		ChainID: testChainID, Nonce: "probe", IssuedAtUnix: 1_800_000_000, ExpiresAtUnix: 1_800_000_060,
	})
	if err != nil {
		t.Fatalf("probe sign: %v", err)
	}
	return signed.Address
}

func clock() func() time.Time {
	var mu sync.Mutex
	now := time.Unix(1_800_000_000, 0)
	return func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		now = now.Add(time.Second)
		return now
	}
}

func openFeed(t *testing.T, signed bool) (*releasefeed.Store, string) {
	t.Helper()
	key := testKey(0x22)
	addr := addressOf(t, key)
	opts := releasefeed.Options{ChainID: testChainID, SignerAddress: addr, Now: clock()}
	if signed {
		opts.Signer = releasefeed.KeySigner(key)
	}
	s, err := releasefeed.Open(opts)
	if err != nil {
		t.Fatalf("open feed: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, addr
}

func admission(ep string) Admission {
	return Admission{
		Kind: KindAdmit, EpisodeID: ep, ContentKey: "ck-" + ep, Source: "cli-session",
		Verified: true, TestsPassed: true, Reason: "verified-and-tested", Gate: "strict",
		AdmittedAt: time.Date(2026, 12, 11, 1, 0, 0, 0, time.UTC),
	}
}

func entries(t *testing.T, s *releasefeed.Store, cortex string) []releasefeed.Entry {
	t.Helper()
	p, err := s.List(cortex, 0, releasefeed.MaxPageSize)
	if err != nil {
		t.Fatalf("list %s: %v", cortex, err)
	}
	return p.Entries
}

// TestFeedLineContractPinned is the ONE test that pins the feed line contract of
// this package (package doc: owner OQ-5 A and OQ-14 A). It replaces
// TestQ5AssumptionPinned, which pinned an empty stem_id before OQ-14 A. If the
// owner changes the contract, this test, and only this test, must change.
func TestFeedLineContractPinned(t *testing.T) {
	feed, addr := openFeed(t, true)
	sink := NewSink(feed, "cortex-a", "stem-a")
	if err := sink.Admitted(context.Background(), admission("ep-0001")); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	got := entries(t, feed, "cortex-a")
	if len(got) != 1 {
		t.Fatalf("contract: want 1 line for one admission, got %d", len(got))
	}
	e := got[0]
	want := map[string][2]string{
		"kind":          {string(e.Kind), "gold-admission"},
		"grant_id":      {e.GrantID, ""},
		"stem_id":       {e.StemID, "stem-a"},
		"connection_id": {e.ConnectionID, ""},
		"amount_nrn":    {e.AmountNRN, ""},
		"resource_id":   {e.ResourceID, "ep-0001"},
		"ref_id":        {e.RefID, "ep-0001"},
		"cortex_id":     {e.CortexID, "cortex-a"},
	}
	keys := make([]string, 0, len(want))
	for k := range want {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if want[k][0] != want[k][1] {
			t.Errorf("feed line contract: %s = %q, want %q", k, want[k][0], want[k][1])
		}
	}
	if releasefeed.KindGoldAdmission != "gold-admission" {
		t.Errorf("feed line contract: KindGoldAdmission = %q", releasefeed.KindGoldAdmission)
	}
	if err := releasefeed.VerifyChain(got, testChainID, addr); err != nil {
		t.Fatalf("contract: the line does not verify: %v", err)
	}
}

// TestRepublishRecordsOnce: the outbox re-publishes an admission whose ack line
// was lost. Every delivery is acked (nil) and the feed holds one line.
func TestRepublishRecordsOnce(t *testing.T) {
	feed, addr := openFeed(t, true)
	sink := NewSink(feed, "cortex-a", "stem-a")
	for i := 0; i < 3; i++ {
		for _, ep := range []string{"ep-0001", "ep-0002"} {
			if err := sink.Admitted(context.Background(), admission(ep)); err != nil {
				t.Fatalf("re-publish %d of %s must be acked: %v", i, ep, err)
			}
		}
	}
	got := entries(t, feed, "cortex-a")
	if len(got) != 2 || feed.Len() != 2 {
		t.Fatalf("re-publish recorded more than once: %d lines for 2 admissions", len(got))
	}
	if err := releasefeed.VerifyCortexChain(got, "cortex-a", testChainID, addr); err != nil {
		t.Fatalf("cortex chain: %v", err)
	}
	// the same episode in another Cortex is that Cortex's own line
	if err := NewSink(feed, "cortex-b", "stem-a").Admitted(context.Background(), admission("ep-0001")); err != nil {
		t.Fatalf("other cortex: %v", err)
	}
	if n := len(entries(t, feed, "cortex-b")); n != 1 {
		t.Fatalf("other cortex: want 1 line, got %d", n)
	}
}

// TestConcurrentRepublishRecordsOnce: deliveries of one admission racing each
// other (run under -race) are all acked and write one line.
func TestConcurrentRepublishRecordsOnce(t *testing.T) {
	for round := 0; round < 30; round++ {
		feed, _ := openFeed(t, true)
		sink := NewSink(feed, "cortex-a", "stem-a")
		const n = 8
		var wg sync.WaitGroup
		start := make(chan struct{})
		errs := make([]error, n)
		for i := 0; i < n; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-start
				errs[i] = sink.Admitted(context.Background(), admission("ep-race"))
			}(i)
		}
		close(start)
		wg.Wait()
		for i, err := range errs {
			if err != nil {
				t.Fatalf("round %d: concurrent delivery %d must be acked: %v", round, i, err)
			}
		}
		if feed.Len() != 1 {
			t.Fatalf("round %d: concurrent deliveries wrote %d lines, want 1", round, feed.Len())
		}
	}
}

const canary = "SECRETcanary7f3e"

// feedBytes is every published form of a Cortex's feed: the lines as JSON, the
// JSON export and the CSV export.
func feedBytes(t *testing.T, feed *releasefeed.Store, cortex string) []byte {
	t.Helper()
	var b bytes.Buffer
	for _, e := range entries(t, feed, cortex) {
		line, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(line)
	}
	x, err := feed.ExportJSON(cortex)
	if err != nil {
		t.Fatal(err)
	}
	xj, err := json.Marshal(x)
	if err != nil {
		t.Fatal(err)
	}
	b.Write(xj)
	csv, err := feed.ExportCSV(cortex)
	if err != nil {
		t.Fatal(err)
	}
	b.Write(csv)
	return b.Bytes()
}

// TestNoSecretInFeedRecords: the admission's source, reason, gate and content
// key never reach the feed. Negative control: the same detector finds the
// canary when it is in a field the feed does publish (the episode ID).
func TestNoSecretInFeedRecords(t *testing.T) {
	feed, _ := openFeed(t, true)
	sink := NewSink(feed, "cortex-a", "stem-a")
	a := admission("ep-0001")
	a.Source, a.Reason, a.Gate, a.ContentKey = canary+"-src", canary+"-reason", canary+"-gate", canary+"-ck"
	if err := sink.Admitted(context.Background(), a); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	if bytes.Contains(feedBytes(t, feed, "cortex-a"), []byte(canary)) {
		t.Fatalf("secret leak: a feed record carries admission text (%s)", canary)
	}
	// negative control: the detector is not blind
	ctl, _ := openFeed(t, true)
	if err := NewSink(ctl, "cortex-a", "stem-a").Admitted(context.Background(), admission("ep-"+canary)); err != nil {
		t.Fatalf("control deliver: %v", err)
	}
	if !bytes.Contains(feedBytes(t, ctl, "cortex-a"), []byte(canary)) {
		t.Fatal("negative control: the detector did not find a canary that is in the feed")
	}
}

// cycleAdmitLine is one admission exactly as KNIRVMODELS cycle.AdmissionRecord
// encodes it (ledger.go, T-256 live), every field set.
const cycleAdmitLine = `{"kind":"admit","episode_id":"ep-0001","content_key":"ck-1","source":"cli-session","verified":true,"tests_passed":true,"human_override":false,"reason":"verified-and-tested","gate":"strict","admitted_at":"2026-12-11T01:00:00Z"}`

// TestAdmissionJSONMatchesCycleRecord: the cycle's JSON decodes into Admission
// with nothing unknown and re-encodes to the same bytes.
func TestAdmissionJSONMatchesCycleRecord(t *testing.T) {
	dec := json.NewDecoder(strings.NewReader(cycleAdmitLine))
	dec.DisallowUnknownFields()
	var a Admission
	if err := dec.Decode(&a); err != nil {
		t.Fatalf("decode cycle record: %v", err)
	}
	out, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != cycleAdmitLine {
		t.Fatalf("Admission does not round-trip the cycle record:\n got %s\nwant %s", out, cycleAdmitLine)
	}
}

// TestRefusesNonAdmission: a withdraw (or unknown) line is refused and writes
// nothing; a legacy line with no kind is an admission.
func TestRefusesNonAdmission(t *testing.T) {
	feed, _ := openFeed(t, true)
	sink := NewSink(feed, "cortex-a", "stem-a")
	for _, k := range []string{"withdraw", "pending", "ADMIT"} {
		a := admission("ep-" + strings.ToLower(k))
		a.Kind = k
		if err := sink.Admitted(context.Background(), a); !errors.Is(err, ErrNotAdmission) {
			t.Fatalf("kind %q: want ErrNotAdmission, got %v", k, err)
		}
	}
	if feed.Len() != 0 {
		t.Fatalf("a refused record wrote %d lines", feed.Len())
	}
	legacy := admission("ep-legacy")
	legacy.Kind = ""
	if err := sink.Admitted(context.Background(), legacy); err != nil {
		t.Fatalf("legacy admit line: %v", err)
	}
	if feed.Len() != 1 {
		t.Fatalf("legacy admit: want 1 line, got %d", feed.Len())
	}
}

// TestEpisodeCollisionRefused: a different line already holds the episode's
// ref in this Cortex. The admission is refused, nothing is added.
func TestEpisodeCollisionRefused(t *testing.T) {
	feed, _ := openFeed(t, true)
	if _, err := feed.Append(releasefeed.Release{
		CortexID: "cortex-a", StemID: "stem-a", Kind: releasefeed.KindGoldAdmission, ResourceID: "ep-other", RefID: "ep-0001",
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	err := NewSink(feed, "cortex-a", "stem-a").Admitted(context.Background(), admission("ep-0001"))
	if !errors.Is(err, ErrEpisodeCollision) {
		t.Fatalf("want ErrEpisodeCollision, got %v", err)
	}
	if feed.Len() != 1 {
		t.Fatalf("a collision wrote a line: %d lines", feed.Len())
	}
}

// TestFeedErrorIsReturnedForRetry: a feed that cannot append returns the error
// (the outbox keeps the record, no ack); a cancelled context writes nothing.
func TestFeedErrorIsReturnedForRetry(t *testing.T) {
	ro, _ := openFeed(t, false)
	if err := NewSink(ro, "cortex-a", "stem-a").Admitted(context.Background(), admission("ep-0001")); err == nil {
		t.Fatal("a read-only feed must return an error, not ack")
	}
	if ro.Len() != 0 {
		t.Fatalf("read-only feed has %d lines", ro.Len())
	}
	feed, _ := openFeed(t, true)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := NewSink(feed, "cortex-a", "stem-a").Admitted(ctx, admission("ep-0001")); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled context: want context.Canceled, got %v", err)
	}
	if feed.Len() != 0 {
		t.Fatalf("cancelled context wrote %d lines", feed.Len())
	}
	bad := admission("ep with space")
	if err := NewSink(feed, "cortex-a", "stem-a").Admitted(context.Background(), bad); err == nil {
		t.Fatal("an invalid episode id must return the feed's error")
	}
}

// TestRecorderHasFeedwireShape: the Recorder is the live T-257 feedwire shape
// (each is assignable to the other).
func TestRecorderHasFeedwireShape(t *testing.T) {
	feed, _ := openFeed(t, true)
	var fw feedwire.Recorder = feed
	var r Recorder = fw
	var back feedwire.Recorder = r
	if fmt.Sprintf("%p", back) != fmt.Sprintf("%p", feed) {
		t.Fatal("recorder shape: not the same store")
	}
}

// TestSinkWithoutStemRecordsNothing: OQ-14 A, every gold-admission line names
// its Stem. A Sink built without one returns ErrNoStem (the outbox keeps the
// record) and writes nothing.
func TestSinkWithoutStemRecordsNothing(t *testing.T) {
	feed, _ := openFeed(t, true)
	err := NewSink(feed, "cortex-a", "").Admitted(context.Background(), admission("ep-0001"))
	if !errors.Is(err, ErrNoStem) {
		t.Fatalf("sink without a stem: want ErrNoStem, got %v", err)
	}
	if feed.Len() != 0 {
		t.Fatalf("sink without a stem wrote %d lines", feed.Len())
	}
}

// TestOtherStemSameEpisodeNotAcked: the episode is already in this Cortex's feed
// under Stem A. Stem B's sink must not ack it as recorded (the line names A, not
// B): it is ErrEpisodeCollision, and nothing is added.
func TestOtherStemSameEpisodeNotAcked(t *testing.T) {
	feed, _ := openFeed(t, true)
	if err := NewSink(feed, "cortex-a", "stem-a").Admitted(context.Background(), admission("ep-0001")); err != nil {
		t.Fatalf("stem-a deliver: %v", err)
	}
	err := NewSink(feed, "cortex-a", "stem-b").Admitted(context.Background(), admission("ep-0001"))
	if !errors.Is(err, ErrEpisodeCollision) {
		t.Fatalf("other stem, same episode: want ErrEpisodeCollision, got %v", err)
	}
	if feed.Len() != 1 {
		t.Fatalf("other stem, same episode: want 1 line, got %d", feed.Len())
	}
}
