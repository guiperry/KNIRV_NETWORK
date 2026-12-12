package releasefeed

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
)

// signLine signs e as the feed signer of openStore would, with the nonce of nonceSeq.
// Tests use it to build lines that are correctly signed but break one rule, so that
// only that rule's check can refuse them.
func signLine(t *testing.T, e Entry, nonceSeq uint64) Entry {
	t.Helper()
	payload, err := e.payload()
	if err != nil {
		t.Fatal(err)
	}
	signed, err := KeySigner(testKey(0x11))(knirvsigning.MessageEnvelope{
		SchemaVersion: knirvsigning.MessageSchemaVersion, Domain: SigningDomain, Purpose: PurposeEntry,
		ChainID: testChainID, Nonce: entryNonce(nonceSeq), IssuedAtUnix: e.TimeUnix,
		ExpiresAtUnix: e.TimeUnix + envelopeWindowSeconds, Payload: payload,
	})
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	e.Signed = signed
	return e
}

// validRelease returns a release that meets the contract of kind.
func validRelease(kind Kind) Release {
	r := Release{CortexID: "cortex-k", GrantID: "grant-1", StemID: "stem-1", Kind: kind,
		ResourceID: "res-1", RefID: "ref-" + string(kind)}
	switch kind {
	case KindSkillCall, KindPaidCallSplit:
		r.AmountNRN = "12"
	case KindPublisherEarning:
		r.GrantID, r.AmountNRN = "", "3"
	case KindPatchApplied:
		r.GrantID, r.StemID = "", ""
	case KindGoldAdmission:
		r.GrantID, r.ResourceID = "", "episode-1"
	}
	return r
}

// TestKindContract: every kind of the v2 registry appends and verifies with its own
// ID rules, each rule refuses the release that breaks it, and a correctly signed
// line that breaks the contract does not verify either.
func TestKindContract(t *testing.T) {
	kinds := []Kind{KindChildKey, KindRecord, KindSkillCall, KindPaidCallSplit, KindPublisherEarning,
		KindPatchProposed, KindPatchApplied, KindGoldAdmission}
	if len(kinds) != len(kindRules) {
		t.Fatalf("registry has %d kinds, test knows %d", len(kindRules), len(kinds))
	}
	s := openStore(t, "")
	for _, k := range kinds {
		e, err := s.Append(validRelease(k))
		if err != nil {
			t.Fatalf("%s: valid release refused: %v", k, err)
		}
		if err := VerifyEntry(e, testChainID, s.opts.SignerAddress); err != nil {
			t.Fatalf("%s: valid line does not verify: %v", k, err)
		}
	}
	bad := map[string]Release{}
	r := validRelease(KindSkillCall)
	r.GrantID = ""
	bad["skill-call with empty grant_id"] = r
	r = validRelease(KindSkillCall)
	r.StemID = ""
	bad["skill-call with empty stem_id"] = r
	r = validRelease(KindRecord)
	r.AmountNRN = "5"
	bad["record with an amount"] = r
	r = validRelease(KindGoldAdmission)
	r.GrantID = "grant-1"
	bad["gold-admission with a grant_id"] = r
	r = validRelease(KindGoldAdmission)
	r.StemID = ""
	bad["gold-admission with empty stem_id"] = r
	r = validRelease(KindPublisherEarning)
	r.GrantID = "grant-1"
	bad["publisher-earning with a grant_id"] = r
	r = validRelease(KindChildKey)
	r.RefID = ""
	bad["child-key without ref_id"] = r
	r = validRelease(KindChildKey)
	r.Kind = "future-kind"
	bad["unknown kind"] = r
	before := s.Len()
	for name, br := range bad {
		if _, err := s.Append(br); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: want ErrInvalid, got %v", name, err)
		}
	}
	if s.Len() != before {
		t.Fatalf("a refused release was stored")
	}

	// Correctly signed lines that break the contract or the version rule.
	base := Entry{SchemaVersion: SchemaVersion, Seq: 1, CortexSeq: 1, CortexID: "cortex-k",
		GrantID: "grant-1", StemID: "stem-1", Kind: KindSkillCall, ResourceID: "res-1",
		RefID: "ref-1", AmountNRN: "1", TimeUnix: 1_800_000_100}
	forged := map[string]func(*Entry){
		"skill-call with empty grant_id": func(e *Entry) { e.GrantID = "" },
		"unknown kind":                   func(e *Entry) { e.Kind = "future-kind" },
		"schema version 1":               func(e *Entry) { e.SchemaVersion = 1 },
		"schema version 0":               func(e *Entry) { e.SchemaVersion = 0 },
	}
	for name, edit := range forged {
		e := base
		edit(&e)
		e = signLine(t, e, e.Seq)
		err := VerifyEntry(e, testChainID, s.opts.SignerAddress)
		if !errors.Is(err, ErrVerify) || errors.Is(err, ErrUnsupported) {
			t.Errorf("signed line, %s: want ErrVerify, got %v", name, err)
		}
	}
	newer := base
	newer.SchemaVersion = SchemaVersion + 1
	newer = signLine(t, newer, newer.Seq)
	err := VerifyEntry(newer, testChainID, s.opts.SignerAddress)
	if !errors.Is(err, ErrUnsupported) || errors.Is(err, ErrVerify) {
		t.Errorf("newer schema version: want ErrUnsupported (not ErrVerify), got %v", err)
	}
	if err := VerifyEntry(signLine(t, base, base.Seq), testChainID, s.opts.SignerAddress); err != nil {
		t.Fatalf("the unedited forged base must verify: %v", err)
	}
}

// TestNonceBindsSequence: a line whose envelope nonce names another sequence does
// not verify, even though its payload is signed correctly.
func TestNonceBindsSequence(t *testing.T) {
	s := openStore(t, "")
	e, err := s.Append(release("cortex-a", 1))
	if err != nil {
		t.Fatal(err)
	}
	moved := signLine(t, e, e.Seq+4)
	err = VerifyEntry(moved, testChainID, s.opts.SignerAddress)
	if !errors.Is(err, ErrVerify) || !strings.Contains(err.Error(), "nonce does not match") {
		t.Fatalf("nonce of another sequence: want the nonce error, got %v", err)
	}
}

// TestChainRefusesSignedLineWithWrongLink: a correctly signed line whose sequence
// fits but whose PrevHash (or CortexPrevHash) names another line breaks the chain.
func TestChainRefusesSignedLineWithWrongLink(t *testing.T) {
	s := openStore(t, "")
	first, err := s.Append(release("cortex-a", 0))
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.Append(release("cortex-a", 1))
	if err != nil {
		t.Fatal(err)
	}
	signer := s.opts.SignerAddress
	if err := VerifyChain([]Entry{first, second}, testChainID, signer); err != nil {
		t.Fatalf("untouched chain: %v", err)
	}
	badGlobal := second
	badGlobal.PrevHash = strings.Repeat("ab", 32)
	badGlobal = signLine(t, badGlobal, badGlobal.Seq)
	err = VerifyChain([]Entry{first, badGlobal}, testChainID, signer)
	if !errors.Is(err, ErrVerify) || !strings.Contains(err.Error(), "does not link to line") {
		t.Errorf("relinked global hash: want the link error, got %v", err)
	}
	badCortex := second
	badCortex.CortexPrevHash = strings.Repeat("cd", 32)
	badCortex = signLine(t, badCortex, badCortex.Seq)
	if err := VerifyChain([]Entry{first, badCortex}, testChainID, signer); !errors.Is(err, ErrVerify) {
		t.Errorf("relinked cortex hash (whole feed): want ErrVerify, got %v", err)
	}
	if err := VerifyCortexChain([]Entry{first, badCortex}, "cortex-a", testChainID, signer); !errors.Is(err, ErrVerify) {
		t.Errorf("relinked cortex hash (one Cortex): want ErrVerify, got %v", err)
	}
}

// TestExportDetectsDroppedAndReorderedLines: one Cortex's export, with another
// Cortex's lines interleaved in the feed, refuses a dropped middle line (the global
// sequence still rises, so only the Cortex chain can see it), a dropped first line,
// a reordered pair and a duplicated line.
func TestExportDetectsDroppedAndReorderedLines(t *testing.T) {
	s := openStore(t, "")
	for i := 0; i < 4; i++ {
		if _, err := s.Append(release("cortex-a", i)); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Append(release("cortex-b", i)); err != nil {
			t.Fatal(err)
		}
	}
	signer := s.opts.SignerAddress
	x, err := s.ExportJSON("cortex-a")
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyExport(x, testChainID, signer); err != nil {
		t.Fatalf("untouched export: %v", err)
	}
	with := func(entries []Entry) Export {
		y := x
		y.Entries = entries
		y.Count = len(entries)
		y.FirstCortexSeq = entries[0].CortexSeq
		y.LastCortexSeq = entries[len(entries)-1].CortexSeq
		return y
	}
	e := x.Entries
	cases := map[string]Export{
		"dropped middle line": with([]Entry{e[0], e[1], e[3]}),
		"dropped first line":  with([]Entry{e[1], e[2], e[3]}),
		"reordered lines":     with([]Entry{e[0], e[2], e[1], e[3]}),
		"duplicated line":     with([]Entry{e[0], e[1], e[1], e[2], e[3]}),
	}
	for name, y := range cases {
		if err := VerifyExport(y, testChainID, signer); !errors.Is(err, ErrVerify) {
			t.Errorf("%s: want ErrVerify, got %v", name, err)
		}
	}
	if err := VerifyCortexChain([]Entry{e[0], e[1], e[3]}, "cortex-a", testChainID, signer); !errors.Is(err, ErrVerify) {
		t.Errorf("dropped middle line (cortex chain): want ErrVerify, got %v", err)
	}
	newer := x
	newer.SchemaVersion = SchemaVersion + 1
	if err := VerifyExport(newer, testChainID, signer); !errors.Is(err, ErrUnsupported) {
		t.Errorf("newer export version: want ErrUnsupported, got %v", err)
	}
	empty, err := s.ExportJSON("cortex-none")
	if err != nil || VerifyExport(empty, testChainID, signer) != nil || empty.Count != 0 {
		t.Fatalf("empty export: %+v, %v", empty, err)
	}
}

// TestPagesJoinByCortexSeq: every page of one Cortex verifies on its own, and the
// pages join with no gap in cortex_seq.
func TestPagesJoinByCortexSeq(t *testing.T) {
	s := openStore(t, "")
	for i := 0; i < 7; i++ {
		if _, err := s.Append(release("cortex-a", i)); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Append(release("cortex-b", i)); err != nil {
			t.Fatal(err)
		}
	}
	var lastCortexSeq uint64
	cursor := uint64(0)
	for pages := 0; ; pages++ {
		if pages > 10 {
			t.Fatal("paging did not end")
		}
		page, err := s.List("cortex-a", cursor, 3)
		if err != nil {
			t.Fatal(err)
		}
		if err := VerifyCortexChain(page.Entries, "cortex-a", testChainID, s.opts.SignerAddress); err != nil {
			t.Fatalf("page %d: %v", pages, err)
		}
		if len(page.Entries) > 0 && page.Entries[0].CortexSeq != lastCortexSeq+1 {
			t.Fatalf("page %d starts at cortex line %d after %d", pages, page.Entries[0].CortexSeq, lastCortexSeq)
		}
		if n := len(page.Entries); n > 0 {
			lastCortexSeq = page.Entries[n-1].CortexSeq
		}
		if page.NextCursor == 0 {
			break
		}
		cursor = page.NextCursor
	}
	if lastCortexSeq != 7 {
		t.Fatalf("paged up to cortex line %d, want 7", lastCortexSeq)
	}
}

// TestCSVExportVerifiesOffline: a CSV export read back with EntriesFromCSV is the
// same lines as the JSON export and verifies; an edited cell does not.
func TestCSVExportVerifiesOffline(t *testing.T) {
	s := openStore(t, "")
	for i := 0; i < 3; i++ {
		r := release("cortex-a", i)
		r.ConnectionID = "conn-1"
		if _, err := s.Append(r); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Append(release("cortex-b", i)); err != nil {
			t.Fatal(err)
		}
	}
	signer := s.opts.SignerAddress
	data, err := s.ExportCSV("cortex-a")
	if err != nil {
		t.Fatal(err)
	}
	lines, err := EntriesFromCSV(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	x, err := s.ExportJSON("cortex-a")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(lines, x.Entries) {
		t.Fatalf("CSV lines differ from the JSON export")
	}
	if err := VerifyCSVExport(bytes.NewReader(data), "cortex-a", testChainID, signer); err != nil {
		t.Fatalf("CSV export must verify offline: %v", err)
	}
	// Whole-CSV check: rows cut from the head, or a row from the middle, are refused.
	rows := bytes.SplitAfter(data, []byte("\n"))
	if len(rows) != 5 || len(rows[4]) != 0 {
		t.Fatalf("test setup: want header + 3 rows, got %d parts", len(rows))
	}
	join := func(parts ...[]byte) []byte { return bytes.Join(parts, nil) }
	for _, tc := range []struct {
		name string
		csv  []byte
	}{
		{"csv first row dropped", join(rows[0], rows[2], rows[3])},
		{"csv first two rows dropped", join(rows[0], rows[3])},
		{"csv middle row dropped", join(rows[0], rows[1], rows[3])},
		{"csv rows reordered", join(rows[0], rows[2], rows[1], rows[3])},
	} {
		if err := VerifyCSVExport(bytes.NewReader(tc.csv), "cortex-a", testChainID, signer); !errors.Is(err, ErrVerify) {
			t.Errorf("%s: want ErrVerify, got %v", tc.name, err)
		}
	}
	if err := VerifyCSVExport(bytes.NewReader(data), "cortex-b", testChainID, signer); !errors.Is(err, ErrVerify) {
		t.Errorf("csv of another Cortex: want ErrVerify, got %v", err)
	}
	if err := VerifyCSVExport(bytes.NewReader(rows[0]), "cortex-a", testChainID, signer); err != nil {
		t.Errorf("csv with no rows must verify (empty export): %v", err)
	}
	edited := bytes.Replace(data, []byte(",11,"), []byte(",99,"), 1)
	if bytes.Equal(edited, data) {
		t.Fatal("test setup: amount cell not found")
	}
	got, err := EntriesFromCSV(bytes.NewReader(edited))
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyCortexChain(got, "cortex-a", testChainID, signer); !errors.Is(err, ErrVerify) {
		t.Errorf("edited CSV cell: want ErrVerify, got %v", err)
	}
	if err := VerifyCSVExport(bytes.NewReader(edited), "cortex-a", testChainID, signer); !errors.Is(err, ErrVerify) {
		t.Errorf("edited CSV cell (whole-CSV check): want ErrVerify, got %v", err)
	}
	if _, err := EntriesFromCSV(strings.NewReader("seq,cortex_id\n1,cortex-a\n")); !errors.Is(err, ErrInvalid) {
		t.Errorf("foreign header: want ErrInvalid, got %v", err)
	}
}

// TestAppendRefusesDuplicateRefAndFindRef: one (cortex, kind, ref) is one line; a
// retry finds it instead of appending again. The same ref under another kind or
// another Cortex is a different release.
func TestAppendRefusesDuplicateRefAndFindRef(t *testing.T) {
	s := openStore(t, "")
	first, err := s.Append(release("cortex-a", 1))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Append(release("cortex-a", 1)); !errors.Is(err, ErrDuplicateRef) {
		t.Fatalf("retried release: want ErrDuplicateRef, got %v", err)
	}
	if s.Len() != 1 {
		t.Fatalf("a retried release was stored twice")
	}
	got, ok := s.FindRef("cortex-a", KindSkillCall, "req-1")
	if !ok || !reflect.DeepEqual(got, first) {
		t.Fatalf("FindRef: %v %+v", ok, got)
	}
	if _, ok := s.FindRef("cortex-a", KindSkillCall, "req-9"); ok {
		t.Fatal("FindRef found a release that was never made")
	}
	other := release("cortex-a", 1)
	other.Kind, other.AmountNRN = KindRecord, ""
	if _, err := s.Append(other); err != nil {
		t.Fatalf("same ref, other kind: %v", err)
	}
	if _, err := s.Append(release("cortex-b", 1)); err != nil {
		t.Fatalf("same ref, other Cortex: %v", err)
	}
}

// TestReadPathNeverSigns: list, both exports and every served read leave the
// signer untouched; only Append signs.
func TestReadPathNeverSigns(t *testing.T) {
	key := testKey(0x11)
	calls := 0
	counting := func(env knirvsigning.MessageEnvelope) (knirvsigning.SignedMessage, error) {
		calls++
		return KeySigner(key)(env)
	}
	s, err := Open(Options{ChainID: testChainID, SignerAddress: addressOf(t, key), Signer: counting, Now: clock()})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if _, err := s.Append(release("cortex-a", i)); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 3 {
		t.Fatalf("3 appends made %d signatures", calls)
	}
	if _, err := s.List("cortex-a", 0, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ExportJSON("cortex-a"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ExportCSV("cortex-a"); err != nil {
		t.Fatal(err)
	}
	allow := func(*http.Request, string) error { return nil }
	h := Handler(s, allow)
	for _, target := range []string{
		RoutePath + "?cortex_id=cortex-a",
		ExportRoutePath + "?cortex_id=cortex-a&format=json",
		ExportRoutePath + "?cortex_id=cortex-a&format=csv",
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d", target, rec.Code)
		}
	}
	if calls != 3 {
		t.Fatalf("reads signed: %d signatures after 3 appends", calls)
	}
	readOnly, err := Open(Options{ChainID: testChainID, SignerAddress: addressOf(t, key)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := readOnly.ExportJSON("cortex-a"); err != nil {
		t.Fatalf("a read-only store must export: %v", err)
	}
}

// TestConcurrentWritersAndReaders gives -race something to see: writers append
// distinct refs to two Cortexes while readers List, export, FindRef and Len. At
// the end the whole feed verifies, every ref is there once, and both Cortex
// exports verify from line 1.
func TestConcurrentWritersAndReaders(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "feed.jsonl"))
	const writers, perWriter, readers = 4, 15, 4
	var wg sync.WaitGroup
	errs := make(chan error, writers*perWriter+readers)
	stop := make(chan struct{})
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < perWriter; i++ {
				r := release([]string{"cortex-a", "cortex-b"}[w%2], i)
				r.RefID = fmt.Sprintf("w%d-req-%d", w, i)
				if _, err := s.Append(r); err != nil {
					errs <- fmt.Errorf("writer %d append %d: %v", w, i, err)
					return
				}
			}
		}(w)
	}
	var rg sync.WaitGroup
	for g := 0; g < readers; g++ {
		rg.Add(1)
		go func(g int) {
			defer rg.Done()
			cortex := []string{"cortex-a", "cortex-b"}[g%2]
			for {
				select {
				case <-stop:
					return
				default:
				}
				page, err := s.List(cortex, 0, MaxPageSize)
				if err == nil {
					err = VerifyCortexChain(page.Entries, cortex, testChainID, s.opts.SignerAddress)
				}
				if err == nil {
					var x Export
					if x, err = s.ExportJSON(cortex); err == nil {
						err = VerifyExport(x, testChainID, s.opts.SignerAddress)
					}
				}
				if err == nil {
					var data []byte
					if data, err = s.ExportCSV(cortex); err == nil {
						err = VerifyCSVExport(bytes.NewReader(data), cortex, testChainID, s.opts.SignerAddress)
					}
				}
				if err != nil {
					errs <- fmt.Errorf("reader %d: %v", g, err)
					return
				}
				s.FindRef(cortex, KindSkillCall, "w0-req-0")
				_ = s.Len()
			}
		}(g)
	}
	wg.Wait()
	close(stop)
	rg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	if got := s.Len(); got != writers*perWriter {
		t.Fatalf("concurrent appends: feed has %d lines, want %d", got, writers*perWriter)
	}
	all := []Entry{}
	for after := uint64(0); ; {
		a, err := s.List("cortex-a", after, MaxPageSize)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, a.Entries...)
		if a.NextCursor == 0 {
			break
		}
		after = a.NextCursor
	}
	if len(all) != writers/2*perWriter {
		t.Errorf("cortex-a has %d lines, want %d", len(all), writers/2*perWriter)
	}
	for w := 0; w < writers; w++ {
		for i := 0; i < perWriter; i++ {
			cortex := []string{"cortex-a", "cortex-b"}[w%2]
			if _, ok := s.FindRef(cortex, KindSkillCall, fmt.Sprintf("w%d-req-%d", w, i)); !ok {
				t.Errorf("ref w%d-req-%d missing after concurrent appends", w, i)
			}
		}
	}
	s.mu.RLock()
	entries := append([]Entry(nil), s.entries...)
	s.mu.RUnlock()
	if err := VerifyChain(entries, testChainID, s.opts.SignerAddress); err != nil {
		t.Errorf("whole feed after concurrent appends: %v", err)
	}
	re := openStore(t, s.opts.Path)
	if re.Len() != writers*perWriter {
		t.Errorf("reopened feed has %d lines, want %d", re.Len(), writers*perWriter)
	}
}

// TestGoldAdmissionNamesStem pins owner OQ-14 A: a gold-admission line names the
// Stem that learned the episode. Both directions, at append and at verify: a
// release with a stem_id is stored and verifies; one without is refused and
// stores nothing; a correctly signed line without a stem_id does not verify.
func TestGoldAdmissionNamesStem(t *testing.T) {
	s := openStore(t, "")
	named := Release{CortexID: "cortex-g", StemID: "stem-g", Kind: KindGoldAdmission,
		ResourceID: "episode-g", RefID: "episode-g"}
	e, err := s.Append(named)
	if err != nil {
		t.Fatalf("OQ-14: gold-admission with a stem_id refused: %v", err)
	}
	if e.StemID != "stem-g" {
		t.Fatalf("OQ-14: stored stem_id = %q, want %q", e.StemID, "stem-g")
	}
	if err := VerifyEntry(e, testChainID, s.opts.SignerAddress); err != nil {
		t.Fatalf("OQ-14: gold-admission line with a stem_id does not verify: %v", err)
	}

	before := s.Len()
	unnamed := named
	unnamed.StemID, unnamed.RefID = "", "episode-h"
	if _, err := s.Append(unnamed); !errors.Is(err, ErrInvalid) {
		t.Fatalf("OQ-14: gold-admission without a stem_id: want ErrInvalid, got %v", err)
	}
	if s.Len() != before {
		t.Fatalf("OQ-14: a gold-admission without a stem_id was stored")
	}

	// Correctly signed lines: the same line verifies with its stem_id and does not
	// verify without it (the kind contract is applied again at verify time).
	line := Entry{SchemaVersion: SchemaVersion, Seq: 1, CortexSeq: 1, CortexID: "cortex-g",
		StemID: "stem-g", Kind: KindGoldAdmission, ResourceID: "episode-g", RefID: "episode-g",
		TimeUnix: 1_800_000_100}
	if err := VerifyEntry(signLine(t, line, line.Seq), testChainID, s.opts.SignerAddress); err != nil {
		t.Fatalf("OQ-14: signed gold-admission line with a stem_id does not verify: %v", err)
	}
	line.StemID = ""
	err = VerifyEntry(signLine(t, line, line.Seq), testChainID, s.opts.SignerAddress)
	if !errors.Is(err, ErrVerify) || !strings.Contains(err.Error(), "stem_id") {
		t.Fatalf("OQ-14: signed gold-admission line without a stem_id: want ErrVerify naming stem_id, got %v", err)
	}
}
