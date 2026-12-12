package feedwire

import (
	"bytes"
	"encoding/json"
	"errors"
	"go/parser"
	"go/token"
	"os"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"

	"knirv-server/internal/cortex/releasefeed"
	"knirv-server/internal/proctor"
)

const testChainID = "knirv-test-1"

var testNow = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

func testKey(b byte) []byte { return bytes.Repeat([]byte{b}, 32) }

// addressOf returns the SDK address of a private key by signing a probe envelope.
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

// clock is a fixed 2027 start that moves one second per call, far from the wall
// clock: lines must verify at their issue time.
func clock() func() time.Time {
	now := time.Unix(1_800_000_000, 0)
	return func() time.Time {
		now = now.Add(time.Second)
		return now
	}
}

func openFeed(t *testing.T) (*releasefeed.Store, string) {
	t.Helper()
	key := testKey(0x11)
	addr := addressOf(t, key)
	s, err := releasefeed.Open(releasefeed.Options{
		ChainID: testChainID, SignerAddress: addr, Signer: releasefeed.KeySigner(key), Now: clock(),
	})
	if err != nil {
		t.Fatalf("open feed: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, addr
}

// facts is the caller's grant lookup.
type facts map[string]proctor.GrantRef

func (f facts) GrantRefFor(id string) (proctor.GrantRef, bool) { g, ok := f[id]; return g, ok }

func capOf(n uint64) *uint64 { return &n }

// grant is a valid grant for one connection: cap 100 NRN, valid for an hour.
func grant(conn, proctorID, cortex string) proctor.GrantRef {
	return proctor.GrantRef{
		GrantID: "grant-" + conn, ConnectionID: conn, ProctorID: proctorID, CortexID: cortex,
		StemID: "stem-1", HoldID: "hold-" + conn, ExpiresAt: testNow.Add(time.Hour), CapNRN: capOf(100),
		Resources: []string{"knirv://skill/lint"}, Actions: []string{"invoke"},
	}
}

func request(id, conn string, spend uint64) proctor.Request {
	return proctor.Request{
		RequestID: id, ConnectionID: conn, StemID: "stem-1", Resource: "knirv://skill/lint", Action: "invoke",
		MaxSpendNRN: spend, MaxUses: 2, TTL: 10 * time.Minute,
	}
}

// brokerCall is one ask the fake Broker made and the answer the Proctor gave.
type brokerCall struct {
	conn string
	g    proctor.GrantRef
	req  proctor.Request
	dec  proctor.Decision
	err  error
}

// walkPages pages one Cortex's feed with limit and checks that the pages join by
// cortex_seq. It returns the lines and the page count.
func walkPages(t *testing.T, feed *releasefeed.Store, cortex string, limit int) ([]releasefeed.Entry, int) {
	t.Helper()
	var out []releasefeed.Entry
	pages := 0
	var cursor uint64
	for {
		page, err := feed.List(cortex, cursor, limit)
		if err != nil {
			t.Fatalf("list %s after %d: %v", cortex, cursor, err)
		}
		if len(page.Entries) == 0 {
			break
		}
		if pages > 0 {
			prev, first := out[len(out)-1], page.Entries[0]
			if first.CortexSeq != prev.CortexSeq+1 {
				t.Fatalf("%s pages do not join: page %d starts at cortex_seq %d, the page before ends at %d",
					cortex, pages, first.CortexSeq, prev.CortexSeq)
			}
		}
		out = append(out, page.Entries...)
		pages++
		if page.NextCursor == 0 {
			break
		}
		cursor = page.NextCursor
	}
	return out, pages
}

// TestReleaseFeedMatchesBrokerCallLog is acceptance 1 of F3 through the real
// hook: a fake Broker drives asks through a real proctor.Service wrapped in
// RecordingProctor, the feed is a real in-memory releasefeed.Store, and the
// Broker's own call log is the oracle. In-process, no network, synthetic keys.
func TestReleaseFeedMatchesBrokerCallLog(t *testing.T) {
	feed, addr := openFeed(t)
	conns := []struct{ conn, proctorID, cortex string }{
		{"conn-a1", "proctor-a1", "cortex-a"},
		{"conn-a2", "proctor-a2", "cortex-a"},
		{"conn-b1", "proctor-b1", "cortex-b"},
		{"conn-b2", "proctor-b2", "cortex-b"},
	}
	fs := facts{}
	for _, c := range conns {
		fs[c.conn] = grant(c.conn, c.proctorID, c.cortex)
	}
	svc, err := proctor.NewService(proctor.ServiceConfig{ServerID: "server-1", Facts: fs})
	if err != nil {
		t.Fatal(err)
	}
	inners := map[string]*proctor.Proctor{}
	procs := map[string]*RecordingProctor{}
	for _, c := range conns {
		p, err := svc.ProctorFor(c.conn)
		if err != nil {
			t.Fatalf("proctor for %s: %v", c.conn, err)
		}
		inners[c.conn] = p
		procs[c.conn] = NewRecordingProctor(p, feed)
	}

	calls := []brokerCall{
		{conn: "conn-a1", req: request("r-a1-1", "conn-a1", 10)},
		{conn: "conn-a2", req: request("r-a2-1", "conn-a2", 20)},
		{conn: "conn-a1", req: request("r-a1-2", "conn-a1", 95)}, // over cap: 10+95 > 100
		{conn: "conn-b1", req: request("r-b1-1", "conn-b1", 30)},
		{conn: "conn-b2", req: request("r-b2-1", "conn-b2", 0)}, // zero spend
		{conn: "conn-a2", req: request("r-a2-2", "conn-a2", 5)},
		{conn: "conn-b1", req: request("r-b1-2", "conn-b1", 200)}, // over cap
		{conn: "conn-a1", req: request("r-a1-3", "conn-a1", 50)},
		{conn: "conn-b2", req: request("r-b2-2", "conn-b2", 70)},
		{conn: "conn-b1", req: request("r-b1-3", "conn-b1", 60)},
		{conn: "conn-a2", req: request("r-a2-3", "conn-a2", 80)}, // over cap: 25+80 > 100
		{conn: "conn-b2", req: request("r-b2-3", "conn-b2", 20)},
		{conn: "conn-a1", req: request("r-a1-1", "conn-a1", 10)}, // retry of an accepted ask
		{conn: "conn-b1", req: request("r-b1-1", "conn-b1", 30)}, // retry of an accepted ask
	}
	expired := grant("conn-a1", "proctor-a1", "cortex-a")
	expired.ExpiresAt = testNow.Add(-time.Minute)
	calls = append(calls, brokerCall{conn: "conn-a1", g: expired, req: request("r-a1-expired", "conn-a1", 1)})
	calls = append(calls, brokerCall{conn: "conn-x", g: grant("conn-x", "proctor-x", "cortex-a"), req: request("r-x-1", "conn-x", 5)})
	errNoProctor := errors.New("test: no proctor for the connection")

	for i := range calls {
		c := &calls[i]
		if c.g.GrantID == "" {
			c.g = fs[c.conn]
		}
		p := procs[c.conn]
		if p == nil {
			c.err = errNoProctor
			continue
		}
		c.dec, c.err = p.Check(c.g, c.req, testNow)
	}
	// Every ask above was recorded: the failure counter counts append errors only.
	for conn, p := range procs {
		if n := p.AppendFailures(); n != 0 {
			t.Errorf("%s: append failures = %d after only successful asks, want 0", conn, n)
		}
	}

	entries := map[string][]releasefeed.Entry{}
	pages := map[string]int{}
	for _, cortex := range []string{"cortex-a", "cortex-b"} {
		entries[cortex], pages[cortex] = walkPages(t, feed, cortex, 3)
	}
	lineRefs := map[string]int{}
	for _, list := range entries {
		for _, e := range list {
			lineRefs[e.RefID]++
		}
	}

	// (b) A refused ask writes no line.
	for _, c := range calls {
		if c.err == nil {
			continue
		}
		if lineRefs[c.req.RequestID] != 0 {
			t.Errorf("refused ask %s: the feed has a line for it", c.req.RequestID)
		}
	}

	// (c) A retried request has exactly one line and answers the first decision.
	for _, ref := range []string{"r-a1-1", "r-b1-1"} {
		var first, again *brokerCall
		for i := range calls {
			if calls[i].req.RequestID != ref {
				continue
			}
			if first == nil {
				first = &calls[i]
			} else {
				again = &calls[i]
			}
		}
		if first == nil || again == nil || first.err != nil {
			t.Fatalf("%s: the retry pair is not in the call log", ref)
		}
		if again.err != nil || !reflect.DeepEqual(again.dec, first.dec) {
			t.Fatalf("retry of %s: want the first decision and no error, got %v", ref, again.err)
		}
		if lineRefs[ref] != 1 {
			t.Fatalf("retry of %s: %d lines, want 1", ref, lineRefs[ref])
		}
	}

	// (a) Each Cortex's feed, walked by cursor, equals the Broker log's
	// accepted asks: same order, same fields.
	for _, cortex := range []string{"cortex-a", "cortex-b"} {
		if pages[cortex] < 2 {
			t.Fatalf("%s: %d pages with limit 3, want at least 2", cortex, pages[cortex])
		}
		var want []brokerCall
		seen := map[string]bool{}
		for _, c := range calls {
			if c.err != nil || c.g.CortexID != cortex || seen[c.req.RequestID] {
				continue
			}
			seen[c.req.RequestID] = true
			want = append(want, c)
		}
		got := entries[cortex]
		if len(got) != len(want) {
			t.Fatalf("%s: %d lines, want %d (the accepted asks)", cortex, len(got), len(want))
		}
		for i := range want {
			e := got[i]
			if e.Kind != releasefeed.KindSkillCall || e.GrantID != want[i].g.GrantID || e.StemID != want[i].g.StemID ||
				e.ConnectionID != want[i].conn || e.ResourceID != want[i].req.Resource ||
				e.AmountNRN != strconv.FormatUint(want[i].req.MaxSpendNRN, 10) || e.RefID != want[i].req.RequestID {
				t.Fatalf("%s line %d = (kind %s grant %s stem %s conn %s res %s amount %s ref %s), want the accepted ask %s",
					cortex, i, e.Kind, e.GrantID, e.StemID, e.ConnectionID, e.ResourceID, e.AmountNRN, e.RefID, want[i].req.RequestID)
			}
		}
	}

	// (d) Feed lines and Proctor.Requests() are 1:1 by (connection, ref_id).
	want := map[string]bool{}
	for conn, p := range inners {
		for _, d := range p.Requests() {
			want[conn+"\x00"+d.Ticket.RequestID] = true
		}
	}
	got := map[string]bool{}
	for _, list := range entries {
		for _, e := range list {
			got[e.ConnectionID+"\x00"+e.RefID] = true
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("feed lines %v != Proctor.Requests() %v", got, want)
	}

	// (e) The whole feed and each Cortex sub-chain verify.
	var all []releasefeed.Entry
	for _, list := range entries {
		all = append(all, list...)
	}
	sort.Slice(all, func(i, j int) bool { return all[i].Seq < all[j].Seq })
	if err := releasefeed.VerifyChain(all, testChainID, addr); err != nil {
		t.Fatalf("whole feed does not verify: %v", err)
	}
	for _, cortex := range []string{"cortex-a", "cortex-b"} {
		if err := releasefeed.VerifyCortexChain(entries[cortex], cortex, testChainID, addr); err != nil {
			t.Fatalf("%s sub-chain does not verify: %v", cortex, err)
		}
	}

	// (f) A Recorder that errors makes Check refuse.
	t.Run("a recorder error refuses the ask", func(t *testing.T) {
		g := grant("conn-a1", "proctor-a1", "cortex-a")
		svc, err := proctor.NewService(proctor.ServiceConfig{ServerID: "server-1", Facts: facts{"conn-a1": g}})
		if err != nil {
			t.Fatal(err)
		}
		p, err := svc.ProctorFor("conn-a1")
		if err != nil {
			t.Fatal(err)
		}
		rec := &failingRecorder{}
		rp := NewRecordingProctor(p, rec)
		dec, err := rp.Check(g, request("r-fail", "conn-a1", 25), testNow)
		if !errors.Is(err, errAppend) {
			t.Fatalf("a recorder error must refuse the ask, got %v", err)
		}
		if !reflect.DeepEqual(dec, proctor.Decision{}) {
			t.Fatalf("a recorder error returned a decision: %+v", dec)
		}
		if rec.appended != 1 {
			t.Fatalf("appends = %d, want 1", rec.appended)
		}
		if got := rp.AppendFailures(); got != 1 {
			t.Fatalf("append failures = %d, want 1", got)
		}
		// The inner Proctor records and commits the ask before the Append runs and
		// the exported API has no release (service.go:278-432), so the charge stays.
		// This is the known gap, pinned as a tripwire for follow-up card T-259
		// (Proctor Release): when T-259 lands this must become 0 records / 0 committed.
		if len(p.Requests()) != 1 || p.CommittedNRN() != 25 {
			t.Fatalf("inner records = %d committed = %d, want 1/25: T-259 (Proctor Release) must make this 0/0", len(p.Requests()), p.CommittedNRN())
		}
	})

	// (R1) The feed keys a ref per Cortex, the Proctor dedups per Connection: a
	// FindRef hit from another ask must not let an accepted ticket leave unrecorded.
	t.Run("a shared request id on another connection is refused", func(t *testing.T) {
		feed, _ := openFeed(t)
		ga := grant("conn-a1", "proctor-a1", "cortex-a")
		gb := grant("conn-a2", "proctor-a2", "cortex-a")
		svc, err := proctor.NewService(proctor.ServiceConfig{ServerID: "server-1", Facts: facts{"conn-a1": ga, "conn-a2": gb}})
		if err != nil {
			t.Fatal(err)
		}
		pa, err := svc.ProctorFor("conn-a1")
		if err != nil {
			t.Fatal(err)
		}
		pb, err := svc.ProctorFor("conn-a2")
		if err != nil {
			t.Fatal(err)
		}
		ra, rb := NewRecordingProctor(pa, feed), NewRecordingProctor(pb, feed)
		if _, err := ra.Check(ga, request("r-shared", "conn-a1", 10), testNow); err != nil {
			t.Fatalf("first ask: %v", err)
		}
		line, ok := feed.FindRef("cortex-a", releasefeed.KindSkillCall, "r-shared")
		if !ok {
			t.Fatal("first ask wrote no line")
		}
		dec, err := rb.Check(gb, request("r-shared", "conn-a2", 20), testNow)
		if !errors.Is(err, ErrRefCollision) {
			t.Fatalf("a shared request id on another connection: want ErrRefCollision, got %v", err)
		}
		if !reflect.DeepEqual(dec, proctor.Decision{}) {
			t.Fatalf("a ref collision returned a decision: %+v", dec)
		}
		if again, ok := feed.FindRef("cortex-a", releasefeed.KindSkillCall, "r-shared"); !ok || !reflect.DeepEqual(again, line) {
			t.Fatalf("the first line changed: %+v -> %+v", line, again)
		}
		if lines, _ := walkPages(t, feed, "cortex-a", 10); len(lines) != 1 {
			t.Fatalf("%d lines for cortex-a, want 1 (the collision wrote none)", len(lines))
		}
		// Same known gap as (f) (follow-up card T-259, Proctor Release): the second
		// Proctor has already recorded and committed the ask; the decorator only
		// keeps its Decision from leaving.
		if len(pb.Requests()) != 1 {
			t.Fatalf("inner records = %d, want 1: T-259 (Proctor Release) must make this 0", len(pb.Requests()))
		}
	})
}

var errAppend = errors.New("test: append failed")

type failingRecorder struct{ appended int }

func (f *failingRecorder) Append(releasefeed.Release) (releasefeed.Entry, error) {
	f.appended++
	return releasefeed.Entry{}, errAppend
}

func (f *failingRecorder) FindRef(string, releasefeed.Kind, string) (releasefeed.Entry, bool) {
	return releasefeed.Entry{}, false
}

// Sentinels that must never reach the feed: a secret, a child key and a grant body.
const (
	secretSentinel    = "SENTINEL-SECRET-9f3a"
	childKeySentinel  = "SENTINEL-CHILDKEY-4b1c"
	grantBodySentinel = "SENTINEL-GRANTBODY-7d2e"
)

// sentinels is the scan list: name -> value.
var sentinels = []struct{ name, value string }{
	{"secret", secretSentinel},
	{"child key", childKeySentinel},
	{"grant body", grantBodySentinel},
}

// TestFeedLinesCarryNoSentinels: a request and a grant carry sentinel strings
// for a secret (request advice), a child key (grant hold id) and a grant body
// (a grant resource the ask does not use). Every written feed line and the CSV
// and JSON exports are scanned: none may appear. A negative control plants a
// sentinel in a RECORDED field and requires the scan to find it, so the scan
// cannot pass by being blind.
func TestFeedLinesCarryNoSentinels(t *testing.T) {
	feed, _ := openFeed(t)
	g := grant("conn-a1", "proctor-a1", "cortex-a")
	g.HoldID = "hold-" + childKeySentinel
	g.Resources = append(g.Resources, "grant://"+grantBodySentinel)
	svc, err := proctor.NewService(proctor.ServiceConfig{ServerID: "server-1", Facts: facts{"conn-a1": g}})
	if err != nil {
		t.Fatal(err)
	}
	p, err := svc.ProctorFor("conn-a1")
	if err != nil {
		t.Fatal(err)
	}
	req := request("r-sentinel", "conn-a1", 7)
	req.Advice = secretSentinel
	dec, err := NewRecordingProctor(p, feed).Check(g, req, testNow)
	if err != nil {
		t.Fatalf("the ask with sentinels: %v", err)
	}
	// The sentinels really travelled through the pipeline: the Decision carries
	// them (advice and hold id), even though the feed must not.
	if dec.Ticket.Advice != secretSentinel || dec.Hold.HoldID != g.HoldID {
		t.Fatalf("the sentinels did not reach the Decision: advice %q hold %q", dec.Ticket.Advice, dec.Hold.HoldID)
	}
	lines, _ := walkPages(t, feed, "cortex-a", 10)
	if len(lines) != 1 {
		t.Fatalf("%d lines, want 1", len(lines))
	}
	line, err := json.Marshal(lines[0])
	if err != nil {
		t.Fatal(err)
	}
	csv, err := feed.ExportCSV("cortex-a")
	if err != nil {
		t.Fatalf("csv export: %v", err)
	}
	exported, err := feed.ExportJSON("cortex-a")
	if err != nil {
		t.Fatalf("json export: %v", err)
	}
	jsonExport, err := json.Marshal(exported)
	if err != nil {
		t.Fatal(err)
	}
	for _, art := range []struct{ name, text string }{
		{"feed line", string(line)},
		{"csv export", string(csv)},
		{"json export", string(jsonExport)},
	} {
		for _, s := range sentinels {
			if strings.Contains(art.text, s.value) {
				t.Errorf("%s sentinel appears in the %s", s.name, art.name)
			}
		}
	}

	t.Run("the scan catches a planted sentinel", func(t *testing.T) {
		feed, _ := openFeed(t)
		g := grant("conn-a1", "proctor-a1", "cortex-a")
		g.Resources = []string{"knirv://skill/" + secretSentinel}
		svc, err := proctor.NewService(proctor.ServiceConfig{ServerID: "server-1", Facts: facts{"conn-a1": g}})
		if err != nil {
			t.Fatal(err)
		}
		p, err := svc.ProctorFor("conn-a1")
		if err != nil {
			t.Fatal(err)
		}
		req := request("r-planted", "conn-a1", 1)
		req.Resource = g.Resources[0]
		if _, err := NewRecordingProctor(p, feed).Check(g, req, testNow); err != nil {
			t.Fatalf("planted ask: %v", err)
		}
		lines, _ := walkPages(t, feed, "cortex-a", 10)
		if len(lines) != 1 {
			t.Fatalf("%d lines, want 1", len(lines))
		}
		line, err := json.Marshal(lines[0])
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(line), secretSentinel) {
			t.Fatalf("the scan is blind: the planted sentinel %q is not found in the line", secretSentinel)
		}
	})
}

// TestRecordsGoOnlyThroughReleasefeed pins the recorder's import list: records go
// through the live releasefeed API (FindRef, Append) and the proctor types, and
// there is no second signing path here. Signing is releasefeed's alone:
// Store.Append builds the canonical envelope and calls Options.Signer
// (releasefeed/feed.go:578), which the caller sets to KeySigner ->
// knirvsigning.SignMessage (feed.go:201), the SDK path T-252 uses. This test's
// own probe signing (addressOf) is a fixture, not a record path.
func TestRecordsGoOnlyThroughReleasefeed(t *testing.T) {
	allowed := map[string]bool{
		"errors": true, "fmt": true, "strconv": true, "sync/atomic": true, "time": true,
		"knirv-server/internal/cortex/releasefeed": true,
		"knirv-server/internal/proctor":            true,
	}
	src, err := os.ReadFile("recorder.go")
	if err != nil {
		t.Fatal(err)
	}
	f, err := parser.ParseFile(token.NewFileSet(), "recorder.go", src, parser.ImportsOnly)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Imports) == 0 {
		t.Fatal("no imports found: the check did not run")
	}
	for _, imp := range f.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			t.Fatal(err)
		}
		if !allowed[path] {
			t.Errorf("recorder.go imports %q: records go only through the releasefeed API (Append/FindRef); no signing path belongs here", path)
		}
		delete(allowed, path)
	}
	for path := range allowed {
		t.Errorf("recorder.go no longer imports %q: update this pin if the design changed", path)
	}
}
