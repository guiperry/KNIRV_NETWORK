package app

import (
	"context"
	"sort"
	"sync/atomic"
	"time"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/drq"
	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/locator"
)

// This file is the production E2 near-match hook of the duplicate-error
// protocol (DVE plan D5a-4). The locator calls it for a new PUBLIC error node
// while it holds errorsMutex. The hook compares the new node's embedding with
// a snapshot of PUBLIC error nodes' embeddings and reports the closest one at
// or above the DRQ similarity threshold. The locator only FLAGS the new node
// (suspected_duplicate_of, score): it never merges or rejects it.
//
// Privacy (owner decisions Q413 / Q494): the snapshot is built from the public
// nodes alone, each embedded on its own content. It deliberately does NOT use
// DRQ's clusters: DRQ partitions every node, private ones included, so cluster
// membership, centroids and cluster ids all depend on private nodes, and a
// flag derived from them would let a submitter learn that a private node
// exists. For the same reason the hook reports no cluster id. With the
// snapshot built this way, whether and how a public submission is flagged is
// the same whether or not any private node exists. The locator re-checks that
// the named node is still public before it reports anything.

const (
	// nearMatchEmbedTimeout bounds each embedding call. The hook's call runs
	// under the locator's errorsMutex, so a slow embedding service must not
	// stall error submission: a timeout reports no match.
	nearMatchEmbedTimeout = 2 * time.Second
	// nearMatchMaxEntries caps the snapshot, so the per-submission cost is
	// bounded no matter how many public nodes exist.
	nearMatchMaxEntries = 1024
	// nearMatchMaxConsecutiveEmbedErrors is how many embed failures in a row
	// mean the embedder is down rather than one bad node: a single bad node is
	// skipped, a run aborts the build and the previous snapshot is kept.
	nearMatchMaxConsecutiveEmbedErrors = 3
)

// nearMatchEntry is one comparable public node and its own embedding.
// clusterID is always empty (see the file comment).
type nearMatchEntry struct {
	nodeID    string
	clusterID string
	vec       []float64
}

// nearMatchSnapshot is an immutable set of entries, swapped whole on refresh.
type nearMatchSnapshot struct {
	entries []nearMatchEntry
}

// publicErrorSource lists the error nodes any reader may see. The locator's
// VisibleErrorNodes with an empty grant returns exactly the public nodes.
type publicErrorSource interface {
	VisibleErrorNodes(grant locator.ReadGrant) []*locator.ErrorNode
}

// nearMatcher holds the snapshot and the embedding used by the hook.
type nearMatcher struct {
	embed      func(ctx context.Context, failureContext []byte) ([]float64, error)
	threshold  float64
	timeout    time.Duration
	maxEntries int
	snap       atomic.Pointer[nearMatchSnapshot]
}

// newNearMatcher builds a matcher with an empty snapshot. threshold is the DRQ
// clustering threshold (KNIRV_DRQ_SIMILARITY_THRESHOLD, default 0.85).
func newNearMatcher(embed func(ctx context.Context, failureContext []byte) ([]float64, error), threshold float64) *nearMatcher {
	if threshold <= 0 || threshold > 1 {
		threshold = drq.DefaultSimilarityThreshold
	}
	return &nearMatcher{
		embed:      embed,
		threshold:  threshold,
		timeout:    nearMatchEmbedTimeout,
		maxEntries: nearMatchMaxEntries,
	}
}

// embedTimed runs one embedding call under the matcher's timeout.
func (m *nearMatcher) embedTimed(failureContext []byte) ([]float64, error) {
	ctx, cancel := context.WithTimeout(context.Background(), m.timeout)
	defer cancel()
	return m.embed(ctx, failureContext)
}

// match is the locator.NearMatchFunc. It must not call back into the locator
// (it runs under errorsMutex) and must not log: it reads only the atomic
// snapshot and makes at most one embedding call.
func (m *nearMatcher) match(_ string, sub locator.ErrorSubmission) (locator.NearMatch, bool) {
	if m == nil || m.embed == nil {
		return locator.NearMatch{}, false
	}
	snap := m.snap.Load()
	if snap == nil || len(snap.entries) == 0 {
		// Nothing to compare: no embedding call, today's behaviour.
		return locator.NearMatch{}, false
	}
	failureContext, ok := submissionFailureContext(sub)
	if !ok {
		return locator.NearMatch{}, false
	}
	vec, err := m.embedTimed(failureContext)
	if err != nil || len(vec) == 0 {
		return locator.NearMatch{}, false
	}

	best := -1
	bestScore := 0.0
	for i := range snap.entries {
		e := &snap.entries[i]
		if len(e.vec) != len(vec) {
			continue
		}
		score := drq.CosineSimilarity(vec, e.vec)
		if score >= m.threshold && score > bestScore {
			best, bestScore = i, score
		}
	}
	if best < 0 {
		return locator.NearMatch{}, false
	}
	e := snap.entries[best]
	return locator.NearMatch{NodeID: e.nodeID, ClusterID: e.clusterID, Score: bestScore}, true
}

// submissionFailureContext derives the bytes DRQ embeds for a node from a
// submission, through the same conversion the loop uses (toDRQErrorNode), so
// a submission and a stored node with the same content embed the same.
func submissionFailureContext(sub locator.ErrorSubmission) ([]byte, bool) {
	ctxStruct, err := locator.NewErrorContextStruct(sub.Context)
	if err != nil {
		return nil, false
	}
	return nodeFailureContext(&locator.ErrorNode{
		Id:          "near-match-probe",
		ErrorType:   sub.ErrorType,
		Description: sub.Description,
		Context:     ctxStruct,
	})
}

// nodeFailureContext is the DRQ failure context of one stored node.
func nodeFailureContext(node *locator.ErrorNode) ([]byte, bool) {
	converted := toDRQErrorNode(node)
	if converted == nil || len(converted.FailureContext) == 0 {
		return nil, false
	}
	return converted.FailureContext, true
}

// buildNearMatchSnapshot embeds the given public nodes, each on its own
// content, in node-id order, keeping at most maxEntries that embed. Nothing
// else goes in, so the snapshot is a function of the public nodes only.
// A node whose embed fails is skipped, so one bad node cannot freeze the
// snapshot. After nearMatchMaxConsecutiveEmbedErrors failures in a row it
// returns nil, so the caller keeps the previous snapshot during an outage
// instead of storing a partial one.
func buildNearMatchSnapshot(public []*locator.ErrorNode, embed func([]byte) ([]float64, error), maxEntries int) *nearMatchSnapshot {
	nodes := make([]*locator.ErrorNode, 0, len(public))
	for _, n := range public {
		if n != nil && n.Id != "" {
			nodes = append(nodes, n)
		}
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].Id < nodes[j].Id })

	snap := &nearMatchSnapshot{}
	failures := 0
	for _, n := range nodes {
		if len(snap.entries) >= maxEntries {
			break
		}
		fc, ok := nodeFailureContext(n)
		if !ok {
			continue
		}
		vec, err := embed(fc)
		if err != nil {
			// One bad node is skipped; a run of failures means a dead
			// embedder, which must cost a few timeouts, not maxEntries: the
			// caller keeps the previous snapshot.
			failures++
			if failures >= nearMatchMaxConsecutiveEmbedErrors {
				return nil
			}
			continue
		}
		failures = 0
		if len(vec) == 0 {
			continue
		}
		snap.entries = append(snap.entries, nearMatchEntry{nodeID: n.Id, vec: vec})
	}
	return snap
}

// refreshNearMatch rebuilds the snapshot after an ingest. Neither the public
// node list nor the snapshot build takes rt.mu: the embedding service caches
// under its own lock (embeddings/service.go:20), and holding rt.mu for up to
// maxEntries x the per-call timeout would block Status() during an embedding
// outage. The build stops at the first embed error and the previous snapshot
// is kept; a finished snapshot is swapped in atomically. The hook only ever
// loads the finished snapshot.
func (rt *drqRuntime) refreshNearMatch() {
	if rt == nil || rt.nearMatch == nil || rt.publicSource == nil {
		return
	}
	public := rt.publicSource.VisibleErrorNodes(locator.ReadGrant{})
	if snap := buildNearMatchSnapshot(public, rt.nearMatch.embedTimed, rt.nearMatch.maxEntries); snap != nil {
		rt.nearMatch.snap.Store(snap)
	}
}
