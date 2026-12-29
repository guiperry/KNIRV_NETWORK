// Package observer is the authority soak observer's leaf module (T-1028, spec
// 5.2-5.4, decision D-8). It holds the closed sample schema, window state,
// clean-day accounting, summary and readiness documents, the agent assessment
// rules and retention. It depends on the standard library only, and it never
// reads record bodies, hashes, keys, session material or request payloads.
package observer

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
)

const (
	// SchemaSummary and SchemaReadiness are the document schema names (spec 5.3).
	SchemaSummary   = "knirv.authority.soak_summary.v1"
	SchemaReadiness = "knirv.authority.enforce_readiness.v1"

	// DefaultSampleInterval is the sampler period (soak.sample_interval).
	DefaultSampleInterval = 60 * time.Second
	// GapFactor: a gap longer than GapFactor x interval is a gap, not clean time.
	GapFactor = 2
	// DefaultSoakTargetDays is the clean run a tier needs before pass (spec 5.4).
	DefaultSoakTargetDays = 14.0
	// DefaultRetentionDays is the retention after close (soak.retention_days).
	DefaultRetentionDays = 90
	// MinPassedRetentionDays is kept after a window that passed (spec 5.3).
	MinPassedRetentionDays = 14
	// UnknownTier is the counter key for refusals made before the tier is known.
	UnknownTier = "unknown"
	// SoakProbeCaller labels the observer's own self-probe requests.
	SoakProbeCaller = "soak_probe"
	// SelfVerifyFailed is the reason class of a verify failure on an own record.
	SelfVerifyFailed = "self_verify_failed"
)

// Tiers are the counter keys for the three authority tiers, in flip order.
var Tiers = []string{"T1", "T2", "T3"}

// Assessment is the agent's per-tier verdict (spec 5.4).
type Assessment string

const (
	NotReady      Assessment = "NOT_READY"
	SoakRunning   Assessment = "SOAK_RUNNING"
	ReadyForOwner Assessment = "READY_FOR_OWNER"
)

// Event is one refusal or self-verify failure from the service ring. It carries
// no record body, hash, key, address or payload (spec 5.2).
type Event struct {
	T           string `json:"t"`
	Tier        string `json:"tier"`
	Code        string `json:"code"`
	ReasonClass string `json:"reason_class"`
	CallerClass string `json:"caller_class"`
}

// TierMode is one tier's requested and effective mode.
type TierMode struct {
	Requested string `json:"requested"`
	Effective string `json:"effective"`
}

// Sample is the closed raw sample schema, one JSONL line per sample (spec 5.2).
// Decoding uses DisallowUnknownFields, so a foreign field is an error, not a log.
type Sample struct {
	T                       string                       `json:"t"`
	WindowID                string                       `json:"window_id"`
	NodeKind                string                       `json:"node_kind"`
	OperatorAddress         string                       `json:"operator_address,omitempty"`
	Mode                    string                       `json:"mode"`
	EnforceRequested        bool                         `json:"enforce_requested"`
	TierModes               map[string]TierMode          `json:"tier_modes"`
	IssuedByTier            map[string]uint64            `json:"issued_by_tier"`
	VerifiedByTier          map[string]uint64            `json:"verified_by_tier"`
	RefusalsByTier          map[string]map[string]uint64 `json:"refusals_by_tier"`
	VerifyFailuresByTier    map[string]map[string]uint64 `json:"verify_failures_by_tier"`
	Issued                  uint64                       `json:"issued"`
	Verified                uint64                       `json:"verified"`
	VerifyFailures          map[string]uint64            `json:"verify_failures"`
	Refusals                map[string]uint64            `json:"refusals"`
	Records                 uint64                       `json:"records"`
	ChainHeadPresent        bool                         `json:"chain_head_present"`
	AnchorLastEnd           uint64                       `json:"anchor_last_end"`
	AnchorError             string                       `json:"anchor_error,omitempty"`
	SessionState            string                       `json:"session_state"`
	SessionRemainingSeconds int64                        `json:"session_remaining_seconds"`
	SessionRotations        uint64                       `json:"session_rotations"`
	LatencyCount            uint64                       `json:"latency_count"`
	LatencySum              float64                      `json:"latency_sum"`
	LatencyMax              float64                      `json:"latency_max"`
	State                   string                       `json:"state"`
	DegradedReason          string                       `json:"degraded_reason,omitempty"`
	Events                  []Event                      `json:"events,omitempty"`
	DroppedEvents           uint64                       `json:"dropped_events,omitempty"`
}

var (
	hexRun   = regexp.MustCompile(`[0-9a-fA-F]{17,}`)
	codeName = regexp.MustCompile(`^[a-z_]{1,40}$`)
	// secretWords are substrings a sample line must never contain (spec 5.3).
	secretWords = []string{"key", "secret", "token"}
)

// validTierKey reports whether k is a tier counter key.
func validTierKey(k string) bool {
	return k == UnknownTier || k == "T1" || k == "T2" || k == "T3"
}

// Validate enforces the writer's key rules: tier maps take only T1..T3 and
// unknown; code maps take only fixed code names. It runs before every write.
func (s Sample) Validate() error {
	for _, m := range []map[string]uint64{s.IssuedByTier, s.VerifiedByTier} {
		for k := range m {
			if !validTierKey(k) {
				return fmt.Errorf("observer: tier key %q not allowed", k)
			}
		}
	}
	for _, nested := range []map[string]map[string]uint64{s.RefusalsByTier, s.VerifyFailuresByTier} {
		for tk, codes := range nested {
			if !validTierKey(tk) {
				return fmt.Errorf("observer: tier key %q not allowed", tk)
			}
			for c := range codes {
				if !codeName.MatchString(c) {
					return fmt.Errorf("observer: code key %q not allowed", c)
				}
			}
		}
	}
	for _, m := range []map[string]uint64{s.VerifyFailures, s.Refusals} {
		for c := range m {
			if !codeName.MatchString(c) {
				return fmt.Errorf("observer: code key %q not allowed", c)
			}
		}
	}
	for k := range s.TierModes {
		if !validTierKey(k) {
			return fmt.Errorf("observer: tier mode key %q not allowed", k)
		}
	}
	return nil
}

// EncodeLine validates a sample and returns its single JSON line (no newline).
// It refuses a line that carries secret-like words or long hex outside the
// operator address field, so the rule holds even if a caller passes bad text.
func EncodeLine(s Sample) ([]byte, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	line, err := json.Marshal(s)
	if err != nil {
		return nil, fmt.Errorf("observer: encode sample: %w", err)
	}
	if err := CheckLine(line); err != nil {
		return nil, err
	}
	return line, nil
}

// CheckLine is the secrets check (spec 5.3): no secret-like substring, no hex run
// of 17 or more characters outside the known operator_address field, and no
// unknown field on decode.
func CheckLine(line []byte) error {
	lower := bytes.ToLower(line)
	for _, w := range secretWords {
		if bytes.Contains(lower, []byte(w)) {
			return fmt.Errorf("observer: line contains secret-like word %q", w)
		}
	}
	var generic map[string]any
	if err := json.Unmarshal(line, &generic); err != nil {
		return fmt.Errorf("observer: line is not JSON: %w", err)
	}
	if err := walkHex(generic, ""); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.DisallowUnknownFields()
	var s Sample
	if err := dec.Decode(&s); err != nil {
		return fmt.Errorf("observer: closed schema: %w", err)
	}
	return nil
}

func walkHex(v any, key string) error {
	switch t := v.(type) {
	case map[string]any:
		for k, child := range t {
			if err := walkHex(child, k); err != nil {
				return err
			}
		}
	case []any:
		for _, child := range t {
			if err := walkHex(child, key); err != nil {
				return err
			}
		}
	case string:
		if key != "operator_address" && hexRun.MatchString(t) {
			return fmt.Errorf("observer: long hex value under %q", key)
		}
	}
	return nil
}

// FlattenCounts turns one sample's counters into keyed values so the window can
// keep monotonic per-process deltas (spec 5.4). Keys: "issued|T1", "verified|T1",
// "refusal|T1|code", "verify_failure|T1|code".
func FlattenCounts(s Sample) map[string]uint64 {
	out := map[string]uint64{}
	for _, t := range append(append([]string{}, Tiers...), UnknownTier) {
		out["issued|"+t] = s.IssuedByTier[t]
		out["verified|"+t] = s.VerifiedByTier[t]
		for c, n := range s.RefusalsByTier[t] {
			out["refusal|"+t+"|"+c] = n
		}
		for c, n := range s.VerifyFailuresByTier[t] {
			out["verify_failure|"+t+"|"+c] = n
		}
	}
	return out
}

// FalseRejections counts the events that are false rejections (spec 5.2): a
// self-verify failure on the node's own record, or any refusal of the observer's
// own self-probe. Caller refusals are never counted here. Unknown tiers are ignored.
func FalseRejections(events []Event) map[string]uint64 {
	out := map[string]uint64{}
	for _, e := range events {
		if e.Tier != "T1" && e.Tier != "T2" && e.Tier != "T3" {
			continue
		}
		switch {
		case e.ReasonClass == SelfVerifyFailed:
			out[e.Tier]++
		case e.CallerClass == SoakProbeCaller && e.Code != "":
			out[e.Tier]++
		}
	}
	return out
}

// ProbeEvidence counts the observer's own self-probe events per tier, whether the
// probe was accepted or refused. A tier with no probe evidence cannot pass (rev4).
func ProbeEvidence(events []Event) map[string]uint64 {
	out := map[string]uint64{}
	for _, e := range events {
		if e.Tier != "T1" && e.Tier != "T2" && e.Tier != "T3" {
			continue
		}
		if e.CallerClass == SoakProbeCaller {
			out[e.Tier]++
		}
	}
	return out
}

// PassTier is the pass rule: clean run at target and zero false rejections (spec 5.3).
// Degraded time, anchor errors and enforce requests are checked separately by Assess.
func PassTier(cleanDays, targetDays float64, falseRejections uint64) bool {
	return cleanDays >= targetDays && falseRejections == 0
}

// TierSummary is one tier's derived data set (spec 5.3).
type TierSummary struct {
	Requested       string            `json:"requested"`
	Effective       string            `json:"effective"`
	Issued          uint64            `json:"issued"`
	Verified        uint64            `json:"verified"`
	VerifyFailures  map[string]uint64 `json:"verify_failures"`
	Refusals        map[string]uint64 `json:"refusals"`
	FalseRejections uint64            `json:"false_rejections"`
	ProbeEvents     uint64            `json:"probe_events"`
	CleanDays       float64           `json:"clean_days"`
	SoakTargetDays  float64           `json:"soak_target_days"`
	Pass            bool              `json:"pass"`
}

// Summary is <window_id>.summary.json, regenerated on each sample and on close.
type Summary struct {
	Schema              string                 `json:"schema"`
	WindowID            string                 `json:"window_id"`
	Started             string                 `json:"started"`
	Ended               *string                `json:"ended"`
	ElapsedDays         float64                `json:"elapsed_days"`
	Tiers               map[string]TierSummary `json:"tiers"`
	T1DifficultyBits    *uint64                `json:"t1_difficulty_bits"`
	T1DifficultySource  *string                `json:"t1_difficulty_source"`
	EnforceRequestedAny bool                   `json:"enforce_requested_any"`
	MetricsSnapshot     map[string]float64     `json:"metrics_snapshot"`
	Notes               []string               `json:"notes"`
}

// ChecklistItem is one runbook section 6 item in the readiness file.
type ChecklistItem struct {
	Item string `json:"item"`
	Met  bool   `json:"met"`
}

// Readiness is <window_id>.readiness.json. It is a recommendation for the owner,
// never a flip: it does not touch authority.mode* (spec 5.3).
type Readiness struct {
	Schema         string          `json:"schema"`
	WindowID       string          `json:"window_id"`
	Generated      string          `json:"generated"`
	Checklist      []ChecklistItem `json:"checklist"`
	Recommendation string          `json:"recommendation"`
}

// Conditions are the NOT_READY inputs of spec 5.4 for one tier.
type Conditions struct {
	DegradedOver1h   bool
	AnchorErrOver1h  bool
	EnforceRequested bool
	OwnerApproved    bool // owner_approval.json names this tier
}

// AssessTier applies spec 5.4 to one tier. t1Ready gates T2 and T3: a tier cannot be
// READY_FOR_OWNER until T1 is. difficultySet is whether t1_difficulty_bits is set.
func AssessTier(tier string, tr TierSummary, c Conditions, difficultySet, checklistMet, t1Ready bool) Assessment {
	switch {
	case tr.FalseRejections > 0,
		c.DegradedOver1h,
		c.AnchorErrOver1h,
		c.EnforceRequested && !c.OwnerApproved:
		return NotReady
	case tr.CleanDays < tr.SoakTargetDays:
		return SoakRunning
	case tier != "T1" && !t1Ready:
		return SoakRunning
	case tr.Pass && difficultySet && checklistMet:
		return ReadyForOwner
	default:
		return SoakRunning
	}
}

// BuildReadiness returns the readiness document only when every tier passes, the
// difficulty is set, the checklist is fully met, and no tier is NOT_READY. Otherwise
// it returns nil and the caller writes nothing (spec 5.3, 5.4).
func BuildReadiness(sum Summary, verdicts map[string]Assessment, checklist []ChecklistItem, generated time.Time) *Readiness {
	if sum.T1DifficultyBits == nil {
		return nil
	}
	allMet := len(checklist) > 0
	for _, c := range checklist {
		if !c.Met {
			allMet = false
		}
	}
	if !allMet {
		return nil
	}
	for _, t := range Tiers {
		tr, ok := sum.Tiers[t]
		if !ok || !tr.Pass || verdicts[t] == NotReady {
			return nil
		}
	}
	return &Readiness{
		Schema:         SchemaReadiness,
		WindowID:       sum.WindowID,
		Generated:      generated.UTC().Format(time.RFC3339),
		Checklist:      checklist,
		Recommendation: "owner review; this file does not change authority.mode*",
	}
}

// SortedKeys returns the keys of a count map in order, for stable documents.
func SortedKeys(m map[string]uint64) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// HasSecretWord reports whether free text carries a secret-like word. The adapter
// uses it to redact degraded reasons before they reach a sample.
func HasSecretWord(s string) bool {
	lower := strings.ToLower(s)
	for _, w := range secretWords {
		if strings.Contains(lower, w) {
			return true
		}
	}
	return false
}
