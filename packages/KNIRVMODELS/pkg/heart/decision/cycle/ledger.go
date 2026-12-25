package cycle

// T-236 G2: the gold admission ledger (D3), withdrawal tombstones and the feed
// outbox.
//
//	gold_admissions.jsonl  the ledger. Append-only, never rewritten. One "admit"
//	                       line per episode_id, ever (a retry or the next cycle
//	                       writes nothing new). Withdrawal appends a "withdraw"
//	                       tombstone; the admit line stays, so history is kept.
//	feed_outbox.jsonl      append-only. A "pending" line for every admitted,
//	                       not-withdrawn episode, written after the ledger line is
//	                       on disk; an "ack" line once the AdmissionSink accepted it.
//
// Order (design 2.4): ledger append (fsync) -> outbox line (fsync) -> sink.Admitted
// -> ack line. A record is "admitted" when the ledger has it and "published" when
// the outbox has its ack. Never feed-first.
//
// Admission itself is decided only by admission.Admissible (G1); the ledger
// refuses an episode that predicate does not admit.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"knirvmodels/pkg/hashing/schema"
	"knirvmodels/pkg/hashing/supervision/admission"
)

// Ledger and outbox file names, next to gold.jsonl.
const (
	LedgerFile   = "gold_admissions.jsonl"
	OutboxFile   = "feed_outbox.jsonl"
	ContrastFile = "contrast.jsonl"
)

// T-276 (K2): admission classes. A line with no class is gold (every line
// written before K2). Contrast lines carry class "contrast" and never reach the
// outbox (the feed stays gold-only, design line 496).
const (
	LedgerClassGold     = "gold"
	LedgerClassContrast = "contrast"
)

// Ledger line kinds. A line with no kind is a legacy (pre-G2) admit line.
const (
	KindAdmit    = "admit"
	KindWithdraw = "withdraw"
)

// Outbox line kinds.
const (
	outboxPending = "pending"
	outboxAck     = "ack"
)

// AdmissionRecord is one "admit" line of the ledger: an episode admitted to gold,
// with the outcome flags and the reason that admitted it. It is what the
// AdmissionSink receives.
type AdmissionRecord struct {
	Kind          string    `json:"kind"`
	EpisodeID     string    `json:"episode_id"`
	ContentKey    string    `json:"content_key,omitempty"`
	Source        string    `json:"source"`
	Verified      bool      `json:"verified"`
	TestsPassed   bool      `json:"tests_passed"`
	HumanOverride bool      `json:"human_override"`
	Reason        string    `json:"reason"`
	Gate          string    `json:"gate"`
	AdmittedAt    time.Time `json:"admitted_at"`
	// T-276 (K2): class is "" for gold (legacy) or "contrast". The contrast line
	// carries the owner confirmation digest (K3 supplies the value).
	Class              string `json:"class,omitempty"`
	ConfirmationDigest string `json:"confirmation_digest,omitempty"`
}

// Tombstone is one "withdraw" line of the ledger. It never removes the admit
// line; it keeps the episode, and any episode with the same content, out of
// every later gold set and out of the feed if not yet published.
type Tombstone struct {
	Kind        string    `json:"kind"`
	EpisodeID   string    `json:"episode_id"`
	ContentKey  string    `json:"content_key,omitempty"`
	Class       string    `json:"class,omitempty"`
	Reason      string    `json:"reason"`
	WithdrawnAt time.Time `json:"withdrawn_at"`
}

// AdmissionSink receives admitted records for the release feed (brief 13 /
// T-233; the adapter lives outside this module). Delivery is at-least-once: a
// record whose ack line could not be written is sent again, so Admitted must be
// idempotent on EpisodeID (the feed's ref/resource id).
type AdmissionSink interface {
	Admitted(ctx context.Context, rec AdmissionRecord) error
}

// ErrNotAdmitted: Withdraw named an episode the ledger never admitted.
var ErrNotAdmitted = errors.New("cycle: episode is not in the admission ledger")

// ledgerLocks serialises ledger and outbox access per work directory inside
// this process. One cycle runner per work directory is assumed across
// processes (as for state.json).
var ledgerLocks sync.Map // abs dir -> *sync.Mutex

func ledgerLock(dir string) *sync.Mutex {
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	m, _ := ledgerLocks.LoadOrStore(filepath.Clean(dir), &sync.Mutex{})
	return m.(*sync.Mutex)
}

// ContentKey is the outcome-free content of an episode: the same fields the
// Silver dedup fingerprints (task, state, policy, trace, decision). A tombstone
// carries it, so a withdrawal still holds if the same content later gets a new
// episode_id (another outcome twin, other provenance, a schema addition).
func ContentKey(ep schema.SupervisionEpisode) string {
	b, _ := json.Marshal(struct {
		Task     schema.TaskInfo
		State    schema.StateBefore
		Policy   string
		Trace    schema.TraceInfo
		Decision schema.DecisionLabel
	}{ep.Task, ep.StateBefore, ep.Provenance.PolicyBundleHash, ep.Trace, ep.Decision})
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// ledgerState is the fold of the ledger file.
type ledgerState struct {
	admitted      map[string]AdmissionRecord // gold: first admit line per episode_id wins
	order         []string                   // gold episode ids in first-admit order
	contrast      map[string]AdmissionRecord // T-276 K2: first contrast admit per episode_id
	withdrawnIDs  map[string]bool
	withdrawnKeys map[string]bool
}

// tkey scopes a tombstone key by class. Gold keys stay plain, so every tombstone
// written before K2 still matches (T-276 class-scoped tombstones).
func tkey(class, s string) string {
	if class == "" || class == LedgerClassGold {
		return s
	}
	return class + "\x00" + s
}

// withdrawn reports whether the episode, or its content in this class, is
// withdrawn. A tombstone in one class never matches another class.
func (s *ledgerState) withdrawn(id, class, key string) bool {
	return s.withdrawnIDs[tkey(class, id)] || (key != "" && s.withdrawnKeys[tkey(class, key)])
}

// ContentKeyFor is the content key of an episode in one class. Gold keeps the
// legacy ContentKey (T-276: existing tombstones still match); other classes add
// the class and the override key, so the same content is keyed separately.
func ContentKeyFor(ep schema.SupervisionEpisode, class, overrideKey string) string {
	base := ContentKey(ep)
	if class == "" || class == LedgerClassGold {
		return base
	}
	h := sha256.Sum256([]byte(base + "\x00" + class + "\x00" + overrideKey))
	return hex.EncodeToString(h[:])
}

// classOf is the class of a ledger record (empty means gold).
func classOf(rec AdmissionRecord) string {
	if rec.Class == "" {
		return LedgerClassGold
	}
	return rec.Class
}

// readJSONLines calls fn for each line of path; a missing file has no lines.
// Any line that is not valid JSON fails closed with its line number.
func readJSONLines(path string, fn func(n int, line []byte) error) error {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	s.Buffer(make([]byte, 64<<10), 16<<20)
	for n := 1; s.Scan(); n++ {
		line := bytes.TrimSpace(s.Bytes())
		if len(line) == 0 {
			continue
		}
		if !json.Valid(line) {
			return fmt.Errorf("%s line %d: not valid JSON", filepath.Base(path), n)
		}
		if err := fn(n, line); err != nil {
			return fmt.Errorf("%s line %d: %w", filepath.Base(path), n, err)
		}
	}
	return s.Err()
}

func readLedger(path string) (*ledgerState, error) {
	st := &ledgerState{admitted: map[string]AdmissionRecord{}, contrast: map[string]AdmissionRecord{}, withdrawnIDs: map[string]bool{}, withdrawnKeys: map[string]bool{}}
	err := readJSONLines(path, func(_ int, line []byte) error {
		var head struct {
			Kind       string `json:"kind"`
			EpisodeID  string `json:"episode_id"`
			ContentKey string `json:"content_key"`
			Class      string `json:"class"`
		}
		if err := json.Unmarshal(line, &head); err != nil {
			return err
		}
		if head.EpisodeID == "" {
			return errors.New("no episode_id")
		}
		switch head.Kind {
		case "", KindAdmit:
			var rec AdmissionRecord
			if err := json.Unmarshal(line, &rec); err != nil {
				return err
			}
			switch classOf(rec) {
			case LedgerClassGold:
				if _, dup := st.admitted[rec.EpisodeID]; !dup {
					rec.Kind = KindAdmit
					st.admitted[rec.EpisodeID] = rec
					st.order = append(st.order, rec.EpisodeID)
				}
			case LedgerClassContrast:
				if _, dup := st.contrast[rec.EpisodeID]; !dup {
					rec.Kind = KindAdmit
					st.contrast[rec.EpisodeID] = rec
				}
			default:
				return fmt.Errorf("unknown class %q", rec.Class)
			}
		case KindWithdraw:
			if head.Class != "" && head.Class != LedgerClassGold && head.Class != LedgerClassContrast {
				return fmt.Errorf("unknown tombstone class %q", head.Class)
			}
			st.withdrawnIDs[tkey(head.Class, head.EpisodeID)] = true
			if head.ContentKey != "" {
				st.withdrawnKeys[tkey(head.Class, head.ContentKey)] = true
			}
		default:
			return fmt.Errorf("unknown kind %q", head.Kind)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return st, nil
}

// appendLines appends JSON lines to path and fsyncs before returning.
func appendLines(path string, lines []any) error {
	if len(lines) == 0 {
		return nil
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	for _, l := range lines {
		if err := enc.Encode(l); err != nil {
			return err
		}
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o640)
	if err != nil {
		return err
	}
	if _, err := f.Write(buf.Bytes()); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// withoutWithdrawn returns the episodes the ledger has not withdrawn, by id or
// by content. It reads the ledger under the directory lock.
func withoutWithdrawn(dir string, eps []schema.SupervisionEpisode) ([]schema.SupervisionEpisode, error) {
	mu := ledgerLock(dir)
	mu.Lock()
	defer mu.Unlock()
	st, err := readLedger(filepath.Join(dir, LedgerFile))
	if err != nil {
		return nil, fmt.Errorf("admission ledger: %w", err)
	}
	kept := make([]schema.SupervisionEpisode, 0, len(eps))
	for _, ep := range eps {
		if !st.withdrawn(ep.EpisodeID, LedgerClassGold, ContentKey(ep)) {
			kept = append(kept, ep)
		}
	}
	return kept, nil
}

// recordAdmissions appends an admit line for each episode the ledger does not
// have yet (idempotent per episode_id; a withdrawn episode is never admitted
// again), then makes sure every admitted, not-withdrawn episode has a pending
// outbox line. ledgerPath names the ledger; the outbox sits next to it. Every
// episode must pass admission.Admissible, else nothing is written.
func recordAdmissions(ledgerPath string, eps []schema.SupervisionEpisode) error {
	for _, ep := range eps {
		if !admission.Admissible(ep.Outcome) {
			return fmt.Errorf("cycle: episode %s is not admissible (%s)", ep.EpisodeID, admission.Gate)
		}
	}
	dir := filepath.Dir(ledgerPath)
	mu := ledgerLock(dir)
	mu.Lock()
	defer mu.Unlock()
	st, err := readLedger(ledgerPath)
	if err != nil {
		return fmt.Errorf("admission ledger: %w", err)
	}
	now := time.Now().UTC()
	var lines []any
	for _, ep := range eps {
		key := ContentKey(ep)
		if _, ok := st.admitted[ep.EpisodeID]; ok || st.withdrawn(ep.EpisodeID, LedgerClassGold, key) {
			continue
		}
		reason, _ := admission.Decide(ep.Outcome)
		rec := AdmissionRecord{
			Kind: KindAdmit, EpisodeID: ep.EpisodeID, ContentKey: key, Source: ep.Provenance.Source,
			Verified: ep.Outcome.Verified, TestsPassed: ep.Outcome.TestsPassed, HumanOverride: ep.Outcome.HumanOverride,
			Reason: string(reason), Gate: admissionGate, AdmittedAt: now,
		}
		st.admitted[rec.EpisodeID] = rec
		st.order = append(st.order, rec.EpisodeID)
		lines = append(lines, rec)
	}
	if err := appendLines(ledgerPath, lines); err != nil {
		return fmt.Errorf("admission ledger: %w", err)
	}
	if err := enqueueOutbox(dir, st); err != nil {
		return fmt.Errorf("feed outbox: %w", err)
	}
	return nil
}

// outboxLine is one line of feed_outbox.jsonl.
type outboxLine struct {
	Kind      string           `json:"kind"`
	EpisodeID string           `json:"episode_id"`
	Record    *AdmissionRecord `json:"record,omitempty"`
	At        time.Time        `json:"at"`
}

type outboxState struct {
	pending []AdmissionRecord // in pending-line order, first per episode
	queued  map[string]bool
	acked   map[string]bool
}

func readOutbox(path string) (*outboxState, error) {
	ob := &outboxState{queued: map[string]bool{}, acked: map[string]bool{}}
	err := readJSONLines(path, func(_ int, line []byte) error {
		var l outboxLine
		if err := json.Unmarshal(line, &l); err != nil {
			return err
		}
		switch {
		case l.EpisodeID == "":
			return errors.New("no episode_id")
		case l.Kind == outboxPending:
			if l.Record == nil || l.Record.EpisodeID != l.EpisodeID {
				return errors.New("pending line without its record")
			}
			if !ob.queued[l.EpisodeID] {
				ob.queued[l.EpisodeID] = true
				ob.pending = append(ob.pending, *l.Record)
			}
		case l.Kind == outboxAck:
			ob.acked[l.EpisodeID] = true
		default:
			return fmt.Errorf("unknown kind %q", l.Kind)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return ob, nil
}

// enqueueOutbox writes a pending line for every admitted, not-withdrawn ledger
// record that has none (this also repairs an outbox write that failed after the
// ledger line was on disk). Caller holds the directory lock.
func enqueueOutbox(dir string, st *ledgerState) error {
	path := filepath.Join(dir, OutboxFile)
	ob, err := readOutbox(path)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	var lines []any
	for _, id := range st.order {
		rec := st.admitted[id]
		if ob.queued[id] || st.withdrawn(id, LedgerClassGold, rec.ContentKey) {
			continue
		}
		r := rec
		lines = append(lines, outboxLine{Kind: outboxPending, EpisodeID: id, Record: &r, At: now})
	}
	return appendLines(path, lines)
}

// deliverOutbox sends every pending, un-acked, not-withdrawn outbox record to
// sink, in outbox order, and writes an ack line after each success. It stops at
// the first sink error (the rest retry next cycle, in order). Only records with
// a pending line on disk are ever sent. A nil sink sends nothing.
func deliverOutbox(ctx context.Context, dir string, sink AdmissionSink) (int, error) {
	if sink == nil {
		return 0, nil
	}
	mu := ledgerLock(dir)
	mu.Lock()
	defer mu.Unlock()
	st, err := readLedger(filepath.Join(dir, LedgerFile))
	if err != nil {
		return 0, fmt.Errorf("admission ledger: %w", err)
	}
	path := filepath.Join(dir, OutboxFile)
	ob, err := readOutbox(path)
	if err != nil {
		return 0, fmt.Errorf("feed outbox: %w", err)
	}
	sent := 0
	for _, rec := range ob.pending {
		if ob.acked[rec.EpisodeID] || st.withdrawn(rec.EpisodeID, classOf(rec), rec.ContentKey) {
			continue
		}
		if err := sink.Admitted(ctx, rec); err != nil {
			return sent, fmt.Errorf("feed sink: %s: %w", rec.EpisodeID, err)
		}
		if err := appendLines(path, []any{outboxLine{Kind: outboxAck, EpisodeID: rec.EpisodeID, At: time.Now().UTC()}}); err != nil {
			return sent, fmt.Errorf("feed outbox ack: %w", err)
		}
		sent++
	}
	return sent, nil
}

// Withdraw appends a tombstone for an admitted episode in workDir's ledger. The
// admit line stays (history is never rewritten). The episode, and any episode
// with the same content, leaves the next gold set and is not published if it
// has not been yet. Withdrawing twice writes one tombstone.
func Withdraw(workDir, episodeID, reason string) error {
	if episodeID == "" || reason == "" {
		return errors.New("cycle: withdraw needs an episode id and a reason")
	}
	mu := ledgerLock(workDir)
	mu.Lock()
	defer mu.Unlock()
	path := filepath.Join(workDir, LedgerFile)
	st, err := readLedger(path)
	if err != nil {
		return fmt.Errorf("admission ledger: %w", err)
	}
	rec, ok := st.admitted[episodeID]
	if !ok {
		return fmt.Errorf("%w: %s", ErrNotAdmitted, episodeID)
	}
	if st.withdrawnIDs[tkey(LedgerClassGold, episodeID)] {
		return nil
	}
	return appendLines(path, []any{Tombstone{Kind: KindWithdraw, EpisodeID: episodeID, ContentKey: rec.ContentKey, Reason: reason, WithdrawnAt: time.Now().UTC()}})
}

// ErrContrastUnconfirmed: a contrast line needs the owner confirmation digest.
// K3 supplies the digest; without it the line is refused (fail closed).
var ErrContrastUnconfirmed = errors.New("cycle: contrast admission needs a confirmation digest")

// contrastAppend and contrastLedgerAppend write the two files of a contrast
// admission. Tests replace them to inject a failure in either write.
var (
	contrastAppend       = appendLines
	contrastLedgerAppend = appendLines
)

// fileSize is the byte size of path; a missing file is size 0.
func fileSize(path string) (int64, error) {
	fi, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return fi.Size(), nil
}

// RecordContrast admits an episode as contrast (T-276, K2): one contrast line in
// contrast.jsonl and one class-"contrast" admit line in the ledger. The two
// writes are one unit: the contrast log is written first, and if the ledger
// write fails the contrast log is truncated back to its prior size, so neither
// line stays. A contrast admission never reaches the feed outbox. It is a
// no-op if the episode already has a contrast admit or the content is
// withdrawn in this class. The owner confirmation digest is required.
func RecordContrast(workDir string, ep schema.SupervisionEpisode, reason, confirmationDigest, overrideKey string, now time.Time) error {
	if confirmationDigest == "" {
		return ErrContrastUnconfirmed
	}
	mu := ledgerLock(workDir)
	mu.Lock()
	defer mu.Unlock()
	ledgerPath := filepath.Join(workDir, LedgerFile)
	contrastPath := filepath.Join(workDir, ContrastFile)
	st, err := readLedger(ledgerPath)
	if err != nil {
		return fmt.Errorf("admission ledger: %w", err)
	}
	key := ContentKeyFor(ep, LedgerClassContrast, overrideKey)
	if _, ok := st.contrast[ep.EpisodeID]; ok || st.withdrawn(ep.EpisodeID, LedgerClassContrast, key) {
		return nil
	}
	rec := AdmissionRecord{
		Kind: KindAdmit, EpisodeID: ep.EpisodeID, ContentKey: key, Class: LedgerClassContrast,
		ConfirmationDigest: confirmationDigest, Source: ep.Provenance.Source,
		Verified: ep.Outcome.Verified, TestsPassed: ep.Outcome.TestsPassed, HumanOverride: ep.Outcome.HumanOverride,
		Reason: reason, Gate: admission.GateV3, AdmittedAt: now.UTC(),
	}
	prior, err := fileSize(contrastPath)
	if err != nil {
		return fmt.Errorf("contrast log: %w", err)
	}
	if err := contrastAppend(contrastPath, []any{rec}); err != nil {
		return fmt.Errorf("contrast log: %w", err)
	}
	// K2 outbox boundary: contrast is never enqueued.
	if err := contrastLedgerAppend(ledgerPath, []any{rec}); err != nil {
		if terr := os.Truncate(contrastPath, prior); terr != nil {
			return fmt.Errorf("admission ledger: %w (contrast log rollback also failed: %v)", err, terr)
		}
		return fmt.Errorf("admission ledger: %w", err)
	}
	return nil
}
