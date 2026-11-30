package evidence

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Tier is how far a source is trusted (plan §4.3, D3). Tiers are never merged:
// every span carries its tier into the verdict, and the gate reads it.
type Tier string

const (
	// TierReference is curated public corpus (Wikipedia, arXiv): shared by every tenant.
	TierReference Tier = "reference"
	// TierUser is a document an authorized user or admin submitted. Visible only to
	// its own tenant, so one tenant's private documents never become another's evidence.
	TierUser Tier = "user"
	// TierQuarantine is write-through from live web fetches. It is excluded from
	// search unless asked for and capped below the attested gate until witnessed.
	TierQuarantine Tier = "quarantine"
	// TierOntology is an organization's own ontology, loaded at onboarding. The tenant is
	// the organization. It is authoritative for that organization: its hits rank above
	// every other tier, and only the organization's current ontology version is visible
	// (see SetOntologyVersion), so a superseded fact is never cited.
	TierOntology Tier = "ontology"
)

func (t Tier) valid() bool {
	return t == TierReference || t == TierUser || t == TierQuarantine || t == TierOntology
}

// tenantScoped tiers are visible only to the tenant that wrote them.
func (t Tier) tenantScoped() bool { return t == TierUser || t == TierOntology }

// Limits that keep one submission from exhausting the host.
const (
	MaxDocBytes     = 8 << 20
	MaxSpansPerDoc  = 20000
	maxPostingsRead = 20000 // a key this common carries no information; skip its postings
	candidatePool   = 400   // spans fetched for filtering before the top-k cut
)

// Header is index.json: what every query must match to be meaningful.
type Header struct {
	KeyVersion   string `json:"key_version"`
	EmbedderID   string `json:"embedder_id"` // "" while the index is lexical-only
	ChunkWords   int    `json:"chunk_words"`
	ChunkOverlap int    `json:"chunk_overlap"`
	Created      string `json:"created"`
}

// Doc is one document to ingest.
type Doc struct {
	ID        string `json:"id,omitempty"`
	Title     string `json:"title,omitempty"`
	Text      string `json:"text"`
	URL       string `json:"url,omitempty"`
	License   string `json:"license,omitempty"`
	FetchedAt string `json:"fetched_at,omitempty"`
	Facts     []Fact `json:"facts,omitempty"`
	// Source and Revision identify a live-fetched page: where it came from and the exact
	// revision (Wikipedia revid, arXiv id+version) the text is, so a verdict can cite it
	// and a later recheck can tell whether it changed.
	Source   string `json:"source,omitempty"`
	Revision string `json:"revision,omitempty"`
}

// Fact is a structured (subject, property, value) triple, indexed under the exact
// K_sp key so a claim with the same subject and property finds it deterministically.
type Fact struct {
	Subject  string `json:"subject"`
	Property string `json:"property"`
	Value    string `json:"value"`
}

// Batch is a set of documents with one tier, tenant and provenance.
type Batch struct {
	Tier   Tier
	Tenant string // required for TierUser
	Docs   []Doc
}

// BatchResult describes what an ingest wrote.
type BatchResult struct {
	BatchID    string `json:"batch_id"`
	Segment    string `json:"segment"`
	Docs       int    `json:"docs"`
	Skipped    int    `json:"skipped_duplicates"`
	Spans      int    `json:"spans"`
	Root       string `json:"merkle_root"`
	IndexVer   string `json:"index_version"`
	Unreadable int    `json:"empty_docs"`
}

type segMeta struct {
	// Roots are the Merkle roots of every ingest batch the segment holds; a merged
	// segment lists all of its batches. The index version hashes them, so compaction
	// (which changes the segment layout, not the content) does not change it.
	Roots   []string     `json:"roots,omitempty"`
	BatchID string       `json:"batch_id"`
	Spans   int          `json:"spans"`
	Tiers   map[Tier]int `json:"tiers"`
	Root    string       `json:"merkle_root"`
	Created string       `json:"created"`
	// MergedFrom names every segment directory (seg-N) this merged segment replaced,
	// including the sources of its own sources. It is the only record that a merge
	// happened: Open drops a segment only when a loaded segment names it here.
	MergedFrom []string `json:"merged_from,omitempty"`
}

func (m segMeta) roots() []string {
	if len(m.Roots) > 0 {
		return m.Roots
	}
	if m.Root != "" {
		return []string{m.Root}
	}
	return nil
}

// Index is the opened evidence index.
type Index struct {
	dir   string
	store *Store

	mu     sync.RWMutex
	header Header
	segs   []*segment
	metas  []segMeta
	seen   map[string]bool   // snapshot|tier|tenant already ingested
	ontVer map[string]string // tenant -> the ontology version that is current
	// leafIdx maps a span id to its place in its ingest batch (witness.go).
	leafIdx map[string]leafRef
	witness *WitnessQueue

	// startWitnessOnce guards StartWitnessScheduler so only the first call
	// launches the background drain loop.
	startWitnessOnce sync.Once

	// witnessCancel / witnessDone let StopWitnessScheduler cancel and wait for
	// the background drain loop to exit.
	witnessMu     sync.Mutex
	witnessCancel context.CancelFunc
	witnessDone   chan struct{}

	searches, withHits atomic.Uint64

	// tornTails counts unfinished final appends that Open cut from docs.jsonl.
	tornTails int

	// segHigh is the highest seg-N number on disk, complete or not, or one this process
	// has issued. New segments are numbered above it (nextSegName).
	segHigh int

	// lock is the writer lock taken by OpenWritable; nil for a plain Open.
	lock *WriterLock
	// readOnly is set when Open found another process holding the writer lock: nothing is
	// repaired or created, and writes are refused (ErrReadOnly).
	readOnly bool
}

// Open opens or creates an index. embedderID is pinned in a new index's header; an
// existing index keeps the one it was built with, and a mismatch is an error: a
// vector from one embedder is never compared with one from another (E1).
//
// If another process holds the writer lock (see OpenWritable), Open returns a read-only
// handle: a torn tail of docs.jsonl is left as it is, a missing index.json is an error
// rather than a new header, and Ingest is refused. Nothing is repaired or created while
// a writer is active.
//
// Open takes the writer lock for the duration of the open itself (header creation and
// torn-tail repair), without waiting. So a repair never runs beside a writer, and a
// handle that is writable has no check-then-act gap. The lock is released when Open
// returns; a write takes it again (see takeWriteLock). If the lock cannot be checked at
// all, the handle is read-only: the directory is not repaired on a guess.
func Open(dir, embedderID string) (*Index, error) {
	lock, err := acquireWriterLock(dir, 0)
	if err != nil {
		return openIndex(dir, embedderID, true)
	}
	defer lock.Release()
	return openIndex(dir, embedderID, false)
}

// takeWriteLock returns the writer lock a write must hold, and its release. A handle from
// OpenWritable already holds it. Any other writable handle takes it now, without waiting
// beyond writerLockWait, so a write never runs while another process is writing. The
// caller holds ix.mu. Segment numbers are refreshed from disk under the lock, because
// another writer may have issued some since this handle opened.
func (ix *Index) takeWriteLock() (func(), error) {
	if ix.readOnly {
		return nil, ErrReadOnly
	}
	if ix.lock != nil {
		return func() {}, nil
	}
	l, err := acquireWriterLock(ix.dir, writerLockWait)
	if err != nil {
		return nil, err
	}
	names, _ := filepath.Glob(filepath.Join(ix.dir, "segments", "seg-*"))
	if h := maxSegNumber(names); h > ix.segHigh {
		ix.segHigh = h
	}
	return l.Release, nil
}

// OpenWritable opens the index for writing and takes the directory's writer lock, held
// until Close. It waits up to writerLockWait for a holder to finish and then fails with
// ErrIndexLocked. The models daemon holds it for its lifetime; an evidence submit or
// ontology command holds it for its batch.
func OpenWritable(dir, embedderID string) (*Index, error) {
	lock, err := acquireWriterLock(dir, writerLockWait)
	if err != nil {
		return nil, err
	}
	ix, err := openIndex(dir, embedderID, false)
	if err != nil {
		lock.Release()
		return nil, err
	}
	ix.lock = lock
	return ix, nil
}

// ReadOnly reports whether this handle was opened while another process held the writer
// lock. Such a handle answers reads and refuses writes.
func (ix *Index) ReadOnly() bool { return ix.readOnly }

func openIndex(dir, embedderID string, readOnly bool) (*Index, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}
	st, err := OpenStore(filepath.Join(dir, "snapshots"))
	if err != nil {
		return nil, err
	}
	ix := &Index{dir: dir, store: st, seen: map[string]bool{}, ontVer: map[string]string{}, leafIdx: map[string]leafRef{}, readOnly: readOnly}
	if err := ix.loadOntologyVersions(); err != nil {
		return nil, err
	}
	// Prefer the disk-backed span-to-batch map; fall back to re-parsing every
	// batch file for older indexes that predate it.
	if !ix.loadLeafIndex() {
		ix.loadBatches()
	}
	if ix.witness, err = OpenWitnessQueue(filepath.Join(dir, witnessLedger), nil); err != nil {
		return nil, err
	}
	hp := filepath.Join(dir, "index.json")
	if b, err := os.ReadFile(hp); err == nil {
		if err := json.Unmarshal(b, &ix.header); err != nil {
			return nil, fmt.Errorf("evidence: bad index.json: %w", err)
		}
		if ix.header.KeyVersion != KeyVersion {
			return nil, fmt.Errorf("evidence: index uses key version %q, this build uses %q: rebuild the index", ix.header.KeyVersion, KeyVersion)
		}
		if embedderID != "" && ix.header.EmbedderID != embedderID {
			return nil, fmt.Errorf("evidence: index embedder is %q, asked for %q: vectors from different embedders are never mixed", ix.header.EmbedderID, embedderID)
		}
	} else if os.IsNotExist(err) {
		if readOnly {
			return nil, fmt.Errorf("evidence: %s has no index header yet and another process is writing it: %w", dir, ErrIndexLocked)
		}
		ix.header = Header{KeyVersion: KeyVersion, EmbedderID: embedderID, ChunkWords: DefaultChunkWords,
			ChunkOverlap: DefaultChunkOverlap, Created: time.Now().UTC().Format(time.RFC3339)}
		b, _ := json.MarshalIndent(ix.header, "", " ")
		if err := writeFileAtomic(hp, b); err != nil {
			return nil, err
		}
	} else {
		return nil, err
	}
	names, _ := filepath.Glob(filepath.Join(dir, "segments", "seg-*"))
	sort.Strings(names)
	// Numbers come from every directory on disk, not only the loadable ones, so the name
	// of a skipped or torn directory is never handed out again.
	ix.segHigh = maxSegNumber(names)
	var loaded []*segment
	var metas []segMeta
	for _, n := range names {
		s, err := openSegment(n)
		if err != nil {
			log.Printf("evidence: ignored segment %s: it did not open (half-written build?): error class %s", filepath.Base(n), ErrorClass(err))
			continue
		}
		loaded = append(loaded, s)
		var m segMeta
		if b, err := os.ReadFile(filepath.Join(n, "meta.json")); err == nil {
			_ = json.Unmarshal(b, &m)
		}
		metas = append(metas, m)
	}
	// A compaction that crashed after its merged segment was durable, but before the
	// sources were retired, leaves both on disk. A source is dropped from memory only
	// when a loaded segment names it in merged_from. Its directory is kept, not deleted,
	// and every drop is logged once per Open.
	loadedNames := make([]string, len(loaded))
	mergedFrom := make([][]string, len(loaded))
	for i, s := range loaded {
		loadedNames[i] = s.name
		mergedFrom[i] = metas[i].MergedFrom
	}
	dropped := mergedIntoBy(loadedNames, mergedFrom)
	for i, s := range loaded {
		if into, ok := dropped[s.name]; ok {
			log.Printf("evidence: dropped segment %s from memory: merged into %s by an earlier compaction; directory kept on disk", s.name, into)
			s.close()
			continue
		}
		ix.segs = append(ix.segs, s)
		ix.metas = append(ix.metas, metas[i])
	}
	// Upgrade rule. A merged segment written before merged_from existed has no record,
	// so its sources are not dropped and are counted twice if a crash left them behind.
	// Such pairs are not hidden: each kept segment whose roots are a proper subset of
	// another kept segment's roots is logged here, for an operator to check and repair.
	kept := make([][]string, len(ix.metas))
	for i, m := range ix.metas {
		kept[i] = m.roots()
	}
	for i, cand := range supersededSegments(kept) {
		if cand {
			log.Printf("evidence: segment %s has roots that are a proper subset of another loaded segment's roots and no merged_from record; it is loaded and counted, not dropped (check for duplicate documents)", ix.segs[i].name)
		}
	}
	// docs.jsonl fails closed: a bad line that is not the final unfinished append is
	// corruption, and dropping it silently would let a document be ingested twice.
	docsPath := filepath.Join(dir, "docs.jsonl")
	tornDocs := false
	err = readLinesStrict(docsPath, func(b []byte, terminated bool) error {
		var r struct {
			Key string `json:"key"`
		}
		if jerr := json.Unmarshal(b, &r); jerr != nil || r.Key == "" {
			if !terminated {
				tornDocs = true // a torn final append: cut below and counted
				return nil
			}
			return errors.New("not a registry record")
		}
		ix.seen[r.Key] = true
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("evidence: cannot open %s: %w", docsPath, err)
	}
	// A torn tail is repaired only by the writer. A read-only handle leaves it alone; the
	// unfinished line is not indexed either way.
	if tornDocs && !readOnly {
		df, err := os.OpenFile(docsPath, os.O_RDWR, 0)
		if err != nil {
			return nil, fmt.Errorf("evidence: cannot repair torn tail of %s: %w", docsPath, err)
		}
		cut, err := cutTornTail(df)
		df.Close()
		if err != nil {
			return nil, fmt.Errorf("evidence: cannot repair torn tail of %s: %w", docsPath, err)
		}
		if cut {
			ix.tornTails++
		}
	}
	return ix, nil
}

// Close stops the witness scheduler (if running) and releases the segment files.
func (ix *Index) Close() {
	ix.StopWitnessScheduler()
	ix.mu.Lock()
	defer ix.mu.Unlock()
	for _, s := range ix.segs {
		s.close()
	}
	ix.segs = nil
	ix.lock.Release()
	ix.lock = nil
}

// VerifySnapshots re-hashes every stored snapshot in this index. It reads only.
func (ix *Index) VerifySnapshots() (int, []string, error) {
	return VerifyStore(filepath.Join(ix.dir, "snapshots"))
}

// Store exposes the snapshot store (for verifying a cited span).
func (ix *Index) Store() *Store { return ix.store }

// Ingest indexes a batch into a new immutable segment and records it in the
// ledger. A document already ingested (same bytes, tier and tenant) is skipped.
func (ix *Index) Ingest(b Batch) (BatchResult, error) {
	var res BatchResult
	if ix.readOnly {
		return res, ErrReadOnly
	}
	if !b.Tier.valid() {
		return res, fmt.Errorf("evidence: unknown tier %q", b.Tier)
	}
	if b.Tier.tenantScoped() && strings.TrimSpace(b.Tenant) == "" {
		return res, fmt.Errorf("evidence: %s-tier documents need a tenant", b.Tier)
	}
	if !b.Tier.tenantScoped() {
		b.Tenant = "" // only user and ontology documents are tenant scoped
	}
	if b.Tier == TierOntology {
		for _, d := range b.Docs {
			if d.Revision == "" {
				return res, errors.New("evidence: ontology documents need the ontology version as their revision")
			}
		}
	}
	if b.Tier == TierQuarantine {
		for _, d := range b.Docs {
			if d.URL == "" {
				return res, errors.New("evidence: quarantine documents need the URL they were fetched from")
			}
		}
	}
	ix.mu.Lock()
	defer ix.mu.Unlock()
	release, err := ix.takeWriteLock()
	if err != nil {
		return res, err
	}
	defer release()

	type pending struct {
		rec  SpanRec
		text string
		feat Features
		fact *Fact
	}
	var spans []pending
	var ledgerDocs []map[string]any
	df := map[string]int{}
	newSeen := map[string]bool{}
	snapDirs := map[string]bool{}

	for _, d := range b.Docs {
		if len(d.Text) > MaxDocBytes {
			return res, fmt.Errorf("evidence: document %q is %d bytes, limit %d", d.ID, len(d.Text), MaxDocBytes)
		}
		norm := NormalizeText(d.Text)
		type unit struct {
			snap Digest
			text string
			fact *Fact
		}
		var units []unit
		if norm != "" {
			snap, err := ix.store.putDeferred([]byte(norm), snapDirs)
			if err != nil {
				return res, err
			}
			units = append(units, unit{snap: snap, text: norm})
		}
		for i := range d.Facts {
			f := d.Facts[i]
			if strings.TrimSpace(f.Subject) == "" || strings.TrimSpace(f.Property) == "" {
				continue
			}
			ft := NormalizeText(f.Subject + " — " + f.Property + ": " + f.Value)
			snap, err := ix.store.putDeferred([]byte(ft), snapDirs)
			if err != nil {
				return res, err
			}
			units = append(units, unit{snap: snap, text: ft, fact: &f})
		}
		if len(units) == 0 {
			res.Unreadable++
			continue
		}
		dupKey := units[0].snap.Hex() + "|" + string(b.Tier) + "|" + b.Tenant
		if b.Tier == TierOntology {
			// The same text under a new ontology version is a new document: the old
			// version's spans stop being visible when the version changes.
			dupKey += "|" + d.Revision
		}
		if ix.seen[dupKey] || newSeen[dupKey] {
			res.Skipped++
			continue
		}
		newSeen[dupKey] = true
		res.Docs++
		ledgerDocs = append(ledgerDocs, map[string]any{"snapshot": units[0].snap.String(), "url": d.URL, "license": d.License, "bytes": len(norm)})
		for _, u := range units {
			var cs []Span
			if u.fact != nil {
				cs = []Span{{0, len(u.text)}}
			} else {
				cs = ChunkWords(u.text, ix.header.ChunkWords, ix.header.ChunkOverlap)
			}
			if len(cs) > MaxSpansPerDoc {
				return res, fmt.Errorf("evidence: document %q has %d spans, limit %d", d.ID, len(cs), MaxSpansPerDoc)
			}
			for _, c := range cs {
				rec := SpanRec{ID: SpanID(u.snap, c.Start, c.End).String(), Snapshot: u.snap.String(), Start: c.Start, End: c.End,
					Tier: b.Tier, Tenant: b.Tenant, Title: d.Title, URL: d.URL, License: d.License, FetchedAt: d.FetchedAt, Fact: u.fact != nil,
					Source: d.Source, Revision: d.Revision}
				spans = append(spans, pending{rec: rec, text: u.text[c.Start:c.End], fact: u.fact})
			}
		}
	}
	// Group commit for the snapshots written in the loop above: each directory they landed
	// in is made durable once, here, before any segment or ledger line below can cite them.
	if err := syncDirs(snapDirs); err != nil {
		return res, err
	}
	if len(spans) == 0 {
		res.IndexVer = ix.versionLocked()
		return res, nil
	}

	// Feature extraction is independent per span: spread it over the cores. The
	// document-frequency table is the one serial step between the two passes.
	parallel(len(spans), func(i int) { spans[i].feat = ExtractFeatures(spans[i].text) })
	for i := range spans {
		for _, t := range spans[i].feat.Terms {
			df[t]++
		}
	}
	recs := make([]SpanRec, len(spans))
	keys := make([][]WeightedKey, len(spans))
	parallel(len(spans), func(i int) {
		ks := ChunkKeys(spans[i].feat, df)
		if k, ok := TitleKey(spans[i].rec.Title); ok {
			ks = append(ks, WeightedKey{k, KindTitle})
		}
		if spans[i].fact != nil {
			ks = append(ks, WeightedKey{FactKey(spans[i].fact.Subject, spans[i].fact.Property), KindSubjectProperty})
		}
		keys[i] = ks
	})
	ids := make([]Digest, len(spans))
	tiers := map[Tier]int{}
	for i, p := range spans {
		recs[i] = p.rec
		d, _ := ParseDigest(p.rec.ID)
		ids[i] = d
		tiers[p.rec.Tier]++
	}
	root := MerkleRoot(ids)
	batchID := batchIDOf(ids)
	segName := ix.nextSegName()
	segDir := filepath.Join(ix.dir, "segments", segName)
	if err := prepareSegDir(segDir); err != nil {
		return res, err
	}
	meta := segMeta{Roots: []string{root.String()}, BatchID: batchID, Spans: len(recs), Tiers: tiers, Root: root.String(), Created: time.Now().UTC().Format(time.RFC3339)}
	mb, _ := json.Marshal(meta)
	if err := writeFileAtomic(filepath.Join(segDir, "meta.json"), mb); err != nil {
		return res, err
	}
	leaves := make([]string, len(ids))
	for i, d := range ids {
		leaves[i] = d.String()
	}
	if err := ix.recordBatch(BatchRecord{BatchID: batchID, Root: root.String(), Tier: b.Tier, Created: meta.Created, Leaves: leaves}); err != nil {
		return res, err
	}
	if err := ix.witness.Enqueue(batchID, root.String(), b.Tier); err != nil {
		return res, err
	}
	if err := writeSegment(segDir, recs, keys); err != nil {
		return res, err
	}
	seg, err := openSegment(segDir)
	if err != nil {
		return res, err
	}
	ix.segs = append(ix.segs, seg)
	ix.metas = append(ix.metas, meta)
	for k := range newSeen {
		ix.seen[k] = true
	}
	if err := ix.appendRegistry(newSeen); err != nil {
		return res, err
	}
	for len(ix.segs) > maxSegments {
		if err := ix.compactLocked(compactGroup); err != nil {
			return res, fmt.Errorf("evidence: compaction failed (the batch itself is indexed): %w", err)
		}
	}
	res.BatchID, res.Segment, res.Spans, res.Root, res.IndexVer = batchID, segName, len(recs), root.String(), ix.versionLocked()
	rec := map[string]any{"time": meta.Created, "batch_id": batchID, "tier": b.Tier, "tenant": b.Tenant, "segment": segName,
		"spans": len(recs), "merkle_root": res.Root, "index_version": res.IndexVer, "docs": ledgerDocs}
	return res, appendJSONL(filepath.Join(ix.dir, "evidence_writes.jsonl"), rec)
}

func batchIDOf(ids []Digest) string {
	h := sha256.New()
	for _, d := range ids {
		h.Write(d[:])
	}
	return "b-" + hex.EncodeToString(h.Sum(nil))[:16]
}

func (ix *Index) appendRegistry(keys map[string]bool) error {
	f, err := os.OpenFile(filepath.Join(ix.dir, "docs.jsonl"), os.O_RDWR|os.O_APPEND|os.O_CREATE, 0o640)
	if err != nil {
		return err
	}
	defer f.Close()
	for k := range keys {
		line, _ := json.Marshal(map[string]string{"key": k})
		if err := appendLineTo(f, line); err != nil {
			return err
		}
	}
	if err := f.Sync(); err != nil {
		return err
	}
	return syncDir(ix.dir) // a newly created docs.jsonl needs its entry durable too
}

func appendJSONL(path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_APPEND|os.O_CREATE, 0o640)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := appendLineTo(f, b); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	return syncDir(filepath.Dir(path)) // a newly created ledger needs its entry durable too
}

// versionLocked names the index by what it contains: the sorted Merkle roots of its
// ingest batches. It changes when a batch is added; it does not change when segments
// are merged, and two machines holding the same batches report the same version.
func (ix *Index) versionLocked() string {
	var roots []string
	for _, m := range ix.metas {
		roots = append(roots, m.roots()...)
	}
	sort.Strings(roots)
	h := sha256.New()
	for _, r := range roots {
		h.Write([]byte(r))
	}
	return fmt.Sprintf("%s-%d-%s", KeyVersion, len(roots), hex.EncodeToString(h.Sum(nil))[:8])
}

// Version is the current index version.
func (ix *Index) Version() string {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	return ix.versionLocked()
}

// Hit is one retrieved passage.
type Hit struct {
	SpanID    string   `json:"span_id"`
	Snapshot  string   `json:"snapshot"`
	Start     int      `json:"start"`
	End       int      `json:"end"`
	Text      string   `json:"text"`
	Tier      Tier     `json:"source_tier"`
	Title     string   `json:"title,omitempty"`
	URL       string   `json:"url,omitempty"`
	License   string   `json:"license,omitempty"`
	FetchedAt string   `json:"fetched_at,omitempty"`
	Score     float64  `json:"score"`
	Matched   []string `json:"matched"` // key families that matched
	Fact      bool     `json:"fact,omitempty"`
	Source    string   `json:"source,omitempty"`
	Revision  string   `json:"revision,omitempty"`
}

// Options scope a search.
type Options struct {
	K      int
	Tenant string // visibility of user-tier spans
	Tiers  []Tier // default: reference and user. Quarantine only when listed.
}

// Result is a search outcome with the facts a verdict must record.
type Result struct {
	Hits       []Hit  `json:"hits"`
	Retrieval  string `json:"retrieval"` // "lexical": no embedder is pinned, so no vector search ran
	IndexVer   string `json:"index_version"`
	EmbedderID string `json:"embedder_id"`
}

var kindWeight = map[Kind]float64{KindTitle: 6, KindSubjectProperty: 8, KindEntity: 3, KindNumber: 2, KindMinHash: 2.5, KindTerm: 1.5}

type cand struct {
	seg   int
	ord   uint32
	score float64
	kinds map[Kind]bool
}

// Search finds passages for a claim: the union of its key postings, scored by the
// rarity of the keys they share, filtered by tier and tenant, cut to K.
func (ix *Index) Search(c Claim, o Options) (Result, error) {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	ix.searches.Add(1)
	if o.K <= 0 {
		o.K = 8
	}
	tiers := o.Tiers
	if len(tiers) == 0 {
		tiers = []Tier{TierReference, TierUser, TierOntology}
	}
	allow := map[Tier]bool{}
	for _, t := range tiers {
		allow[t] = true
	}
	res := Result{Hits: []Hit{}, Retrieval: "lexical", IndexVer: ix.versionLocked(), EmbedderID: ix.header.EmbedderID}
	total := 0
	for _, m := range ix.metas {
		total += m.Spans
	}
	if total == 0 {
		return res, nil
	}
	scores := map[[2]uint64]*cand{}
	seenHit := map[hitKey]bool{}
	for _, wk := range ClaimKeys(c) {
		var counts []int
		var lists [][]uint32
		sum := 0
		for _, s := range ix.segs {
			n, err := s.count(wk.Key)
			if err != nil {
				return res, err
			}
			counts = append(counts, n)
			sum += n
		}
		if sum == 0 || sum > maxPostingsRead {
			continue
		}
		idf := math.Log(1 + float64(total)/float64(sum))
		w := kindWeight[wk.Kind] * idf
		for si, s := range ix.segs {
			if counts[si] == 0 {
				lists = append(lists, nil)
				continue
			}
			ords, err := s.lookup(wk.Key)
			if err != nil {
				return res, err
			}
			lists = append(lists, ords)
		}
		for si, ords := range lists {
			for _, ord := range ords {
				id := [2]uint64{uint64(si), uint64(ord)}
				cd := scores[id]
				if cd == nil {
					cd = &cand{seg: si, ord: ord, kinds: map[Kind]bool{}}
					scores[id] = cd
				}
				cd.score += w
				cd.kinds[wk.Kind] = true
			}
		}
	}
	pool := make([]*cand, 0, len(scores))
	for _, cd := range scores {
		pool = append(pool, cd)
	}
	sort.Slice(pool, func(i, j int) bool {
		if pool[i].score != pool[j].score {
			return pool[i].score > pool[j].score
		}
		if pool[i].seg != pool[j].seg {
			return pool[i].seg < pool[j].seg
		}
		return pool[i].ord < pool[j].ord
	})
	if len(pool) > candidatePool {
		pool = pool[:candidatePool]
	}
	for _, cd := range pool {
		if len(res.Hits) >= rerankPool {
			break
		}
		rec, err := ix.segs[cd.seg].span(cd.ord)
		if err != nil {
			return res, err
		}
		if !allow[rec.Tier] || rec.Tier.tenantScoped() && rec.Tenant != o.Tenant {
			continue
		}
		if rec.Tier == TierOntology && rec.Revision != ix.ontVer[rec.Tenant] {
			continue // a superseded (or never-activated) ontology version
		}
		if !firstInTier(seenHit, rec.Tier, rec.ID) {
			continue // same span already a hit in this tier; do not spend a rerank slot on it
		}
		snap, err := ParseDigest(rec.Snapshot)
		if err != nil {
			return res, err
		}
		text, err := ix.store.ReadSpan(snap, rec.Start, rec.End)
		if err != nil {
			return res, err
		}
		var kinds []string
		for k := range cd.kinds {
			kinds = append(kinds, string(k))
		}
		sort.Strings(kinds)
		res.Hits = append(res.Hits, Hit{SpanID: rec.ID, Snapshot: rec.Snapshot, Start: rec.Start, End: rec.End, Text: text,
			Tier: rec.Tier, Title: rec.Title, URL: rec.URL, License: rec.License, FetchedAt: rec.FetchedAt,
			Score: math.Round(cd.score*1000) / 1000, Matched: kinds, Fact: rec.Fact, Source: rec.Source, Revision: rec.Revision})
	}
	res.Hits = rerank(c, res.Hits)
	// The organization's own ontology outranks every other source (stable otherwise).
	sort.SliceStable(res.Hits, func(i, j int) bool {
		return res.Hits[i].Tier == TierOntology && res.Hits[j].Tier != TierOntology
	})
	if len(res.Hits) > o.K {
		res.Hits = res.Hits[:o.K]
	}
	if len(res.Hits) > 0 {
		ix.withHits.Add(1)
	}
	return res, nil
}

// Status is GET /models/hasher/index/status.
type Status struct {
	Version     string       `json:"index_version"`
	KeyVersion  string       `json:"key_version"`
	EmbedderIDs []string     `json:"embedder_ids"`
	Retrieval   string       `json:"retrieval"`
	Segments    int          `json:"segments"`
	Spans       int          `json:"spans"`
	Tiers       map[Tier]int `json:"tiers"`
	ChunkWords  int          `json:"chunk_words"`
	Searches    uint64       `json:"searches"`
	HitRate     float64      `json:"hit_rate"`
	LastBatch   string       `json:"last_batch,omitempty"`
	LastIngest  string       `json:"last_ingest,omitempty"`
	// StaleSeconds is the age of the newest ingest when the status was read.
	StaleSeconds int64 `json:"stale_seconds,omitempty"`
	// Witness summarises the provenance witness queue/scheduler (Task 3.9).
	Witness *WitnessStatus `json:"witness,omitempty"`
	// TornTails counts unfinished final appends cut from the registry at Open.
	TornTails int `json:"torn_tails,omitempty"`
}

// Status reports the index without reading any postings.
func (ix *Index) Status() Status {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	st := Status{Version: ix.versionLocked(), KeyVersion: ix.header.KeyVersion, Retrieval: "lexical", Segments: len(ix.segs),
		Tiers: map[Tier]int{}, ChunkWords: ix.header.ChunkWords, EmbedderIDs: []string{}, TornTails: ix.tornTails}
	if ix.header.EmbedderID != "" {
		// Pinned for when vector search lands; until then every query is lexical.
		st.EmbedderIDs = []string{ix.header.EmbedderID}
	}
	for _, m := range ix.metas {
		st.Spans += m.Spans
		for t, n := range m.Tiers {
			st.Tiers[t] += n
		}
		st.LastBatch, st.LastIngest = m.BatchID, m.Created
	}
	if t, err := time.Parse(time.RFC3339, st.LastIngest); err == nil {
		if age := time.Since(t); age > 0 {
			st.StaleSeconds = int64(age.Seconds())
		}
	}
	st.Searches = ix.searches.Load()
	if st.Searches > 0 {
		st.HitRate = math.Round(float64(ix.withHits.Load())/float64(st.Searches)*1000) / 1000
	}
	if ix.witness != nil {
		ws := ix.witness.Status()
		st.Witness = &ws
	}
	return st
}

// parallel runs f(0..n-1) on up to GOMAXPROCS goroutines.
func parallel(n int, f func(i int)) {
	w := runtime.GOMAXPROCS(0)
	if w > n {
		w = n
	}
	if w <= 1 {
		for i := 0; i < n; i++ {
			f(i)
		}
		return
	}
	var wg sync.WaitGroup
	next := atomic.Int64{}
	for g := 0; g < w; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				i := int(next.Add(1)) - 1
				if i >= n {
					return
				}
				f(i)
			}
		}()
	}
	wg.Wait()
}

// nextSegName issues the next segment name: one past the highest number seen on disk
// (segHigh), including directories Open skipped. Compaction leaves gaps, so counting
// segments would eventually reuse a live name, and a skipped directory's name must not
// be reissued either.
func (ix *Index) nextSegName() string {
	ix.segHigh++
	return segDirName(ix.segHigh)
}
