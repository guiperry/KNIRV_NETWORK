// Package supervision provides a bounded, policy-scoped retrieval adviser.
package supervision

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"sort"
	"strings"
	"time"

	"knirvmodels/pkg/embeddings"
	"knirvmodels/pkg/hashing/schema"
	"knirvmodels/pkg/hashing/supervision/admission"
)

const (
	FormatVersion              = 2
	DefaultK                   = 5
	DefaultSimilarityThreshold = float32(.15)
	DefaultConflictThreshold   = float32(.4)
	DefaultMinConsensus        = float32(.51)
)

type EmbeddingFunc func(string) []float32
type IndexEntry struct {
	EpisodeID         string    `json:"episode_id"`
	Embedding         []float32 `json:"embedding"`
	RecommendedAction string    `json:"recommended_action"`
	NextPhase         string    `json:"next_phase"`
	Risk              string    `json:"risk"`
	PolicyIDs         []string  `json:"policy_ids"`
	RequiredEvidence  []string  `json:"required_evidence"`
	Intent            string    `json:"intent"`
	OutcomeVerified   bool      `json:"outcome_verified"`
	CreatedAt         time.Time `json:"created_at"`
	// T-266 K1. All omitempty: an index built before K1 has none of them and is read exactly as before
	// (every entry gold or none, no precedent). Class is set from admission.Classify, there is no local
	// rule; OutcomeVerified keeps meaning "gold" for JSON compatibility. The owner's note is NOT here.
	Class          string `json:"class,omitempty"`
	HumanAction    string `json:"human_action,omitempty"`
	HumanNextPhase string `json:"human_next_phase,omitempty"`
	// Partition is the (Stem, Cortex) partition the entry belongs to; SharedOptIn says its owner opted
	// in to the shared HEAD. A contrast entry of another partition is never a precedent without opt-in.
	Partition   string `json:"partition,omitempty"`
	SharedOptIn bool   `json:"shared_opt_in,omitempty"`
}
type Index struct {
	Version           int          `json:"version"`
	EmbedderID        string       `json:"embedder_id"`
	Dimensions        int          `json:"dimensions"`
	DatasetManifestID string       `json:"dataset_manifest_id"`
	PolicyBundleHash  string       `json:"policy_bundle_hash"`
	Entries           []IndexEntry `json:"entries"`
}

func NewIndex(embedder string, dims int) *Index {
	return &Index{Version: FormatVersion, EmbedderID: embedder, Dimensions: dims, Entries: []IndexEntry{}}
}

// AddOptions are the K1 inputs of an index entry that the episode alone cannot give.
type AddOptions struct {
	// Confirmation is the verified owner confirmation of this episode, or nil. With nil the entry is
	// the legacy one (OutcomeVerified from the v2 compat rule, no Class): no contrast can exist without
	// a confirmation, and nothing changes for a caller that never passes one.
	Confirmation *admission.Confirmation
	// Partition and SharedOptIn are copied to the entry (see IndexEntry).
	Partition   string
	SharedOptIn bool
}

func (idx *Index) Add(ep *schema.SupervisionEpisode, embed EmbeddingFunc) error {
	return idx.AddWith(ep, embed, AddOptions{})
}

// AddWith adds an episode with the K1 options.
func (idx *Index) AddWith(ep *schema.SupervisionEpisode, embed EmbeddingFunc, opts AddOptions) error {
	if err := ep.Validate(); err != nil {
		return err
	}
	if err := ep.VerifyEpisodeID(); err != nil {
		return err
	}
	if embed == nil {
		return fmt.Errorf("embedding function is required")
	}
	v := embed(CanonicalRender(ep))
	if len(v) != idx.Dimensions {
		return fmt.Errorf("embedding dimensions = %d, want %d", len(v), idx.Dimensions)
	}
	req := make([]string, len(ep.Decision.RequiredEvidence))
	for i, e := range ep.Decision.RequiredEvidence {
		req[i] = string(e)
	}
	pol := make([]string, len(ep.PolicyContext))
	for i, p := range ep.PolicyContext {
		pol[i] = p.ID
	}
	entry := IndexEntry{EpisodeID: ep.EpisodeID, Embedding: v, RecommendedAction: ep.Decision.RecommendedAction, NextPhase: string(ep.Decision.NextPhase), Risk: string(ep.Task.Risk), PolicyIDs: pol, RequiredEvidence: req, Intent: string(ep.Task.Intent), OutcomeVerified: admission.Admissible(ep.Outcome), CreatedAt: ep.Provenance.CreatedAt, Partition: opts.Partition, SharedOptIn: opts.SharedOptIn}
	if opts.Confirmation != nil {
		class, _ := admission.Classify(admission.Input{Outcome: ep.Outcome, Confirmation: opts.Confirmation})
		entry.Class = string(class)
		entry.OutcomeVerified = class == admission.ClassGold
		if class == admission.ClassContrast {
			entry.HumanAction = ep.Outcome.Override.HumanAction
			entry.HumanNextPhase = ep.Outcome.Override.HumanNextPhase
		}
	}
	idx.Entries = append(idx.Entries, entry)
	return nil
}
func (idx *Index) Save(path string) error {
	if err := idx.Validate(); err != nil {
		return err
	}
	b, err := json.MarshalIndent(idx, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0640)
}
func LoadIndex(path string) (*Index, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var idx Index
	if err := json.Unmarshal(b, &idx); err != nil {
		return nil, err
	}
	if err := idx.Validate(); err != nil {
		return nil, err
	}
	return &idx, nil
}
func (idx *Index) Validate() error {
	if idx.Version != FormatVersion || idx.Dimensions <= 0 || idx.EmbedderID == "" || idx.DatasetManifestID == "" || idx.PolicyBundleHash == "" {
		return fmt.Errorf("invalid supervision index metadata")
	}
	seen := map[string]bool{}
	for _, e := range idx.Entries {
		if e.EpisodeID == "" || seen[e.EpisodeID] || len(e.Embedding) != idx.Dimensions {
			return fmt.Errorf("invalid index entry")
		}
		seen[e.EpisodeID] = true
		for _, n := range e.Embedding {
			if math.IsNaN(float64(n)) || math.IsInf(float64(n), 0) {
				return fmt.Errorf("non-finite embedding")
			}
		}
	}
	return nil
}

type RetrievalConfig struct {
	K                                                    int
	SimilarityThreshold, ConflictThreshold, MinConsensus float32
	// Partition is the (Stem, Cortex) partition this retriever serves. A contrast entry of another
	// partition is a precedent only when its SharedOptIn is set (T-266 K1, OQ-4 / T-267).
	Partition string
}

func DefaultRetrievalConfig() *RetrievalConfig {
	return &RetrievalConfig{K: DefaultK, SimilarityThreshold: DefaultSimilarityThreshold, ConflictThreshold: DefaultConflictThreshold, MinConsensus: DefaultMinConsensus}
}

type RankResult struct {
	Entry      IndexEntry `json:"entry"`
	Similarity float32    `json:"similarity"`
}
type RankedResults []RankResult

func (r RankedResults) Len() int { return len(r) }
func (r RankedResults) Less(i, j int) bool {
	if r[i].Similarity == r[j].Similarity {
		return r[i].Entry.EpisodeID < r[j].Entry.EpisodeID
	}
	return r[i].Similarity > r[j].Similarity
}
func (r RankedResults) Swap(i, j int) { r[i], r[j] = r[j], r[i] }
func (r RankedResults) TopK(k int) RankedResults {
	if k <= 0 {
		return nil
	}
	if len(r) <= k {
		return r
	}
	return r[:k]
}
func (idx *Index) Query(v []float32) (RankedResults, error) {
	if len(v) != idx.Dimensions {
		return nil, fmt.Errorf("query embedding dimensions = %d, want %d", len(v), idx.Dimensions)
	}
	out := make(RankedResults, 0, len(idx.Entries))
	for _, e := range idx.Entries {
		out = append(out, RankResult{e, embeddings.CosineSimilarity(v, e.Embedding)})
	}
	sort.Sort(out)
	return out, nil
}

type SuperviseContext struct {
	CurrentPhase     string               `json:"current_phase"`
	RemainingBudget  map[string]int       `json:"remaining_budget"`
	PolicyBundleHash string               `json:"policy_bundle_hash"`
	PolicyRefs       []schema.PolicyRef   `json:"policy_refs"`
	EvidenceSummary  []schema.EvidenceRef `json:"evidence_summary"`
	TaskSummary      schema.TaskInfo      `json:"task_summary"`
}
type SupervisorAdvice struct {
	RecommendedAction string   `json:"recommended_action"`
	NextPhase         string   `json:"next_phase"`
	MissingEvidence   []string `json:"missing_evidence,omitempty"`
	PolicyReferences  []string `json:"policy_references,omitempty"`
	Confidence        float32  `json:"confidence"`
	Abstain           bool     `json:"abstain"`
	AbstainReason     string   `json:"abstain_reason,omitempty"`
	// OwnerPrecedent and SuppressedAction are set when the advice was stepped back because the owner
	// overrode the voted action in a similar context (T-266 K1, OQ-10 A). The owner's note never is.
	OwnerPrecedent      *OwnerPrecedent `json:"owner_precedent,omitempty"`
	SuppressedAction    string          `json:"suppressed_action,omitempty"`
	RetrievalRefs       []string        `json:"retrieval_refs,omitempty"`
	ModelVersion        string          `json:"model_version"`
	DatasetManifestHash string          `json:"dataset_manifest_hash"`
	PolicyBundleHash    string          `json:"policy_bundle_hash"`
}

// OwnerPrecedent is what the owner did instead in the most similar past override of the voted action.
type OwnerPrecedent struct {
	HumanAction    string  `json:"human_action"`
	HumanNextPhase string  `json:"human_next_phase"`
	EpisodeID      string  `json:"episode_id"`
	Similarity     float32 `json:"similarity"`
}

// OwnerOverrodeReason is the abstain reason of a stepped-back advice.
const OwnerOverrodeReason = "owner overrode this action in a similar context"

type Retriever interface {
	Advise(SuperviseContext) (SupervisorAdvice, error)
}
type SemanticRetriever struct {
	idx      *Index
	config   *RetrievalConfig
	embed    EmbeddingFunc
	modelVer string
}

func NewRetriever(idx *Index, embed EmbeddingFunc, modelVer string) *SemanticRetriever {
	if embed == nil {
		embed = func(s string) []float32 { return embeddings.NewDeterministicService().GetEmbedding(s) }
	}
	return &SemanticRetriever{idx: idx, config: DefaultRetrievalConfig(), embed: embed, modelVer: modelVer}
}
func RenderContext(c SuperviseContext) string {
	var b strings.Builder
	fmt.Fprintf(&b, "TASK intent=%s risk=%s request=%s STATE phase=%s budget=", c.TaskSummary.Intent, c.TaskSummary.Risk, c.TaskSummary.Request, c.CurrentPhase)
	keys := make([]string, 0, len(c.RemainingBudget))
	for k := range c.RemainingBudget {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(&b, "%s:%d ", k, c.RemainingBudget[k])
	}
	b.WriteString("POLICIES")
	for _, p := range c.PolicyRefs {
		b.WriteString(" ")
		b.WriteString(p.ID)
	}
	b.WriteString(" EVIDENCE")
	for _, e := range c.EvidenceSummary {
		b.WriteString(" ")
		b.WriteString(string(e.Class))
	}
	return b.String()
}
func CanonicalRender(ep *schema.SupervisionEpisode) string {
	return RenderContext(SuperviseContext{CurrentPhase: string(ep.StateBefore.Phase), RemainingBudget: ep.StateBefore.Budget, PolicyBundleHash: ep.Provenance.PolicyBundleHash, PolicyRefs: ep.PolicyContext, EvidenceSummary: ep.Evidence, TaskSummary: ep.Task})
}
func (r *SemanticRetriever) Advise(c SuperviseContext) (SupervisorAdvice, error) {
	if r.idx == nil {
		return r.abstain("index unavailable", c), nil
	}
	if c.CurrentPhase == "" || c.PolicyBundleHash == "" || len(c.PolicyRefs) == 0 {
		return r.abstain("incomplete state or policy context", c), nil
	}
	if c.PolicyBundleHash != r.idx.PolicyBundleHash {
		return r.abstain("index policy bundle is incompatible", c), nil
	}
	all, err := r.idx.Query(r.embed(RenderContext(c)))
	if err != nil {
		return r.abstain("retrieval error", c), err
	}
	verified := make(RankedResults, 0, len(all))
	for _, x := range all {
		if x.Entry.OutcomeVerified {
			verified = append(verified, x)
		}
	}
	top := verified.TopK(r.config.K)
	if len(top) == 0 || top[0].Similarity < r.config.SimilarityThreshold {
		return r.abstain("no sufficiently similar verified precedent", c), nil
	}
	votes := map[string]int{}
	for _, x := range top {
		votes[x.Entry.RecommendedAction]++
	}
	action, count := majority(votes)
	conflict := float32(len(top)-count) / float32(len(top))
	if conflict > r.config.ConflictThreshold {
		return r.abstain("conflicting precedents", c), nil
	}
	consensus := float32(count) / float32(len(top))
	if consensus < r.config.MinConsensus {
		return r.abstain("insufficient consensus", c), nil
	}
	// T-266 K1 (OQ-10 A): warn and step back. Only CONTRAST entries (confirmed, V and T on the human's
	// path, an Override action and next phase) whose rejected side equals the voted action, at or above
	// the vote's own similarity threshold, in this partition (or opted in to the shared HEAD), count. A
	// contrast entry never votes: the human's action is shown as a precedent, never adopted as advice.
	if prec := r.precedent(all, action); prec != nil {
		a := r.abstain(OwnerOverrodeReason, c)
		a.OwnerPrecedent = prec
		a.SuppressedAction = action
		return a, nil
	}
	return SupervisorAdvice{RecommendedAction: action, NextPhase: phase(top, action), MissingEvidence: missing(c, top), Confidence: clamp(top[0].Similarity*.6 + consensus*.4), RetrievalRefs: refs(top), ModelVersion: r.modelVer, DatasetManifestHash: r.idx.DatasetManifestID, PolicyBundleHash: r.idx.PolicyBundleHash}, nil
}

// precedent picks the most similar contrast entry that rejected the voted action; on equal similarity
// the newest entry wins, then the lower episode id (so the choice is deterministic).
func (r *SemanticRetriever) precedent(all RankedResults, voted string) *OwnerPrecedent {
	var best *RankResult
	for i := range all {
		x := &all[i]
		e := x.Entry
		if e.Class != string(admission.ClassContrast) || e.RecommendedAction != voted || x.Similarity < r.config.SimilarityThreshold {
			continue
		}
		if e.Partition != r.config.Partition && !e.SharedOptIn {
			continue
		}
		if best == nil || x.Similarity > best.Similarity ||
			(x.Similarity == best.Similarity && (e.CreatedAt.After(best.Entry.CreatedAt) ||
				(e.CreatedAt.Equal(best.Entry.CreatedAt) && e.EpisodeID < best.Entry.EpisodeID))) {
			best = x
		}
	}
	if best == nil {
		return nil
	}
	return &OwnerPrecedent{HumanAction: best.Entry.HumanAction, HumanNextPhase: best.Entry.HumanNextPhase, EpisodeID: best.Entry.EpisodeID, Similarity: best.Similarity}
}

func (r *SemanticRetriever) abstain(reason string, c SuperviseContext) SupervisorAdvice {
	id := ""
	if r.idx != nil {
		id = r.idx.DatasetManifestID
	}
	return SupervisorAdvice{Abstain: true, AbstainReason: reason, ModelVersion: r.modelVer, DatasetManifestHash: id, PolicyBundleHash: c.PolicyBundleHash}
}
func majority(v map[string]int) (string, int) {
	keys := make([]string, 0, len(v))
	for k := range v {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	best, n := "", 0
	for _, k := range keys {
		if v[k] > n {
			best, n = k, v[k]
		}
	}
	return best, n
}
func phase(rs RankedResults, a string) string {
	for _, r := range rs {
		if r.Entry.RecommendedAction == a {
			return r.Entry.NextPhase
		}
	}
	return ""
}
func refs(rs RankedResults) []string {
	o := make([]string, len(rs))
	for i, r := range rs {
		o[i] = r.Entry.EpisodeID
	}
	return o
}
func missing(c SuperviseContext, rs RankedResults) []string {
	present := map[string]bool{}
	for _, e := range c.EvidenceSummary {
		present[string(e.Class)] = true
	}
	m := map[string]bool{}
	for _, r := range rs {
		for _, e := range r.Entry.RequiredEvidence {
			if !present[e] {
				m[e] = true
			}
		}
	}
	o := make([]string, 0, len(m))
	for k := range m {
		o = append(o, k)
	}
	sort.Strings(o)
	return o
}
func clamp(v float32) float32 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}
func BuildIndexForManifest(eps []schema.SupervisionEpisode, m *schema.DatasetManifest, embed EmbeddingFunc) (*Index, error) {
	if m == nil {
		return nil, fmt.Errorf("manifest is required")
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	if err := m.VerifyManifestID(); err != nil {
		return nil, err
	}
	idx := NewIndex(m.EmbeddingModel, m.EmbeddingDims)
	idx.DatasetManifestID = m.ManifestID
	idx.PolicyBundleHash = m.PolicyBundleHash
	for i := range eps {
		if err := idx.Add(&eps[i], embed); err != nil {
			return nil, err
		}
	}
	return idx, nil
}
