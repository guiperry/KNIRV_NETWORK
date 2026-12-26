package drq

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
)

// Fakes only: no daemon, no database. The compiler and validator record what
// they were called with so the tests can assert on the compile call itself.

type wfCompileCall struct {
	clusterID string
	dataset   []ULoRADatasetRecord
	targets   []ULoRATargetModel
	prov      ULoRAProvenance
}

type wfCompiler struct {
	calls  []wfCompileCall
	result *ULoRACompileResult
	err    error
}

func (c *wfCompiler) CompileCluster(_ context.Context, clusterID string, dataset []ULoRADatasetRecord, targets []ULoRATargetModel, prov ULoRAProvenance) (*ULoRACompileResult, error) {
	c.calls = append(c.calls, wfCompileCall{clusterID: clusterID, dataset: dataset, targets: targets, prov: prov})
	if c.err != nil {
		return nil, c.err
	}
	return c.result, nil
}

type wfValidator struct {
	calls   int
	cluster *ErrorCluster
	err     error
}

func (v *wfValidator) ValidateBundle(_ context.Context, cluster *ErrorCluster, _ *ULoRACompileResult, _ []ULoRADatasetRecord) error {
	v.calls++
	v.cluster = cluster
	return v.err
}

func wfSkill(id string, errs ...string) *MintedSkill {
	return &MintedSkill{ID: id, Creator: "creator-" + id, ResolvesErrors: errs}
}

// memberSets returns each workflow's member list joined by "," so tests can
// compare membership without depending on the hash-derived IDs.
func memberSets(workflows []WorkflowNode) []string {
	out := make([]string, 0, len(workflows))
	for _, wf := range workflows {
		out = append(out, strings.Join(wf.SkillIDs, ","))
	}
	return out
}

func TestClusterSkillsIntoWorkflowsEmptyAndSingle(t *testing.T) {
	if got := ClusterSkillsIntoWorkflows(nil); len(got) != 0 {
		t.Fatalf("nil input must give no workflows, got %+v", got)
	}
	if got := ClusterSkillsIntoWorkflows([]*MintedSkill{nil}); len(got) != 0 {
		t.Fatalf("a nil skill must give no workflows, got %+v", got)
	}
	if got := ClusterSkillsIntoWorkflows([]*MintedSkill{wfSkill("a", "e1")}); len(got) != 0 {
		t.Fatalf("a single skill must not form a workflow, got %+v", got)
	}
	if got := ClusterSkillsIntoWorkflows([]*MintedSkill{wfSkill("a", "e1"), wfSkill("b", "e2")}); len(got) != 0 {
		t.Fatalf("two skills with no shared error must not form a workflow, got %+v", got)
	}
}

func TestClusterSkillsIntoWorkflowsGroupsLinkedSkills(t *testing.T) {
	skills := []*MintedSkill{
		wfSkill("A", "e1", "e2"),
		wfSkill("B", "e2"),
		wfSkill("C", "e3"),
		wfSkill("D", "e3", "e4"),
		wfSkill("E", "e9"),
	}
	got := ClusterSkillsIntoWorkflows(skills)

	want := []string{"A,B", "C,D"}
	gotSets := memberSets(got)
	if len(gotSets) != len(want) {
		t.Fatalf("want %d workflows %v, got %d: %v", len(want), want, len(gotSets), gotSets)
	}
	seen := map[string]bool{}
	for _, s := range gotSets {
		seen[s] = true
	}
	for _, w := range want {
		if !seen[w] {
			t.Fatalf("missing workflow with members %q; got %v", w, gotSets)
		}
	}
	for _, wf := range got {
		if strings.Contains(strings.Join(wf.SkillIDs, ","), "E") {
			t.Fatalf("singleton skill E must not be in any workflow, got %+v", wf)
		}
		if wf.ID == "" || !strings.HasPrefix(wf.ID, workflowIDPrefix) {
			t.Fatalf("workflow ID %q lacks the %q prefix", wf.ID, workflowIDPrefix)
		}
		if len(wf.SkillIDs) < workflowMinSkills {
			t.Fatalf("workflow %s has %d skill(s), want at least %d", wf.ID, len(wf.SkillIDs), workflowMinSkills)
		}
	}
	for _, wf := range got {
		if wf.SkillIDs[0] == "A" && !reflect.DeepEqual(wf.ResolvedErrorIDs, []string{"e1", "e2"}) {
			t.Fatalf("workflow {A,B} resolves %v, want [e1 e2]", wf.ResolvedErrorIDs)
		}
	}
}

// Links are transitive: A and C share nothing directly, but both share an error
// with B, so all three form one workflow.
func TestClusterSkillsIntoWorkflowsLinksTransitively(t *testing.T) {
	got := ClusterSkillsIntoWorkflows([]*MintedSkill{
		wfSkill("A", "e1"),
		wfSkill("B", "e1", "e2"),
		wfSkill("C", "e2"),
	})
	sets := memberSets(got)
	if len(sets) != 1 || sets[0] != "A,B,C" {
		t.Fatalf("want one workflow {A,B,C}, got %v", sets)
	}
}

func TestClusterSkillsIntoWorkflowsIsOrderIndependent(t *testing.T) {
	forward := []*MintedSkill{
		wfSkill("A", "e1", "e2"),
		wfSkill("B", "e2"),
		wfSkill("C", "e3"),
		wfSkill("D", "e3"),
		wfSkill("E", "e9"),
	}
	reversed := make([]*MintedSkill, len(forward))
	for i, s := range forward {
		reversed[len(forward)-1-i] = s
	}
	want := ClusterSkillsIntoWorkflows(forward)
	for i := 0; i < 20; i++ {
		if got := ClusterSkillsIntoWorkflows(reversed); !reflect.DeepEqual(got, want) {
			t.Fatalf("reversed input changed the result:\nwant %+v\ngot  %+v", want, got)
		}
	}

	// A duplicate of an identical skill must not change the result either.
	withDup := append([]*MintedSkill{wfSkill("A", "e1", "e2")}, forward...)
	if got := ClusterSkillsIntoWorkflows(withDup); !reflect.DeepEqual(got, want) {
		t.Fatalf("a duplicate skill changed the result:\nwant %+v\ngot  %+v", want, got)
	}
}

func TestWorkflowIDIsDerivedFromMembers(t *testing.T) {
	a := ClusterSkillsIntoWorkflows([]*MintedSkill{wfSkill("A", "e1"), wfSkill("B", "e1")})
	b := ClusterSkillsIntoWorkflows([]*MintedSkill{wfSkill("B", "e1"), wfSkill("A", "e1")})
	c := ClusterSkillsIntoWorkflows([]*MintedSkill{wfSkill("A", "e1"), wfSkill("C", "e1")})
	if len(a) != 1 || len(b) != 1 || len(c) != 1 {
		t.Fatalf("each input must give one workflow; got %d, %d, %d", len(a), len(b), len(c))
	}
	if a[0].ID != b[0].ID {
		t.Fatalf("the same members must give the same ID: %s vs %s", a[0].ID, b[0].ID)
	}
	if a[0].ID == c[0].ID {
		t.Fatalf("different members must give different IDs: both %s", a[0].ID)
	}
}

func wfTargetSpecs() map[string]ULoRATargetModel {
	qwen := completeSpec()
	qwen.Family = "qwen"
	qwen.ParamCount = "7.61b"
	return map[string]ULoRATargetModel{
		"llama-8b": completeSpec(),
		"qwen-7b":  qwen,
	}
}

func wfDataset() []ULoRADatasetRecord {
	return []ULoRADatasetRecord{
		{Context: "c1", CorrectedCompletion: "f1", TargetModel: "qwen-7b"},
		{Context: "c2", CorrectedCompletion: "f2", TargetModel: "llama-8b"},
		{Context: "c3", CorrectedCompletion: "f3", TargetModel: "llama-8b"},
	}
}

func wfWorkflow() WorkflowNode {
	return WorkflowNode{
		ID:               "workflow-test",
		SkillIDs:         []string{"A", "B"},
		ResolvedErrorIDs: []string{"e1", "e2"},
	}
}

func wfProtocol(compiler ULoRACompiler, validator BundleValidator) *SkillMintingProtocol {
	return NewSkillMintingProtocol(SkillMintingDeps{
		Compiler:     compiler,
		Validator:    validator,
		TargetModels: wfTargetSpecs(),
	})
}

func TestCompileWorkflowAdapterCallsCompilerWithTargets(t *testing.T) {
	compiled := &ULoRACompileResult{BundleID: "b", ContentHash: "h", ManifestPath: "m", WeightsPath: "w"}
	compiler := &wfCompiler{result: compiled}
	validator := &wfValidator{}
	wf := wfWorkflow()

	got, err := wfProtocol(compiler, validator).CompileWorkflowAdapter(context.Background(), wf, wfDataset())
	if err != nil {
		t.Fatalf("compile must succeed, got: %v", err)
	}
	if got != compiled {
		t.Fatalf("the compiler's result must be returned unchanged")
	}
	if len(compiler.calls) != 1 {
		t.Fatalf("compiler must be called exactly once, got %d", len(compiler.calls))
	}
	call := compiler.calls[0]
	if call.clusterID != wf.ID {
		t.Fatalf("cluster ID = %q, want the workflow ID %q", call.clusterID, wf.ID)
	}
	if len(call.targets) != 2 || call.targets[0].Family != "llama" || call.targets[1].Family != "qwen" {
		t.Fatalf("targets must be the two corpus models sorted by name (llama, qwen), got %+v", call.targets)
	}
	if call.targets[1].ParamCount != "7.61b" {
		t.Fatalf("qwen target lost its spec: %+v", call.targets[1])
	}
	if call.prov.SourceID != wf.ID {
		t.Fatalf("provenance source = %q, want %q", call.prov.SourceID, wf.ID)
	}
	if !reflect.DeepEqual(call.prov.SourceDatasetIDs, []string{"A", "B"}) {
		t.Fatalf("provenance dataset IDs = %v, want the member skills [A B]", call.prov.SourceDatasetIDs)
	}
	if len(call.dataset) != 3 {
		t.Fatalf("compiler got %d records, want 3", len(call.dataset))
	}
	if validator.calls != 1 {
		t.Fatalf("validation gate must run once, ran %d times", validator.calls)
	}
	if validator.cluster == nil || validator.cluster.ClusterID != wf.ID {
		t.Fatalf("validator must be given the workflow ID, got %+v", validator.cluster)
	}
}

func TestCompileWorkflowAdapterSurfacesCompileError(t *testing.T) {
	compiler := &wfCompiler{err: errors.New("boom from ulorad")}
	validator := &wfValidator{}

	_, err := wfProtocol(compiler, validator).CompileWorkflowAdapter(context.Background(), wfWorkflow(), wfDataset())
	if err == nil || !strings.Contains(err.Error(), "boom from ulorad") {
		t.Fatalf("the compile error must be returned, got: %v", err)
	}
	if validator.calls != 0 {
		t.Fatalf("a failed compile must not reach validation, validator ran %d times", validator.calls)
	}
}

func TestCompileWorkflowAdapterSurfacesValidatorError(t *testing.T) {
	compiler := &wfCompiler{result: &ULoRACompileResult{ContentHash: "h"}}
	validator := &wfValidator{err: errors.New("verdict refused")}

	got, err := wfProtocol(compiler, validator).CompileWorkflowAdapter(context.Background(), wfWorkflow(), wfDataset())
	if err == nil || !strings.Contains(err.Error(), "verdict refused") {
		t.Fatalf("the validator error must be returned, got: %v", err)
	}
	if got != nil {
		t.Fatalf("a refused bundle must not be returned")
	}
}

// A bad param_count must fail in KNIRVGRAPH, before the compiler sees anything.
func TestCompileWorkflowAdapterRefusesUnsetParamCountBeforeCompile(t *testing.T) {
	compiler := &wfCompiler{result: &ULoRACompileResult{ContentHash: "h"}}
	validator := &wfValidator{}
	proto := NewSkillMintingProtocol(SkillMintingDeps{
		Compiler:  compiler,
		Validator: validator,
		TargetModels: map[string]ULoRATargetModel{
			"llama-8b": func() ULoRATargetModel { s := completeSpec(); s.ParamCount = ""; return s }(),
		},
	})
	dataset := []ULoRADatasetRecord{{Context: "c", CorrectedCompletion: "f", TargetModel: "llama-8b"}}

	_, err := proto.CompileWorkflowAdapter(context.Background(), wfWorkflow(), dataset)
	if err == nil || !strings.Contains(err.Error(), "param_count") {
		t.Fatalf("an unset param_count must be refused naming the field, got: %v", err)
	}
	if len(compiler.calls) != 0 {
		t.Fatalf("the compiler must not be called for an invalid spec, got %d call(s)", len(compiler.calls))
	}
}

func TestCompileWorkflowAdapterRequiresCompilerAndValidator(t *testing.T) {
	_, err := NewSkillMintingProtocol(SkillMintingDeps{Validator: &wfValidator{}, TargetModels: wfTargetSpecs()}).
		CompileWorkflowAdapter(context.Background(), wfWorkflow(), wfDataset())
	if !errors.Is(err, ErrULoRACompilerUnavailable) {
		t.Fatalf("no compiler must give ErrULoRACompilerUnavailable, got: %v", err)
	}

	compiler := &wfCompiler{result: &ULoRACompileResult{ContentHash: "h"}}
	_, err = NewSkillMintingProtocol(SkillMintingDeps{Compiler: compiler, TargetModels: wfTargetSpecs()}).
		CompileWorkflowAdapter(context.Background(), wfWorkflow(), wfDataset())
	if !errors.Is(err, ErrDVEValidationUnavailable) {
		t.Fatalf("no validator must give ErrDVEValidationUnavailable, got: %v", err)
	}
	if len(compiler.calls) != 0 {
		t.Fatalf("with no validator the compiler must not run, got %d call(s)", len(compiler.calls))
	}
}

func TestCompileWorkflowAdapterRefusesSingleSkillAndEmptyCorpus(t *testing.T) {
	compiler := &wfCompiler{result: &ULoRACompileResult{ContentHash: "h"}}
	proto := wfProtocol(compiler, &wfValidator{})

	single := WorkflowNode{ID: "workflow-one", SkillIDs: []string{"A"}}
	if _, err := proto.CompileWorkflowAdapter(context.Background(), single, wfDataset()); err == nil {
		t.Fatal("a one-skill workflow must not compile")
	}
	if _, err := proto.CompileWorkflowAdapter(context.Background(), wfWorkflow(), nil); err == nil {
		t.Fatal("an empty corpus must not compile")
	}
	if len(compiler.calls) != 0 {
		t.Fatalf("refused workflows must not reach the compiler, got %d call(s)", len(compiler.calls))
	}
}

func TestTargetModelParamCountIsValidated(t *testing.T) {
	valid := []string{"8b", "7.61b", "35b-a3b", "v3", "238960128"}
	for _, pc := range valid {
		spec := completeSpec()
		spec.ParamCount = pc
		if err := spec.validate(); err != nil {
			t.Fatalf("param_count %q must be accepted, got: %v", pc, err)
		}
	}
	invalid := []string{"", "   ", "0", "0b", "0.0B", "-1", "-7b"}
	for _, pc := range invalid {
		spec := completeSpec()
		spec.ParamCount = pc
		if err := spec.validate(); err == nil {
			t.Fatalf("param_count %q must be refused", pc)
		}
	}
}

// The workflow ID is the prefix plus exactly 16 lowercase hex digits (8 bytes
// of SHA-256). Pin the width so a shorter or longer hash is caught.
func TestWorkflowIDHasPrefixAndSixteenHexDigits(t *testing.T) {
	got := ClusterSkillsIntoWorkflows([]*MintedSkill{wfSkill("A", "e1"), wfSkill("B", "e1")})
	if len(got) != 1 {
		t.Fatalf("two linked skills must give one workflow, got %d", len(got))
	}
	id := got[0].ID
	suffix := strings.TrimPrefix(id, workflowIDPrefix)
	if !strings.HasPrefix(id, workflowIDPrefix) || len(suffix) != 16 {
		t.Fatalf("workflow ID %q must be %q plus 16 hex digits", id, workflowIDPrefix)
	}
	for _, r := range suffix {
		if !strings.ContainsRune("0123456789abcdef", r) {
			t.Fatalf("workflow ID %q has a non-hex digit %q", id, r)
		}
	}
}

// The cluster path never yields an empty ID, so this calls the compile entry
// point directly. A blank ID must be refused before the compiler or validator
// runs.
func TestCompileWorkflowAdapterRefusesEmptyWorkflowID(t *testing.T) {
	for _, id := range []string{"", "   "} {
		compiler := &wfCompiler{result: &ULoRACompileResult{ContentHash: "h"}}
		validator := &wfValidator{}
		wf := wfWorkflow()
		wf.ID = id
		_, err := wfProtocol(compiler, validator).CompileWorkflowAdapter(context.Background(), wf, wfDataset())
		if err == nil || !strings.Contains(err.Error(), "workflow id is required") {
			t.Fatalf("blank workflow ID %q must be refused, got: %v", id, err)
		}
		if len(compiler.calls) != 0 || validator.calls != 0 {
			t.Fatalf("blank workflow ID %q reached compile (%d) or validate (%d)", id, len(compiler.calls), validator.calls)
		}
	}
}
