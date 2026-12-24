// Package rollout holds the all-replicas-current precondition for standby
// promotion (T-222 unit E5, design §3.9, F5).
//
// The epoch fence (E2) changes what an existing signed field means, so a
// replica still on the old binary would accept an old-epoch head. Promotion is
// therefore refused while any known replica or gateway has not reported the
// epoch-enforcing protocol version recently. The operator sees the list.
//
// The package is a pure, standard-library leaf: callers supply the known
// member set and the reports. Not in this unit (see the E5 report):
//   - emitting the new Head.Version: the SDK core accepts only version 1
//     (core/src/replication.rs), so the bump is an SDK core change and a
//     wasm release, which waits on the owner (T-230 rule);
//   - the authenticated report channel and the head-committed member set the
//     promoting standby reads while the active is down (a design gap).
package rollout

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

const (
	// ProtocolEpochEnforced is the replication protocol version that means
	// "this node enforces the epoch high-water" (design §3.9). Version 1 is the
	// current, epoch-ignoring protocol.
	ProtocolEpochEnforced = 2

	// DefaultMaxReportAge is how old a member's last report may be.
	DefaultMaxReportAge = 10 * time.Minute
	// MaxReportAgeLimit caps MaxReportAge: an older report says nothing about
	// the binary a member runs now.
	MaxReportAgeLimit = 24 * time.Hour
	// MaxClockSkew tolerates a report stamped slightly in the future.
	MaxClockSkew = 2 * time.Minute

	// MaxMembers caps the member set.
	MaxMembers = 4096
	// MaxIDLen caps a member id.
	MaxIDLen = 256
)

// Kind is what a member is.
type Kind string

const (
	KindReplica Kind = "replica"
	KindGateway Kind = "gateway"
)

// Reasons a member holds promotion back.
const (
	ReasonNoReport     = "no_report"
	ReasonOldVersion   = "old_version"
	ReasonStaleReport  = "stale_report"
	ReasonFutureReport = "future_report"
	// ReasonNoHeadEpochSource: a gateway that does not take its epoch floor
	// from verified signed replication heads cannot fence the old active.
	ReasonNoHeadEpochSource = "no_head_epoch_source"
)

// EpochSourceVerifiedHead is the gateway epoch floor source the owner confirmed
// (OQ-40 A, 2026-12-11): the verified signed replication head, raise-only
// (unit E4). A gateway must report it to be current; replicas do not report one.
const EpochSourceVerifiedHead = "verified_head"

var (
	// ErrNotCurrent refuses promotion: at least one member is not current.
	ErrNotCurrent = errors.New("rollout: not every replica and gateway is current")
	// ErrNoMembers refuses promotion when the member set is empty (fail closed).
	ErrNoMembers = errors.New("rollout: no known replicas or gateways")
	// ErrInvalid reports a malformed input.
	ErrInvalid = errors.New("rollout: invalid input")
)

// Member is one node that must be current before a promotion.
type Member struct {
	ID   string
	Kind Kind
}

// Report is a member's last reported protocol version. A gateway also reports
// where its epoch floor comes from (EpochSource).
type Report struct {
	ProtocolVersion int
	ReportedAt      time.Time
	EpochSource     string
}

// Requirement is what "current" means.
type Requirement struct {
	MinVersion   int
	MaxReportAge time.Duration
	Now          time.Time
}

// DefaultRequirement is the epoch-enforcing version with the default age.
func DefaultRequirement(now time.Time) Requirement {
	return Requirement{MinVersion: ProtocolEpochEnforced, MaxReportAge: DefaultMaxReportAge, Now: now}
}

// Laggard is a member that holds promotion back.
type Laggard struct {
	ID              string `json:"id"`
	Kind            Kind   `json:"kind"`
	Reason          string `json:"reason"`
	ProtocolVersion int    `json:"protocol_version,omitempty"`
}

// Result is the outcome of Check. Laggards is sorted by kind, then id.
type Result struct {
	Current  bool      `json:"current"`
	Members  int       `json:"members"`
	Laggards []Laggard `json:"laggards"`
}

// Check decides whether every member is current. Reports for ids outside the
// member set are ignored: they never make a member current. An error means the
// input itself is unusable; a non-current Result is not an error.
func Check(members []Member, reports map[string]Report, req Requirement) (Result, error) {
	if err := req.validate(); err != nil {
		return Result{}, err
	}
	if len(members) == 0 {
		return Result{}, ErrNoMembers
	}
	if len(members) > MaxMembers {
		return Result{}, fmt.Errorf("%w: %d members, limit %d", ErrInvalid, len(members), MaxMembers)
	}
	seen := make(map[string]bool, len(members))
	res := Result{Members: len(members), Laggards: []Laggard{}}
	for _, m := range members {
		if err := m.validate(); err != nil {
			return Result{}, err
		}
		if seen[m.ID] {
			return Result{}, fmt.Errorf("%w: duplicate member %q", ErrInvalid, m.ID)
		}
		seen[m.ID] = true
		r, reported := reports[m.ID]
		if reason, version := classify(m.Kind, r, reported, req); reason != "" {
			res.Laggards = append(res.Laggards, Laggard{ID: m.ID, Kind: m.Kind, Reason: reason, ProtocolVersion: version})
		}
	}
	sort.Slice(res.Laggards, func(i, j int) bool {
		a, b := res.Laggards[i], res.Laggards[j]
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		return a.ID < b.ID
	})
	res.Current = len(res.Laggards) == 0
	return res, nil
}

// Require is Check for the promotion path: nil only when every member is
// current; otherwise ErrNotCurrent naming every laggard, or the input error.
func Require(members []Member, reports map[string]Report, req Requirement) error {
	res, err := Check(members, reports, req)
	if err != nil {
		return err
	}
	if res.Current {
		return nil
	}
	parts := make([]string, 0, len(res.Laggards))
	for _, l := range res.Laggards {
		parts = append(parts, fmt.Sprintf("%s %s: %s", l.Kind, l.ID, l.Reason))
	}
	return fmt.Errorf("%w: %d of %d: %s", ErrNotCurrent, len(res.Laggards), res.Members, strings.Join(parts, "; "))
}

// classify returns the reason a member is not current ("" when it is).
func classify(kind Kind, r Report, reported bool, req Requirement) (string, int) {
	if !reported {
		return ReasonNoReport, 0
	}
	if r.ReportedAt.IsZero() {
		return ReasonNoReport, r.ProtocolVersion
	}
	if r.ReportedAt.After(req.Now.Add(MaxClockSkew)) {
		return ReasonFutureReport, r.ProtocolVersion
	}
	if req.Now.Sub(r.ReportedAt) > req.MaxReportAge {
		return ReasonStaleReport, r.ProtocolVersion
	}
	if r.ProtocolVersion < req.MinVersion {
		return ReasonOldVersion, r.ProtocolVersion
	}
	if kind == KindGateway && r.EpochSource != EpochSourceVerifiedHead {
		return ReasonNoHeadEpochSource, r.ProtocolVersion
	}
	return "", r.ProtocolVersion
}

func (req Requirement) validate() error {
	if req.MinVersion < ProtocolEpochEnforced {
		return fmt.Errorf("%w: min version %d is below the epoch-enforcing version %d", ErrInvalid, req.MinVersion, ProtocolEpochEnforced)
	}
	if req.MaxReportAge <= 0 || req.MaxReportAge > MaxReportAgeLimit {
		return fmt.Errorf("%w: max report age %s outside (0, %s]", ErrInvalid, req.MaxReportAge, MaxReportAgeLimit)
	}
	if req.Now.IsZero() {
		return fmt.Errorf("%w: now is required", ErrInvalid)
	}
	return nil
}

func (m Member) validate() error {
	if m.Kind != KindReplica && m.Kind != KindGateway {
		return fmt.Errorf("%w: member %q kind %q", ErrInvalid, m.ID, m.Kind)
	}
	if m.ID == "" || len(m.ID) > MaxIDLen {
		return fmt.Errorf("%w: member id length %d", ErrInvalid, len(m.ID))
	}
	for i := 0; i < len(m.ID); i++ {
		if m.ID[i] < 0x21 || m.ID[i] > 0x7e {
			return fmt.Errorf("%w: member id has a non-printable byte", ErrInvalid)
		}
	}
	return nil
}
