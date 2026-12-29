package observer

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)

func at(d time.Duration) string { return t0.Add(d).Format(time.RFC3339) }

func baseSample(t string) Sample {
	return Sample{
		T:                    t,
		WindowID:             "soak-20270101T000000Z-root",
		NodeKind:             "root",
		Mode:                 "observe",
		TierModes:            map[string]TierMode{"T1": {Requested: "observe", Effective: "observe"}},
		IssuedByTier:         map[string]uint64{"T1": 0},
		VerifiedByTier:       map[string]uint64{"T1": 0},
		RefusalsByTier:       map[string]map[string]uint64{},
		VerifyFailuresByTier: map[string]map[string]uint64{},
		VerifyFailures:       map[string]uint64{},
		Refusals:             map[string]uint64{},
		State:                "ok",
	}
}

func TestClosedSchemaRejectsUnknownField(t *testing.T) {
	line := []byte(`{"t":"` + at(0) + `","window_id":"w","node_kind":"root","extra_field":1}`)
	if err := CheckLine(line); err == nil {
		t.Fatal("unknown field accepted")
	}
}

func TestSecretWordRefused(t *testing.T) {
	s := baseSample(at(0))
	s.DegradedReason = "root.key missing"
	if _, err := EncodeLine(s); err == nil {
		t.Fatal("secret-like word in degraded_reason accepted")
	}
}

func TestLongHexRefusedExceptOperatorAddress(t *testing.T) {
	addr := "0x" + strings.Repeat("ab", 20)
	s := baseSample(at(0))
	s.OperatorAddress = addr
	if _, err := EncodeLine(s); err != nil {
		t.Fatalf("operator_address rejected: %v", err)
	}
	s.AnchorError = strings.Repeat("ab", 12) // 24 hex chars in a non-field value
	if _, err := EncodeLine(s); err == nil {
		t.Fatal("long hex value accepted")
	}
}

func TestBadTierAndCodeKeysRefused(t *testing.T) {
	s := baseSample(at(0))
	s.IssuedByTier = map[string]uint64{"T9": 1}
	if err := s.Validate(); err == nil {
		t.Fatal("tier key T9 accepted")
	}
	s = baseSample(at(0))
	s.Refusals = map[string]uint64{"Bad-Code": 1}
	if err := s.Validate(); err == nil {
		t.Fatal("code key with upper case accepted")
	}
}

func TestFalseRejectionRule(t *testing.T) {
	ev := []Event{
		{Tier: "T1", Code: "refused_tier", ReasonClass: "tier_not_allowed", CallerClass: "caller"},
		{Tier: "T2", Code: "verify_failed", ReasonClass: SelfVerifyFailed, CallerClass: "caller"},
		{Tier: "T3", Code: "refused_scope", ReasonClass: "scope_not_own", CallerClass: SoakProbeCaller},
		{Tier: "unknown", Code: "refused_tier", ReasonClass: "invalid_tier", CallerClass: SoakProbeCaller},
	}
	got := FalseRejections(ev)
	if got["T1"] != 0 {
		t.Errorf("caller refusal counted as false rejection: %v", got)
	}
	if got["T2"] != 1 {
		t.Errorf("self-verify failure not counted: %v", got)
	}
	if got["T3"] != 1 {
		t.Errorf("refused self-probe not counted: %v", got)
	}
	if _, ok := got["unknown"]; ok {
		t.Errorf("unknown tier counted: %v", got)
	}
}

func TestPassTruthTable(t *testing.T) {
	cases := []struct {
		clean float64
		fr    uint64
		want  bool
	}{
		{14, 0, true},
		{13.9, 0, false},
		{20, 1, false},
		{0, 0, false},
	}
	for _, c := range cases {
		if got := PassTier(c.clean, DefaultSoakTargetDays, c.fr); got != c.want {
			t.Errorf("PassTier(%v,%d)=%v want %v", c.clean, c.fr, got, c.want)
		}
	}
}

func TestGapAddsNoCleanDays(t *testing.T) {
	dir := t.TempDir()
	w, err := Open(dir, "root", t0)
	if err != nil {
		t.Fatal(err)
	}
	iv := 60 * time.Second
	must(t, w.Record(baseSample(at(0)), iv))
	must(t, w.Record(baseSample(at(60*time.Second)), iv))
	// 10 minutes later: far beyond 2 x interval, so a gap.
	must(t, w.Record(baseSample(at(11*time.Minute)), iv))
	if w.St.Tiers["T1"].CleanDays > 60.0/86400.0+1e-9 {
		t.Errorf("gap counted as clean: %v days", w.St.Tiers["T1"].CleanDays)
	}
	if !hasNote(w.St.Notes, "gap") {
		t.Errorf("gap not noted: %v", w.St.Notes)
	}
}

func TestDroppedEventsMakeIntervalUnproven(t *testing.T) {
	dir := t.TempDir()
	w, _ := Open(dir, "root", t0)
	iv := 60 * time.Second
	must(t, w.Record(baseSample(at(0)), iv))
	s := baseSample(at(60 * time.Second))
	s.DroppedEvents = 3
	must(t, w.Record(s, iv))
	if w.St.Tiers["T1"].CleanDays != 0 {
		t.Errorf("interval with drops added clean days: %v", w.St.Tiers["T1"].CleanDays)
	}
}

func TestResumeAfterRestartIsUnprovenAndCountersReset(t *testing.T) {
	dir := t.TempDir()
	w, _ := Open(dir, "root", t0)
	iv := 60 * time.Second
	s0 := baseSample(at(0))
	s0.Issued = 50
	s0.IssuedByTier = map[string]uint64{"T1": 50}
	must(t, w.Record(s0, iv))

	w2, ok, err := Resume(dir)
	if err != nil || !ok {
		t.Fatalf("resume: ok=%v err=%v", ok, err)
	}
	s1 := baseSample(at(60 * time.Second))
	s1.Issued = 2
	s1.IssuedByTier = map[string]uint64{"T1": 2}
	must(t, w2.Record(s1, iv))
	if w2.St.Tiers["T1"].CleanDays != 0 {
		t.Errorf("restart interval counted clean: %v", w2.St.Tiers["T1"].CleanDays)
	}
	if got := w2.St.Acc["issued|T1"]; got != 52 {
		t.Errorf("issued total = %d, want 52 (50 before restart + 2 after)", got)
	}
	if !hasNote(w2.St.Notes, "restarted") {
		t.Errorf("restart not noted: %v", w2.St.Notes)
	}
}

func TestClockBackwardDropped(t *testing.T) {
	dir := t.TempDir()
	w, _ := Open(dir, "root", t0)
	iv := 60 * time.Second
	must(t, w.Record(baseSample(at(120*time.Second)), iv))
	must(t, w.Record(baseSample(at(60*time.Second)), iv))
	if w.St.Samples != 1 {
		t.Errorf("backward sample accepted: samples=%d", w.St.Samples)
	}
	if !hasNote(w.St.Notes, "moved backward") {
		t.Errorf("backward clock not noted: %v", w.St.Notes)
	}
}

func TestFalseRejectionResetsOnlyThatTier(t *testing.T) {
	dir := t.TempDir()
	w, _ := Open(dir, "root", t0)
	iv := 60 * time.Second
	must(t, w.Record(baseSample(at(0)), iv))
	s := baseSample(at(60 * time.Second))
	s.Events = []Event{{T: at(60 * time.Second), Tier: "T2", Code: "verify_failed", ReasonClass: SelfVerifyFailed, CallerClass: "caller"}}
	must(t, w.Record(s, iv))
	if w.St.Tiers["T2"].FalseRejections != 1 {
		t.Errorf("T2 false rejections = %d", w.St.Tiers["T2"].FalseRejections)
	}
	if w.St.Tiers["T1"].FalseRejections != 0 {
		t.Errorf("false rejection leaked to T1")
	}
}

func TestSummaryAndReadinessGate(t *testing.T) {
	dir := t.TempDir()
	w, _ := Open(dir, "root", t0)
	iv := 60 * time.Second
	must(t, w.Record(baseSample(at(0)), iv))
	sum := w.Summary(t0.Add(time.Hour), nil, nil)
	if sum.Schema != SchemaSummary {
		t.Errorf("schema = %q", sum.Schema)
	}
	if sum.Tiers["T1"].Pass {
		t.Error("T1 passed with no clean run")
	}

	// All tiers pass by construction, but difficulty is unset: no readiness.
	pass := Summary{Tiers: map[string]TierSummary{}}
	for _, tk := range Tiers {
		pass.Tiers[tk] = TierSummary{Pass: true, CleanDays: 14, SoakTargetDays: 14}
	}
	checklist := []ChecklistItem{{Item: "runbook 6.1", Met: true}}
	verdicts := map[string]Assessment{"T1": ReadyForOwner, "T2": ReadyForOwner, "T3": ReadyForOwner}
	if BuildReadiness(pass, verdicts, checklist, t0) != nil {
		t.Error("readiness written without difficulty")
	}
	bits := uint64(20)
	pass.T1DifficultyBits = &bits
	if BuildReadiness(pass, verdicts, checklist, t0) == nil {
		t.Error("readiness withheld with all rules met")
	}
	if BuildReadiness(pass, verdicts, []ChecklistItem{{Item: "x", Met: false}}, t0) != nil {
		t.Error("readiness written with unmet checklist")
	}
	verdicts["T2"] = NotReady
	if BuildReadiness(pass, verdicts, checklist, t0) != nil {
		t.Error("readiness written while a tier is NOT_READY")
	}
}

func TestAssessTierOrderAndConditions(t *testing.T) {
	pass := TierSummary{Pass: true, CleanDays: 14, SoakTargetDays: 14}
	if got := AssessTier("T2", pass, Conditions{}, true, true, false); got != SoakRunning {
		t.Errorf("T2 ready before T1: %s", got)
	}
	if got := AssessTier("T1", pass, Conditions{EnforceRequested: true}, true, true, false); got != NotReady {
		t.Errorf("enforce requested without approval: %s", got)
	}
	if got := AssessTier("T1", pass, Conditions{EnforceRequested: true, OwnerApproved: true}, true, true, false); got != ReadyForOwner {
		t.Errorf("approved enforce: %s", got)
	}
	bad := pass
	bad.FalseRejections = 1
	if got := AssessTier("T1", bad, Conditions{}, true, true, false); got != NotReady {
		t.Errorf("false rejection not NOT_READY: %s", got)
	}
	short := TierSummary{CleanDays: 3, SoakTargetDays: 14}
	if got := AssessTier("T1", short, Conditions{}, true, true, false); got != SoakRunning {
		t.Errorf("short run: %s", got)
	}
}

func TestRetainCompressesAndDeletes(t *testing.T) {
	dir := t.TempDir()
	w, _ := Open(dir, "root", t0)
	must(t, w.Record(baseSample(at(0)), time.Minute))
	end := t0.Add(time.Hour)
	must(t, w.Close(end, w.Summary(end, nil, nil)))

	changed, err := Retain(dir, end.Add(2*24*time.Hour), 90)
	if err != nil {
		t.Fatal(err)
	}
	if !contains(changed, w.ID+".jsonl.gz") {
		t.Errorf("not compressed after a day: %v", changed)
	}
	changed, err = Retain(dir, end.Add(91*24*time.Hour), 90)
	if err != nil {
		t.Fatal(err)
	}
	if len(changed) == 0 {
		t.Error("nothing deleted after retention")
	}
}

func TestReadSamplesSkipsPartialFinalLine(t *testing.T) {
	dir := t.TempDir()
	w, _ := Open(dir, "root", t0)
	must(t, w.Record(baseSample(at(0)), time.Minute))
	path := filepath.Join(dir, w.ID+".jsonl")
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	f.WriteString(`{"t":"2027-01-01T00:0`)
	f.Close()
	samples, notes, err := ReadSamples(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(samples) != 1 || !hasNote(notes, "partial") {
		t.Errorf("samples=%d notes=%v", len(samples), notes)
	}
}

func TestSummaryJSONShape(t *testing.T) {
	dir := t.TempDir()
	w, _ := Open(dir, "root", t0)
	raw, err := json.Marshal(w.Summary(t0, nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"t1_difficulty_bits":null`) {
		t.Errorf("difficulty not null: %s", raw)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func hasNote(notes []string, sub string) bool {
	for _, n := range notes {
		if strings.Contains(n, sub) {
			return true
		}
	}
	return false
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
