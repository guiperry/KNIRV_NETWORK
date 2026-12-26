package drq

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// Workflow clustering and the Solution Adapter compile step (U-F(b)).
//
// The hierarchy is ErrorNode -> Skill -> Workflow -> Solution Adapter -> Solution
// (pendingImplementations/models_migration.md §7.7.2). A WorkflowNode is a
// converged cluster of developed SkillNodes. This file defines how skills are
// grouped into workflows and how a workflow's corpus is compiled into a
// Solution Adapter through the same ULoRACompiler port and BundleValidator gate
// that the cluster mint uses. Registering the adapter pointer on KNIRVCHAIN is
// U-F(c) and is not done here.

// workflowMinSkills is the smallest group that forms a workflow. A single skill
// stays a Skill.
const workflowMinSkills = 2

// workflowIDPrefix prefixes every WorkflowNode ID.
const workflowIDPrefix = "workflow-"

// WorkflowNode is a converged cluster of developed SkillNodes.
type WorkflowNode struct {
	// ID is derived from the member set (see workflowIDFor), so the same members
	// always produce the same ID.
	ID string
	// SkillIDs are the member skill IDs, sorted.
	SkillIDs []string
	// ResolvedErrorIDs is the sorted, de-duplicated union of the members'
	// ResolvesErrors.
	ResolvedErrorIDs []string
}

// ClusterSkillsIntoWorkflows groups SkillNodes into WorkflowNodes.
//
// Rule: two skills are linked when they resolve at least one common error ID,
// and links are transitive. A workflow is a connected component of that link
// graph with at least workflowMinSkills members. A skill in a singleton
// component forms no workflow and does not appear in the result. This is an
// exact-overlap rule, not a similarity threshold, so it needs no embedding.
//
// The result does not depend on input order. Nil skills and skills with an
// empty ID are ignored. A skill ID that appears more than once is merged: its
// ResolvesErrors are unioned. Members are sorted, and workflows are ordered by
// ID.
func ClusterSkillsIntoWorkflows(skills []*MintedSkill) []WorkflowNode {
	resolves := make(map[string]map[string]struct{})
	for _, skill := range skills {
		if skill == nil {
			continue
		}
		id := strings.TrimSpace(skill.ID)
		if id == "" {
			continue
		}
		if resolves[id] == nil {
			resolves[id] = make(map[string]struct{})
		}
		for _, errID := range skill.ResolvesErrors {
			if errID = strings.TrimSpace(errID); errID != "" {
				resolves[id][errID] = struct{}{}
			}
		}
	}
	if len(resolves) == 0 {
		return nil
	}

	ids := make([]string, 0, len(resolves))
	for id := range resolves {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	// Union-find over skill IDs. Two skills are joined the first time they both
	// resolve the same error ID; visiting in sorted order keeps this stable.
	parent := make(map[string]string, len(ids))
	for _, id := range ids {
		parent[id] = id
	}
	var find func(string) string
	find = func(x string) string {
		for parent[x] != x {
			parent[x] = parent[parent[x]]
			x = parent[x]
		}
		return x
	}
	union := func(a, b string) {
		ra, rb := find(a), find(b)
		if ra != rb {
			if ra < rb {
				parent[rb] = ra
			} else {
				parent[ra] = rb
			}
		}
	}
	firstResolver := make(map[string]string)
	for _, id := range ids {
		for _, errID := range sortedKeys(resolves[id]) {
			if owner, ok := firstResolver[errID]; ok {
				union(owner, id)
			} else {
				firstResolver[errID] = id
			}
		}
	}

	// Collect components. ids is sorted, so each member list is sorted too.
	components := make(map[string][]string)
	for _, id := range ids {
		root := find(id)
		components[root] = append(components[root], id)
	}

	var workflows []WorkflowNode
	for _, members := range components {
		if len(members) < workflowMinSkills {
			continue
		}
		errs := make(map[string]struct{})
		for _, id := range members {
			for errID := range resolves[id] {
				errs[errID] = struct{}{}
			}
		}
		workflows = append(workflows, WorkflowNode{
			ID:               workflowIDFor(members),
			SkillIDs:         members,
			ResolvedErrorIDs: sortedKeys(errs),
		})
	}
	sort.Slice(workflows, func(i, j int) bool { return workflows[i].ID < workflows[j].ID })
	return workflows
}

// workflowIDFor returns the ID for a sorted member list: the prefix plus the
// first 16 hex digits of the SHA-256 of the members joined by newlines.
func workflowIDFor(sortedMembers []string) string {
	sum := sha256.Sum256([]byte(strings.Join(sortedMembers, "\n")))
	return workflowIDPrefix + hex.EncodeToString(sum[:8])
}

// sortedKeys returns the keys of set in sorted order.
func sortedKeys(set map[string]struct{}) []string {
	keys := make([]string, 0, len(set))
	for key := range set {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// CompileWorkflowAdapter compiles the Solution Adapter for wf from dataset.
//
// It uses the same compiler, validator and target-model table as the cluster
// mint in mintULoRABundle. The order is: refuse a missing compiler or validator,
// check the workflow, resolve and validate each target spec (this is where a
// bad param_count is refused, before anything is sent), call CompileCluster
// with the workflow ID as the cluster ID, then run the validation gate. The
// result is returned without being registered; that is U-F(c).
//
// The caller supplies dataset. Its records come from the members' fixes, the
// same way gatherClusterDatasets builds a cluster corpus.
func (smp *SkillMintingProtocol) CompileWorkflowAdapter(ctx context.Context, wf WorkflowNode, dataset []ULoRADatasetRecord) (*ULoRACompileResult, error) {
	if smp == nil || smp.uloraCompiler == nil {
		return nil, ErrULoRACompilerUnavailable
	}
	if smp.bundleValidator == nil {
		return nil, ErrDVEValidationUnavailable
	}
	if err := validateWorkflowForCompile(wf); err != nil {
		return nil, err
	}
	if len(dataset) == 0 {
		return nil, fmt.Errorf("workflow %s has no training records to compile", wf.ID)
	}
	targets, err := targetModelsForCorpus(dataset, smp.targetModels)
	if err != nil {
		return nil, fmt.Errorf("resolve target models for workflow %s: %w", wf.ID, err)
	}

	result, err := smp.uloraCompiler.CompileCluster(ctx, wf.ID, dataset, targets, ULoRAProvenance{
		SourceID:         wf.ID,
		SourceDatasetIDs: append([]string(nil), wf.SkillIDs...),
		Extensions: map[string]any{
			"knirvgraph_workflow_id": wf.ID,
			"knirvgraph_error_ids":   append([]string(nil), wf.ResolvedErrorIDs...),
		},
	})
	if err != nil {
		return nil, fmt.Errorf("compile solution adapter for workflow %s: %w", wf.ID, err)
	}
	if result == nil {
		return nil, fmt.Errorf("compile solution adapter for workflow %s: compiler returned no result", wf.ID)
	}

	// The validator takes a cluster. A workflow has none, so pass a stub that
	// carries only the workflow ID. OwnerAgent is left empty; see the report.
	if err := smp.bundleValidator.ValidateBundle(ctx, &ErrorCluster{ClusterID: wf.ID}, result, dataset); err != nil {
		return nil, fmt.Errorf("validate solution adapter for workflow %s: %w", wf.ID, err)
	}
	return result, nil
}

// validateWorkflowForCompile rejects a workflow that cannot name an adapter or
// that is not a real workflow.
func validateWorkflowForCompile(wf WorkflowNode) error {
	if strings.TrimSpace(wf.ID) == "" {
		return errors.New("workflow id is required to compile a solution adapter")
	}
	if len(wf.SkillIDs) < workflowMinSkills {
		return fmt.Errorf("workflow %s has %d skill(s); a solution adapter needs at least %d",
			wf.ID, len(wf.SkillIDs), workflowMinSkills)
	}
	return nil
}
