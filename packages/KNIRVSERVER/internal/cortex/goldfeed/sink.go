// Package goldfeed records gold admissions in the Cortex release feed.
//
// It is the server half of the T-236 G7 feed hook: the gold cycle (KNIRVMODELS
// pkg/heart/decision/cycle, T-256) writes every admitted episode to its outbox
// and delivers it, at least once, to an AdmissionSink. Sink here turns one
// delivered admission into one "gold-admission" line of the release feed
// (internal/cortex/releasefeed), exactly once.
//
// LIBRARY ONLY (T-264): nothing imports this package outside its own tests. The
// two halves live in different modules (knirvmodels cannot import knirv-server's
// internal packages, and knirv-server does not require knirvmodels), so the
// record crosses as JSON: Admission mirrors cycle.AdmissionRecord field for
// field and tag for tag. Wiring is a later, separate unit; when it is wired it
// must also call Proctor.MarkTicketed for any ticketed request it relays
// (design T-236 N3). This package does neither.
//
// FEED LINE CONTRACT (owner OQ-5 A and OQ-14 A; pinned by
// TestFeedLineContractPinned, so a different owner answer shows up as exactly
// that one failing test):
//
//   - Kind is releasefeed.KindGoldAdmission ("gold-admission"), not KindRecord.
//   - StemID names the Stem that learned the episode (OQ-14 A; the kind registry
//     requires it for this kind). GrantID is empty (an admission has no grant).
//     ConnectionID and AmountNRN are empty too (no connection, no NRN moved).
//   - ResourceID and RefID are both the episode ID. RefID is the dedup key:
//     (cortex, gold-admission, episode ID) is recorded at most once.
//   - CortexID and StemID are fixed per Sink: one Sink per (Stem, Cortex) gold
//     partition (OQ-4, work/<stem_id>/<cortex_id>/). The admission record itself
//     carries neither.
//   - The outbox model (admitted first, published after, at least once) is
//     acceptable: the feed line may trail the admission.
package goldfeed

import (
	"context"
	"errors"
	"fmt"
	"time"

	"knirv-server/internal/cortex/releasefeed"
)

// KindAdmit is the ledger line kind of an admission (cycle.KindAdmit). A line
// with no kind is a legacy admit line and is accepted as one.
const KindAdmit = "admit"

// ErrNotAdmission marks a delivered record that is not an admission (a
// withdraw line, or an unknown kind). It is refused, not recorded.
var ErrNotAdmission = errors.New("goldfeed: record is not an admission")

// ErrNoStem marks a Sink built without a Stem. Every gold-admission line must
// name its Stem (OQ-14 A), so such a Sink records nothing.
var ErrNoStem = errors.New("goldfeed: sink has no stem id (OQ-14 A: a gold-admission line names its Stem)")

// ErrEpisodeCollision marks an episode ID whose feed line is not a gold
// admission of the same episode. It is refused, not recorded.
var ErrEpisodeCollision = errors.New("goldfeed: the episode id is already recorded as a different line in this Cortex")

// Admission is one admitted episode as the gold cycle delivers it. It mirrors
// cycle.AdmissionRecord (KNIRVMODELS ledger.go) field for field and tag for tag,
// so the JSON of one decodes into the other. Only EpisodeID reaches the feed;
// every other field stays out of it (no source, reason or gate text is
// published).
type Admission struct {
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
}

// Recorder is the feed the sink writes to. It has the shape of the live T-257
// feedwire.Recorder; *releasefeed.Store is the real one.
type Recorder interface {
	Append(r releasefeed.Release) (releasefeed.Entry, error)
	FindRef(cortexID string, kind releasefeed.Kind, refID string) (releasefeed.Entry, bool)
}

var _ Recorder = (*releasefeed.Store)(nil)

// Sink records the admissions of one (Stem, Cortex) gold partition in the
// release feed.
type Sink struct {
	cortexID string
	stemID   string
	feed     Recorder
}

// NewSink returns a sink that records the admissions of the (stemID, cortexID)
// gold partition in feed. Every line it writes names stemID.
func NewSink(feed Recorder, cortexID, stemID string) *Sink {
	return &Sink{cortexID: cortexID, stemID: stemID, feed: feed}
}

// release is the feed line for an admission (the feed line contract above).
func (s *Sink) release(a Admission) releasefeed.Release {
	return releasefeed.Release{
		CortexID:   s.cortexID,
		StemID:     s.stemID,
		Kind:       releasefeed.KindGoldAdmission,
		ResourceID: a.EpisodeID,
		RefID:      a.EpisodeID,
	}
}

// sameLine reports whether a feed line is the line of this release.
func sameLine(e releasefeed.Entry, r releasefeed.Release) bool {
	return e.CortexID == r.CortexID && e.Kind == r.Kind && e.RefID == r.RefID &&
		e.ResourceID == r.ResourceID && e.GrantID == r.GrantID && e.StemID == r.StemID &&
		e.ConnectionID == r.ConnectionID && e.AmountNRN == r.AmountNRN
}

// Admitted records one admission. It has the method shape of
// cycle.AdmissionSink.Admitted and is idempotent on the episode ID, as that
// interface requires: delivery is at least once, the effect is exactly once.
//
//   - A record that is not an admission is ErrNotAdmission.
//   - A Sink with no Stem is ErrNoStem and writes nothing (OQ-14 A).
//   - An episode already in the feed as this same line returns nil, so the
//     outbox acks it and writes nothing (a re-publish after a lost ack).
//   - Two deliveries racing for one episode write one line: the store refuses
//     the duplicate ref, and the loser finds the winner's line and returns nil.
//   - A line under the same ref that is not this admission is
//     ErrEpisodeCollision. Any other Append error is returned, so the outbox
//     keeps the record and retries it next cycle.
func (s *Sink) Admitted(ctx context.Context, a Admission) error {
	if a.Kind != KindAdmit && a.Kind != "" {
		return fmt.Errorf("%w: kind %q, episode %s", ErrNotAdmission, a.Kind, a.EpisodeID)
	}
	if s.stemID == "" {
		return ErrNoStem
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	rel := s.release(a)
	if e, ok := s.feed.FindRef(rel.CortexID, rel.Kind, rel.RefID); ok {
		return s.found(e, rel)
	}
	if _, err := s.feed.Append(rel); err != nil {
		if errors.Is(err, releasefeed.ErrDuplicateRef) {
			if e, ok := s.feed.FindRef(rel.CortexID, rel.Kind, rel.RefID); ok {
				return s.found(e, rel)
			}
		}
		return fmt.Errorf("goldfeed: record episode %s: %w", a.EpisodeID, err)
	}
	return nil
}

func (s *Sink) found(e releasefeed.Entry, rel releasefeed.Release) error {
	if !sameLine(e, rel) {
		return fmt.Errorf("%w: %s", ErrEpisodeCollision, rel.RefID)
	}
	return nil
}
