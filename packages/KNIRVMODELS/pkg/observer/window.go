package observer

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Window is one soak window: its JSONL samples, state file and summary (spec 5.2,
// 5.4). Files are owner-only (0600 in a 0700 directory) and written atomically
// (tmp file then rename), except the JSONL, which is appended and fsynced.
type Window struct {
	Dir     string
	ID      string
	Resumed bool // true on the first Record after a process restart
	St      State
}

// State is <window_id>.state.json: sampler position, clean-day accumulators and
// the per-process counter baseline. It is rewritten atomically after each sample.
type State struct {
	WindowID         string              `json:"window_id"`
	NodeKind         string              `json:"node_kind"`
	Started          time.Time           `json:"started"`
	LastSample       time.Time           `json:"last_sample"`
	Ended            *time.Time          `json:"ended,omitempty"`
	Open             bool                `json:"open"`
	Samples          int                 `json:"samples"`
	Tiers            map[string]*TierRun `json:"tiers"`
	Last             map[string]uint64   `json:"last"`
	Acc              map[string]uint64   `json:"acc"`
	DegradedSeconds  float64             `json:"degraded_seconds"`
	AnchorErrSeconds float64             `json:"anchor_err_seconds"`
	EnforceRequested bool                `json:"enforce_requested"`
	Mode             string              `json:"mode"`
	TierModes        map[string]TierMode `json:"tier_modes"`
	Notes            []string            `json:"notes"`
	Metrics          map[string]float64  `json:"metrics,omitempty"`
}

// TierRun is one tier's clean-run accumulator.
type TierRun struct {
	CleanDays       float64 `json:"clean_days"`
	FalseRejections uint64  `json:"false_rejections"`
	ProbeEvents     uint64  `json:"probe_events"`
}

// WindowID returns "soak-<UTC start, YYYYMMDDTHHMMSSZ>-<node kind>" (spec 5.2).
func WindowID(start time.Time, nodeKind string) string {
	return "soak-" + start.UTC().Format("20060102T150405Z") + "-" + nodeKind
}

// Open starts a new window and writes its state file. The caller has checked that
// no window is open (Resume) before calling.
func Open(dir, nodeKind string, now time.Time) (*Window, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("observer: create window dir: %w", err)
	}
	id := WindowID(now, nodeKind)
	w := &Window{Dir: dir, ID: id, St: State{
		WindowID:   id,
		NodeKind:   nodeKind,
		Started:    now.UTC(),
		LastSample: now.UTC(),
		Open:       true,
		Tiers:      map[string]*TierRun{},
		Last:       map[string]uint64{},
		Acc:        map[string]uint64{},
		TierModes:  map[string]TierMode{},
	}}
	for _, t := range Tiers {
		w.St.Tiers[t] = &TierRun{}
	}
	if err := w.saveState(); err != nil {
		return nil, err
	}
	return w, nil
}

// Resume finds an open window in dir and loads its state. ok is false when none is
// open. A window found here was open when the process stopped, so Resumed is true.
func Resume(dir string) (*Window, bool, error) {
	matches, err := filepath.Glob(filepath.Join(dir, "soak-*.state.json"))
	if err != nil {
		return nil, false, fmt.Errorf("observer: list windows: %w", err)
	}
	for _, path := range matches {
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, false, fmt.Errorf("observer: read state: %w", err)
		}
		var st State
		if err := json.Unmarshal(raw, &st); err != nil {
			return nil, false, fmt.Errorf("observer: parse state %s: %w", filepath.Base(path), err)
		}
		if st.Open {
			return &Window{Dir: dir, ID: st.WindowID, Resumed: true, St: st}, true, nil
		}
	}
	return nil, false, nil
}

// Record applies one sample: advances clean days, counters and degraded time,
// appends the sample line and rewrites the state. A sample that fails the
// closed-schema or secrets check is refused and nothing is written.
func (w *Window) Record(s Sample, interval time.Duration) error {
	if !w.St.Open {
		return errors.New("observer: window is closed")
	}
	line, err := EncodeLine(s)
	if err != nil {
		return err
	}
	if !w.advance(s, interval) {
		return nil // clock jumped backward; the sample is dropped with a note
	}
	path := filepath.Join(w.Dir, w.ID+".jsonl")
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("observer: open samples: %w", err)
	}
	if _, err := f.Write(append(line, '\n')); err != nil {
		f.Close()
		return fmt.Errorf("observer: append sample: %w", err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return fmt.Errorf("observer: sync samples: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("observer: close samples: %w", err)
	}
	w.Resumed = false
	return w.saveState()
}

// advance applies the spec 5.4 rules and reports whether the sample is accepted.
func (w *Window) advance(s Sample, interval time.Duration) bool {
	st := &w.St
	t, err := time.Parse(time.RFC3339, s.T)
	if err != nil {
		st.note(time.Now(), "sample with bad timestamp dropped")
		return false
	}
	t = t.UTC()
	first := st.Samples == 0
	if !first && t.Before(st.LastSample) {
		st.note(t, "clock moved backward: sample dropped")
		return false
	}
	gap := t.Sub(st.LastSample)
	if first {
		gap = 0
	}
	bigGap := !first && gap > time.Duration(GapFactor)*interval
	if bigGap {
		st.note(t, fmt.Sprintf("gap of %s: not counted as clean", gap.Round(time.Second)))
	}
	// Unproven: a restart since the last sample, dropped events, or a gap.
	unproven := w.Resumed || s.DroppedEvents > 0 || bigGap
	if w.Resumed {
		st.note(t, "process restarted: undrained events lost, counters reset")
	}
	if s.DroppedEvents > 0 {
		st.note(t, fmt.Sprintf("%d events dropped: interval unproven", s.DroppedEvents))
	}

	// Counters: monotonic per process. A drop or a restart is a reset note, not a
	// false rejection; the delta is the new value.
	cur := FlattenCounts(s)
	for k, v := range cur {
		last, seen := st.Last[k]
		delta := v
		if seen && !w.Resumed && v >= last {
			delta = v - last
		} else if seen && (w.Resumed || v < last) {
			st.note(t, "counter reset on "+k)
		}
		st.Acc[k] += delta
	}
	st.Last = cur

	fr := FalseRejections(s.Events)
	pe := ProbeEvidence(s.Events)
	dt := gap.Hours() / 24
	if !first && !unproven && s.State == "degraded" {
		st.DegradedSeconds += gap.Seconds()
	}
	if !first && !unproven && s.AnchorError != "" {
		st.AnchorErrSeconds += gap.Seconds()
	}
	for _, tk := range Tiers {
		tr := st.Tiers[tk]
		if tr == nil {
			tr = &TierRun{}
			st.Tiers[tk] = tr
		}
		tr.ProbeEvents += pe[tk]
		if n := fr[tk]; n > 0 {
			tr.FalseRejections += n
			tr.CleanDays = 0
			st.note(t, fmt.Sprintf("false rejection on %s: clean run reset", tk))
			continue
		}
		if !first && !unproven {
			tr.CleanDays += dt
		}
	}

	st.Samples++
	st.LastSample = t
	st.EnforceRequested = s.EnforceRequested
	st.Mode = s.Mode
	st.TierModes = s.TierModes
	return true
}

func (st *State) note(t time.Time, msg string) {
	st.Notes = append(st.Notes, t.UTC().Format(time.RFC3339)+" "+msg)
}

// Close ends the window, writes the final summary and the state with Open=false.
// The readiness document is the caller's job (BuildReadiness), so it can apply the
// owner's checklist and the agent verdicts.
func (w *Window) Close(now time.Time, sum Summary) error {
	end := now.UTC()
	w.St.Open = false
	w.St.Ended = &end
	if err := w.saveState(); err != nil {
		return err
	}
	return w.WriteSummary(sum)
}

// Summary derives the per-tier data set from the window state (spec 5.3).
func (w *Window) Summary(now time.Time, bits *uint64, source *string) Summary {
	st := w.St
	sum := Summary{
		Schema:             SchemaSummary,
		WindowID:           st.WindowID,
		Started:            st.Started.Format(time.RFC3339),
		ElapsedDays:        st.LastSample.Sub(st.Started).Hours() / 24,
		Tiers:              map[string]TierSummary{},
		T1DifficultyBits:   bits,
		T1DifficultySource: source,
		MetricsSnapshot:    st.Metrics,
		Notes:              append([]string{}, st.Notes...),
	}
	if st.Ended != nil {
		e := st.Ended.Format(time.RFC3339)
		sum.Ended = &e
	}
	if !st.Open && st.Ended != nil {
		sum.ElapsedDays = st.Ended.Sub(st.Started).Hours() / 24
	}
	sum.EnforceRequestedAny = st.EnforceRequested
	for _, tk := range Tiers {
		tr := st.Tiers[tk]
		if tr == nil {
			tr = &TierRun{}
		}
		ts := TierSummary{
			Requested:       st.TierModes[tk].Requested,
			Effective:       st.TierModes[tk].Effective,
			Issued:          st.Acc["issued|"+tk],
			Verified:        st.Acc["verified|"+tk],
			VerifyFailures:  map[string]uint64{},
			Refusals:        map[string]uint64{},
			FalseRejections: tr.FalseRejections,
			ProbeEvents:     tr.ProbeEvents,
			CleanDays:       tr.CleanDays,
			SoakTargetDays:  DefaultSoakTargetDays,
		}
		for k, v := range st.Acc {
			parts := strings.Split(k, "|")
			if len(parts) != 3 || parts[1] != tk {
				continue
			}
			switch parts[0] {
			case "refusal":
				ts.Refusals[parts[2]] += v
			case "verify_failure":
				ts.VerifyFailures[parts[2]] += v
			}
		}
		ts.Pass = PassTier(ts.CleanDays, ts.SoakTargetDays, ts.FalseRejections) && ts.ProbeEvents > 0
		sum.Tiers[tk] = ts
	}
	return sum
}

// WriteSummary writes <window_id>.summary.json atomically.
func (w *Window) WriteSummary(sum Summary) error {
	raw, err := json.MarshalIndent(sum, "", "  ")
	if err != nil {
		return fmt.Errorf("observer: encode summary: %w", err)
	}
	return writeAtomic(filepath.Join(w.Dir, w.ID+".summary.json"), raw)
}

// WriteReadiness writes <window_id>.readiness.json atomically.
func (w *Window) WriteReadiness(r *Readiness) error {
	raw, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return fmt.Errorf("observer: encode readiness: %w", err)
	}
	return writeAtomic(filepath.Join(w.Dir, w.ID+".readiness.json"), raw)
}

func (w *Window) saveState() error {
	raw, err := json.MarshalIndent(w.St, "", "  ")
	if err != nil {
		return fmt.Errorf("observer: encode state: %w", err)
	}
	return writeAtomic(filepath.Join(w.Dir, w.ID+".state.json"), raw)
}

// writeAtomic writes tmp then renames over path, so a reader never sees a half file.
func writeAtomic(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return fmt.Errorf("observer: write %s: %w", filepath.Base(tmp), err)
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("observer: rename %s: %w", filepath.Base(path), err)
	}
	return nil
}

// ReadSamples reads a window's JSONL. A final line that does not parse (a crash
// mid-write) is skipped and noted, and an earlier bad line is an error.
func ReadSamples(path string) ([]Sample, []string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, fmt.Errorf("observer: open samples: %w", err)
	}
	defer f.Close()
	var lines [][]byte
	r := bufio.NewReader(f)
	for {
		line, rerr := r.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			lines = append(lines, bytes.TrimSpace(line))
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return nil, nil, fmt.Errorf("observer: read samples: %w", rerr)
		}
	}
	var out []Sample
	var notes []string
	for i, line := range lines {
		var s Sample
		dec := json.NewDecoder(bytes.NewReader(line))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&s); err != nil {
			if i == len(lines)-1 {
				notes = append(notes, "final partial line skipped")
				continue
			}
			return nil, notes, fmt.Errorf("observer: bad sample line %d: %w", i+1, err)
		}
		out = append(out, s)
	}
	return out, notes, nil
}

// ApprovalFile is <appDataDir>/authority/soak/owner_approval.json, written only by
// the owner's own command (spec 5.4).
type ApprovalFile struct {
	Tier       string `json:"tier"`
	ApprovedAt string `json:"approved_at"`
	Runbook6   bool   `json:"runbook_section_6"`
}

// ReadApproval returns the owner approval. A missing or unparsable file is no approval.
func ReadApproval(path string) (ApprovalFile, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ApprovalFile{}, false
	}
	var a ApprovalFile
	if err := json.Unmarshal(raw, &a); err != nil {
		return ApprovalFile{}, false
	}
	return a, a.Runbook6 && a.ApprovedAt != "" && (a.Tier == "T1" || a.Tier == "T2" || a.Tier == "T3")
}

// Retain compresses closed windows' JSONL to .jsonl.gz after one day and deletes
// all files of a window once it is older than its retention. A window that passed
// keeps at least MinPassedRetentionDays. Run on a daily tick. It returns the file
// names it changed.
func Retain(dir string, now time.Time, retentionDays int) ([]string, error) {
	states, err := filepath.Glob(filepath.Join(dir, "soak-*.state.json"))
	if err != nil {
		return nil, fmt.Errorf("observer: list windows: %w", err)
	}
	var changed []string
	for _, sp := range states {
		raw, err := os.ReadFile(sp)
		if err != nil {
			return changed, fmt.Errorf("observer: read state: %w", err)
		}
		var st State
		if err := json.Unmarshal(raw, &st); err != nil {
			return changed, fmt.Errorf("observer: parse state %s: %w", filepath.Base(sp), err)
		}
		if st.Open || st.Ended == nil {
			continue
		}
		age := now.Sub(*st.Ended)
		base := filepath.Join(dir, st.WindowID)
		if age >= 24*time.Hour {
			if n, err := compressIfPresent(base + ".jsonl"); err != nil {
				return changed, err
			} else if n {
				changed = append(changed, st.WindowID+".jsonl.gz")
			}
		}
		keep := retentionDays
		if passed(base+".summary.json") && keep < MinPassedRetentionDays {
			keep = MinPassedRetentionDays
		}
		if age < time.Duration(keep)*24*time.Hour {
			continue
		}
		for _, suffix := range []string{".jsonl", ".jsonl.gz", ".summary.json", ".readiness.json", ".state.json"} {
			p := base + suffix
			if err := os.Remove(p); err == nil {
				changed = append(changed, st.WindowID+suffix)
			}
		}
	}
	return changed, nil
}

// compressIfPresent gzips src to src.gz and removes src. It reports whether it did.
func compressIfPresent(src string) (bool, error) {
	in, err := os.Open(src)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("observer: open %s: %w", filepath.Base(src), err)
	}
	defer in.Close()
	dst := src + ".gz"
	tmp := dst + ".tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return false, fmt.Errorf("observer: create gz: %w", err)
	}
	gz := gzip.NewWriter(out)
	if _, err := io.Copy(gz, in); err != nil {
		gz.Close()
		out.Close()
		os.Remove(tmp)
		return false, fmt.Errorf("observer: compress: %w", err)
	}
	if err := gz.Close(); err != nil {
		out.Close()
		os.Remove(tmp)
		return false, fmt.Errorf("observer: finish gz: %w", err)
	}
	if err := out.Close(); err != nil {
		os.Remove(tmp)
		return false, fmt.Errorf("observer: close gz: %w", err)
	}
	if err := os.Rename(tmp, dst); err != nil {
		os.Remove(tmp)
		return false, fmt.Errorf("observer: rename gz: %w", err)
	}
	if err := os.Remove(src); err != nil {
		return false, fmt.Errorf("observer: remove %s: %w", filepath.Base(src), err)
	}
	return true, nil
}

// passed reports whether a summary file shows every tier passing.
func passed(summaryPath string) bool {
	raw, err := os.ReadFile(summaryPath)
	if err != nil {
		return false
	}
	var sum Summary
	if err := json.Unmarshal(raw, &sum); err != nil {
		return false
	}
	for _, t := range Tiers {
		if !sum.Tiers[t].Pass {
			return false
		}
	}
	return true
}
