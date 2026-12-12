package releasefeed

import (
	"bytes"
	"encoding/base64"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
)

const testChainID = "knirv-test-1"

func testKey(b byte) []byte { return bytes.Repeat([]byte{b}, 32) }

// addressOf returns the SDK address of a private key by signing a probe envelope.
func addressOf(t *testing.T, key []byte) string {
	t.Helper()
	signed, err := knirvsigning.SignMessage(key, knirvsigning.MessageEnvelope{
		SchemaVersion: knirvsigning.MessageSchemaVersion, Domain: SigningDomain, Purpose: "test-probe",
		ChainID: testChainID, Nonce: "probe", IssuedAtUnix: 1_800_000_000, ExpiresAtUnix: 1_800_000_060,
	})
	if err != nil {
		t.Fatalf("probe sign: %v", err)
	}
	return signed.Address
}

// clock is a fixed 2027 start that moves one second per call. It is far from the
// wall clock on purpose: lines must verify at their issue time, not at "now".
func clock() func() time.Time {
	now := time.Unix(1_800_000_000, 0)
	return func() time.Time {
		now = now.Add(time.Second)
		return now
	}
}

func openStore(t *testing.T, path string) *Store {
	t.Helper()
	key := testKey(0x11)
	s, err := Open(Options{
		Path: path, ChainID: testChainID, SignerAddress: addressOf(t, key),
		Signer: KeySigner(key), Now: clock(),
	})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func release(cortex string, i int) Release {
	return Release{
		CortexID: cortex, GrantID: "grant-1", StemID: "stem-ci", Kind: KindSkillCall,
		ResourceID: fmt.Sprintf("skill/canon-%d", i), RefID: fmt.Sprintf("req-%d", i),
		AmountNRN: fmt.Sprint(10 + i),
	}
}

// brokerCall is a line of the Broker's own call log in the test run.
type brokerCall struct {
	CortexID, GrantID, StemID, ResourceID, AmountNRN string
	Kind                                             Kind
}

// TestFeedMatchesBrokerCallLog: every Broker call is one feed line with the same
// fields, in the same order, and nothing else is in the feed.
func TestFeedMatchesBrokerCallLog(t *testing.T) {
	s := openStore(t, "")
	var log []brokerCall
	for i := 0; i < 7; i++ {
		r := release("cortex-a", i)
		if i%3 == 0 {
			r.Kind, r.AmountNRN = KindRecord, ""
		}
		if _, err := s.Append(r); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
		log = append(log, brokerCall{r.CortexID, r.GrantID, r.StemID, r.ResourceID, r.AmountNRN, r.Kind})
	}
	page, err := s.List("cortex-a", 0, MaxPageSize)
	if err != nil {
		t.Fatal(err)
	}
	var got []brokerCall
	for _, e := range page.Entries {
		got = append(got, brokerCall{e.CortexID, e.GrantID, e.StemID, e.ResourceID, e.AmountNRN, e.Kind})
	}
	if !reflect.DeepEqual(got, log) {
		t.Fatalf("feed does not match the call log\nfeed: %+v\nlog:  %+v", got, log)
	}
	if err := VerifyChain(page.Entries, testChainID, s.opts.SignerAddress); err != nil {
		t.Fatalf("chain: %v", err)
	}
}

// TestEditedEntryFailsSignatureCheck edits each field of a stored line in turn.
func TestEditedEntryFailsSignatureCheck(t *testing.T) {
	s := openStore(t, "")
	e, err := s.Append(release("cortex-a", 1))
	if err != nil {
		t.Fatal(err)
	}
	signer := s.opts.SignerAddress
	if err := VerifyEntry(e, testChainID, signer); err != nil {
		t.Fatalf("untouched line must verify: %v", err)
	}
	edits := map[string]func(*Entry){
		"grant":    func(e *Entry) { e.GrantID = "grant-2" },
		"stem":     func(e *Entry) { e.StemID = "stem-other" },
		"cortex":   func(e *Entry) { e.CortexID = "cortex-b" },
		"resource": func(e *Entry) { e.ResourceID = "skill/other" },
		"amount":   func(e *Entry) { e.AmountNRN = "999" },
		"kind":     func(e *Entry) { e.Kind = KindChildKey },
		"time":     func(e *Entry) { e.TimeUnix++ },
		"seq":      func(e *Entry) { e.Seq = 9 },
		"prev":     func(e *Entry) { e.PrevHash = "00" },
		"cseq":     func(e *Entry) { e.CortexSeq = 7 },
		"cprev":    func(e *Entry) { e.CortexPrevHash = "00" },
		"conn":     func(e *Entry) { e.ConnectionID = "conn-x" },
		"ref":      func(e *Entry) { e.RefID = "req-other" },
		"sig": func(e *Entry) {
			sig := append([]byte(nil), e.Signed.Signature...)
			sig[5] ^= 0x01
			e.Signed.Signature = sig
		},
	}
	for name, edit := range edits {
		edited := e
		edit(&edited)
		if err := VerifyEntry(edited, testChainID, signer); !errors.Is(err, ErrVerify) {
			t.Errorf("edited %s: want ErrVerify, got %v", name, err)
		}
	}
	if err := VerifyEntry(e, "other-chain", signer); !errors.Is(err, ErrVerify) {
		t.Errorf("wrong chain ID: want ErrVerify, got %v", err)
	}
}

// TestLineFromAnotherKeyIsRefused: a correctly signed line from a key that is not
// the pinned feed signer does not verify, and such a signer cannot append.
func TestLineFromAnotherKeyIsRefused(t *testing.T) {
	good := openStore(t, "")
	e, err := good.Append(release("cortex-a", 1))
	if err != nil {
		t.Fatal(err)
	}
	other := addressOf(t, testKey(0x22))
	if err := VerifyEntry(e, testChainID, other); !errors.Is(err, ErrVerify) {
		t.Fatalf("want ErrVerify for another pinned signer, got %v", err)
	}
	rogue, err := Open(Options{
		ChainID: testChainID, SignerAddress: good.opts.SignerAddress,
		Signer: KeySigner(testKey(0x22)), Now: clock(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rogue.Append(release("cortex-a", 1)); !errors.Is(err, ErrVerify) {
		t.Fatalf("append with the wrong key: want ErrVerify, got %v", err)
	}
	if rogue.Len() != 0 {
		t.Fatalf("refused line was stored")
	}
}

// TestChainDetectsRemovedAndReorderedLines.
func TestChainDetectsRemovedAndReorderedLines(t *testing.T) {
	s := openStore(t, "")
	var all []Entry
	for i := 0; i < 4; i++ {
		e, err := s.Append(release("cortex-a", i))
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, e)
	}
	signer := s.opts.SignerAddress
	if err := VerifyChain(all, testChainID, signer); err != nil {
		t.Fatalf("whole chain: %v", err)
	}
	removed := []Entry{all[0], all[2], all[3]}
	if err := VerifyChain(removed, testChainID, signer); !errors.Is(err, ErrVerify) {
		t.Errorf("removed line: want ErrVerify, got %v", err)
	}
	swapped := []Entry{all[0], all[2], all[1], all[3]}
	if err := VerifyChain(swapped, testChainID, signer); !errors.Is(err, ErrVerify) {
		t.Errorf("reordered lines: want ErrVerify, got %v", err)
	}
}

// TestPaginationIsStableAndCursorConsistent pages one Cortex's feed while another
// Cortex's lines are interleaved and while new lines arrive.
func TestPaginationIsStableAndCursorConsistent(t *testing.T) {
	s := openStore(t, "")
	for i := 0; i < 10; i++ {
		if _, err := s.Append(release("cortex-a", i)); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Append(release("cortex-b", i)); err != nil {
			t.Fatal(err)
		}
	}
	first, err := s.List("cortex-a", 0, 4)
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Entries) != 4 || first.NextCursor != first.Entries[3].Seq {
		t.Fatalf("first page: %d lines, cursor %d", len(first.Entries), first.NextCursor)
	}
	// New lines arrive between page reads.
	for i := 10; i < 13; i++ {
		if _, err := s.Append(release("cortex-a", i)); err != nil {
			t.Fatal(err)
		}
	}
	again, err := s.List("cortex-a", 0, 4)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(first, again) {
		t.Fatalf("the same cursor returned a different page after appends")
	}
	var seqs []uint64
	cursor := uint64(0)
	for pages := 0; ; pages++ {
		if pages > 10 {
			t.Fatal("paging did not end")
		}
		page, err := s.List("cortex-a", cursor, 4)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range page.Entries {
			if e.CortexID != "cortex-a" {
				t.Fatalf("line %d of another Cortex in the page", e.Seq)
			}
			if n := len(seqs); n > 0 && e.Seq <= seqs[n-1] {
				t.Fatalf("line %d repeated or out of order", e.Seq)
			}
			seqs = append(seqs, e.Seq)
		}
		if page.NextCursor == 0 {
			break
		}
		cursor = page.NextCursor
	}
	if len(seqs) != 13 {
		t.Fatalf("paged %d lines, want 13", len(seqs))
	}
	past, err := s.List("cortex-a", 1_000_000, 4)
	if err != nil || len(past.Entries) != 0 || past.NextCursor != 0 {
		t.Fatalf("cursor past the end: %+v, %v", past, err)
	}
	if page, _ := s.List("cortex-a", 0, MaxPageSize+50); len(page.Entries) != 13 {
		t.Fatalf("limit above the maximum: %d lines", len(page.Entries))
	}
}

// TestExportCSVAndJSONCarryTheSameSignatures.
func TestExportCSVAndJSONCarryTheSameSignatures(t *testing.T) {
	s := openStore(t, "")
	for i := 0; i < 5; i++ {
		if _, err := s.Append(release("cortex-a", i)); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Append(release("cortex-b", i)); err != nil {
			t.Fatal(err)
		}
	}
	signer := s.opts.SignerAddress
	export, err := s.ExportJSON("cortex-a")
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyExport(export, testChainID, signer); err != nil {
		t.Fatalf("export must verify: %v", err)
	}
	if export.Count != 5 || len(export.Entries) != 5 || export.FirstCortexSeq != 1 || export.LastCortexSeq != 5 {
		t.Fatalf("export holds %d lines, says %d (%d-%d)", len(export.Entries), export.Count, export.FirstCortexSeq, export.LastCortexSeq)
	}
	// The export survives a JSON round trip.
	raw, err := json.Marshal(export)
	if err != nil {
		t.Fatal(err)
	}
	var decoded Export
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if err := VerifyExport(decoded, testChainID, signer); err != nil {
		t.Fatalf("decoded export must verify: %v", err)
	}

	data, err := s.ExportCSV("cortex-a")
	if err != nil {
		t.Fatal(err)
	}
	rows, err := csv.NewReader(bytes.NewReader(data)).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 6 || !reflect.DeepEqual(rows[0], csvHeader) {
		t.Fatalf("csv has %d rows, header %v", len(rows), rows[0])
	}
	col := map[string]int{}
	for i, name := range csvHeader {
		col[name] = i
	}
	for i, e := range export.Entries {
		row := rows[i+1]
		if row[col["seq"]] != fmt.Sprint(e.Seq) || row[col["grant_id"]] != e.GrantID ||
			row[col["stem_id"]] != e.StemID || row[col["resource_id"]] != e.ResourceID ||
			row[col["amount_nrn"]] != e.AmountNRN || row[col["time_unix"]] != fmt.Sprint(e.TimeUnix) {
			t.Fatalf("csv row %d does not match the JSON line: %v", i, row)
		}
		if row[col["signature_base64"]] != base64.StdEncoding.EncodeToString(e.Signed.Signature) ||
			row[col["envelope_base64"]] != base64.StdEncoding.EncodeToString(e.Signed.Envelope) {
			t.Fatalf("csv row %d carries a different signature than the JSON line", i)
		}
	}

	// A tampered export fails.
	dropped := export
	dropped.Entries = export.Entries[:4]
	if err := VerifyExport(dropped, testChainID, signer); !errors.Is(err, ErrVerify) {
		t.Errorf("dropped line: want ErrVerify, got %v", err)
	}
	edited := export
	edited.Entries = append([]Entry(nil), export.Entries...)
	edited.Entries[2].AmountNRN = "1"
	if err := VerifyExport(edited, testChainID, signer); !errors.Is(err, ErrVerify) {
		t.Errorf("edited line: want ErrVerify, got %v", err)
	}
	recount := export
	recount.Count = 4
	if err := VerifyExport(recount, testChainID, signer); !errors.Is(err, ErrVerify) {
		t.Errorf("edited count: want ErrVerify, got %v", err)
	}
	relast := export
	relast.LastCortexSeq = 9
	if err := VerifyExport(relast, testChainID, signer); !errors.Is(err, ErrVerify) {
		t.Errorf("edited range: want ErrVerify, got %v", err)
	}
	foreign, err := s.ExportJSON("cortex-b")
	if err != nil {
		t.Fatal(err)
	}
	mixed := export
	mixed.Entries = foreign.Entries
	if err := VerifyExport(mixed, testChainID, signer); !errors.Is(err, ErrVerify) {
		t.Errorf("lines of another Cortex: want ErrVerify, got %v", err)
	}
}

// TestFeedFileSurvivesReopenAndRefusesDamage.
func TestFeedFileSurvivesReopenAndRefusesDamage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "release-feed.jsonl")
	s := openStore(t, path)
	for i := 0; i < 3; i++ {
		if _, err := s.Append(release("cortex-a", i)); err != nil {
			t.Fatal(err)
		}
	}
	before, _ := s.List("cortex-a", 0, 0)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Append(release("cortex-a", 9)); err == nil {
		t.Fatal("append after close must fail")
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("feed file mode: %v, %v", info, err)
	}

	reopened := openStore(t, path)
	after, _ := reopened.List("cortex-a", 0, 0)
	if !reflect.DeepEqual(before, after) {
		t.Fatal("feed changed across a reopen")
	}
	e, err := reopened.Append(release("cortex-a", 3))
	if err != nil {
		t.Fatal(err)
	}
	if e.Seq != 4 || e.PrevHash != EntryHash(after.Entries[2]) {
		t.Fatalf("line after reopen: seq %d, prev %q", e.Seq, e.PrevHash)
	}
	_ = reopened.Close()

	good, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	key := testKey(0x11)
	open := func(data []byte) error {
		p := filepath.Join(t.TempDir(), "feed.jsonl")
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
		st, err := Open(Options{Path: p, ChainID: testChainID, SignerAddress: addressOf(t, key), Signer: KeySigner(key)})
		if err == nil {
			_ = st.Close()
		}
		return err
	}
	if err := open(good); err != nil {
		t.Fatalf("an untouched copy must open: %v", err)
	}
	lines := bytes.SplitAfter(good, []byte("\n"))
	cases := map[string][]byte{
		"cut short":    good[:len(good)-10],
		"line removed": bytes.Join([][]byte{lines[0], lines[2], lines[3]}, nil),
		"first gone":   bytes.Join(lines[1:], nil),
		"field edited": bytes.Replace(good, []byte(`"grant_id":"grant-1"`), []byte(`"grant_id":"grant-9"`), 1),
	}
	for name, data := range cases {
		if err := open(data); !errors.Is(err, ErrVerify) {
			t.Errorf("%s: want ErrVerify, got %v", name, err)
		}
	}
}

func TestAppendRefusesBadInputAndReadOnlyStore(t *testing.T) {
	s := openStore(t, "")
	bad := []Release{
		{},
		{CortexID: "c", GrantID: "g", StemID: "s", Kind: "other", ResourceID: "r", RefID: "q"},
		{CortexID: "c", GrantID: "g", StemID: "s", Kind: KindRecord, ResourceID: "=cmd()", RefID: "q"},
		{CortexID: "c", GrantID: "g", StemID: "s", Kind: KindRecord, ResourceID: "a b", RefID: "q"},
		{CortexID: "c", GrantID: "g", StemID: "s", Kind: KindRecord, ResourceID: "r"},
		{CortexID: "c", GrantID: "g", StemID: "s", Kind: KindRecord, ResourceID: "r", RefID: "q", ConnectionID: " x"},
		{CortexID: "c", GrantID: "g", StemID: "s", Kind: KindSkillCall, ResourceID: "r", RefID: "q", AmountNRN: "-1"},
		{CortexID: "c", GrantID: "g", StemID: "s", Kind: KindSkillCall, ResourceID: "r", RefID: "q", AmountNRN: "007"},
		{CortexID: "c", GrantID: "g", StemID: "s", Kind: KindSkillCall, ResourceID: "r", RefID: "q", AmountNRN: "1.5"},
	}
	for i, r := range bad {
		if _, err := s.Append(r); !errors.Is(err, ErrInvalid) {
			t.Errorf("bad release %d: want ErrInvalid, got %v", i, err)
		}
	}
	if s.Len() != 0 {
		t.Fatalf("a refused release was stored")
	}
	readOnly, err := Open(Options{ChainID: testChainID, SignerAddress: s.opts.SignerAddress})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := readOnly.Append(release("cortex-a", 1)); err == nil {
		t.Fatal("append without a signer must fail")
	}
	if _, err := Open(Options{ChainID: testChainID}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("open without a pinned signer: want ErrInvalid, got %v", err)
	}
}

func TestHandlerAuthorizesEveryRead(t *testing.T) {
	s := openStore(t, "")
	for i := 0; i < 3; i++ {
		if _, err := s.Append(release("cortex-a", i)); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Append(release("cortex-b", i)); err != nil {
			t.Fatal(err)
		}
	}
	onlyA := func(_ *http.Request, cortexID string) error {
		if cortexID != "cortex-a" {
			return errors.New("not the owner")
		}
		return nil
	}
	get := func(h http.Handler, method, target string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(method, target, nil))
		return rec
	}
	h := Handler(s, onlyA)

	rec := get(h, http.MethodGet, RoutePath+"?cortex_id=cortex-a&limit=2")
	var page Page
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &page) != nil {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}
	if len(page.Entries) != 2 || page.NextCursor != page.Entries[1].Seq {
		t.Fatalf("list page: %+v", page)
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("feed responses must not be cached")
	}

	// A Cortex with lines and a Cortex with none answer a refused caller alike.
	withLines := get(Handler(s, nil), http.MethodGet, RoutePath+"?cortex_id=cortex-a")
	without := get(Handler(s, nil), http.MethodGet, RoutePath+"?cortex_id=cortex-zzz")
	if withLines.Code != http.StatusNotFound || without.Code != http.StatusNotFound ||
		withLines.Body.String() != without.Body.String() {
		t.Fatalf("nil authorizer: %d %q vs %d %q", withLines.Code, withLines.Body, without.Code, without.Body)
	}
	refusedLines := get(h, http.MethodGet, RoutePath+"?cortex_id=cortex-b")
	refusedNone := get(h, http.MethodGet, RoutePath+"?cortex_id=cortex-none")
	if refusedLines.Code != http.StatusNotFound || refusedNone.Code != http.StatusNotFound ||
		refusedLines.Body.String() != refusedNone.Body.String() {
		t.Errorf("refused caller can tell a Cortex with lines (%d %q) from one without (%d %q)",
			refusedLines.Code, refusedLines.Body, refusedNone.Code, refusedNone.Body)
	}
	if rec := get(h, http.MethodGet, ExportRoutePath+"?cortex_id=cortex-b&format=csv"); rec.Code != http.StatusNotFound {
		t.Errorf("other Cortex export: %d", rec.Code)
	}
	if rec := get(h, http.MethodPost, RoutePath+"?cortex_id=cortex-a"); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST: %d", rec.Code)
	}
	if rec := get(h, http.MethodGet, RoutePath); rec.Code != http.StatusBadRequest {
		t.Errorf("missing cortex_id: %d", rec.Code)
	}
	if rec := get(h, http.MethodGet, RoutePath+"?cortex_id=cortex-a&after=x"); rec.Code != http.StatusBadRequest {
		t.Errorf("bad cursor: %d", rec.Code)
	}
	if rec := get(h, http.MethodGet, ExportRoutePath+"?cortex_id=cortex-a&format=xml"); rec.Code != http.StatusBadRequest {
		t.Errorf("bad format: %d", rec.Code)
	}

	rec = get(h, http.MethodGet, ExportRoutePath+"?cortex_id=cortex-a&format=json")
	var export Export
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &export) != nil {
		t.Fatalf("json export: %d %s", rec.Code, rec.Body)
	}
	if err := VerifyExport(export, testChainID, s.opts.SignerAddress); err != nil {
		t.Fatalf("served export must verify: %v", err)
	}
	rec = get(h, http.MethodGet, ExportRoutePath+"?cortex_id=cortex-a&format=csv")
	rows, err := csv.NewReader(rec.Body).ReadAll()
	if rec.Code != http.StatusOK || err != nil || len(rows) != 4 {
		t.Fatalf("csv export: %d, %d rows, %v", rec.Code, len(rows), err)
	}
}
