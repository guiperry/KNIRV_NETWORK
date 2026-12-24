package promotion

import "time"

// Role is the vault role the node holds at start (design §3.8).
type Role string

const (
	RoleStandby Role = "oracle-standby"
	RoleActive  Role = "oracle-active"
)

// Action is what a starting node must do with its epoch.
type Action string

const (
	// ActionContinue: sign (if active) or follow at Decision.Epoch; no bump.
	ActionContinue Action = "continue"
	// ActionVetoWindow: the record is inside its veto window; stay standby,
	// keep the same deadline (v2-b: never a fresh window, never an early swap).
	ActionVetoWindow Action = "veto_window"
	// ActionPending: the window is over but the node still holds the standby
	// role; report promotion_pending and never sign.
	ActionPending Action = "promotion_pending"
	// ActionSignFirst: the window is over and the node holds the active role;
	// sign the first head at Decision.Epoch (idempotent across restarts).
	ActionSignFirst Action = "sign_first"
)

// Decision is the outcome of Resume.
type Decision struct {
	Action Action
	// Epoch is the epoch the node runs at. It is the persisted head epoch or
	// the record's to_epoch, never a value from the clock, config or a peer.
	Epoch uint64
	// Deadline is the veto deadline for ActionVetoWindow.
	Deadline time.Time
}

// Resume applies the resume rule (design §3.8, n2, v2-b) at start.
//
//   - rec is promotion.json (nil when none); persistedEpoch is the epoch of the
//     last persisted head (0 when the node has none: genesis runs at 1).
//   - promotion.json is fsynced and wins over the head file, which is not:
//     the resume epoch is max(record.to_epoch, persisted head epoch) once the
//     record has passed its swap.
//   - Errors refuse the start (fail closed, S6).
func Resume(rec *Record, persistedEpoch uint64, networkID, chainID string, role Role, now time.Time) (Decision, error) {
	if role != RoleStandby && role != RoleActive {
		return Decision{}, invalid("unknown role %q", role)
	}
	base := persistedEpoch
	if base == 0 {
		base = 1
	}
	if rec == nil {
		return Decision{Action: ActionContinue, Epoch: base}, nil
	}
	if err := rec.Validate(); err != nil {
		return Decision{}, err
	}
	if rec.NetworkID != networkID || rec.OracleChainID != chainID {
		return Decision{}, ErrWrongNetwork
	}
	switch rec.State() {
	case StateAborted:
		// An aborted promotion never bumped the epoch.
		if persistedEpoch > rec.FromEpoch {
			return Decision{Action: ActionContinue, Epoch: persistedEpoch}, nil
		}
		return Decision{Action: ActionContinue, Epoch: base}, nil
	case StatePromoted:
		return Decision{Action: ActionContinue, Epoch: maxU64(rec.ToEpoch, persistedEpoch)}, nil
	}
	// Pending.
	switch {
	case persistedEpoch > rec.ToEpoch:
		return Decision{}, ErrStaleRecord
	case persistedEpoch == rec.ToEpoch:
		// The first N+1 head was written but the marker was lost: no second
		// bump (design T5).
		return Decision{Action: ActionContinue, Epoch: rec.ToEpoch}, nil
	case persistedEpoch < rec.FromEpoch:
		return Decision{}, ErrRecordAhead
	}
	deadline := time.Unix(rec.VetoDeadlineUnix, 0)
	if now.Before(deadline) {
		return Decision{Action: ActionVetoWindow, Epoch: rec.FromEpoch, Deadline: deadline}, nil
	}
	if role == RoleStandby {
		return Decision{Action: ActionPending, Epoch: rec.FromEpoch}, nil
	}
	return Decision{Action: ActionSignFirst, Epoch: rec.ToEpoch}, nil
}

func maxU64(a, b uint64) uint64 {
	if a > b {
		return a
	}
	return b
}
