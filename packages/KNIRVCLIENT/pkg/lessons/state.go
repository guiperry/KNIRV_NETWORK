package lessons

import (
	"errors"
	"fmt"
	"strings"
)

// State is the verification state of one lesson (T-953, PM3.4).
//
// Only silver and gold reach a dataset. Silver may train but never grade; gold
// is the only state allowed into held-out and promotion sets.
type State string

// StateBronze is a lesson that was captured and not yet checked.
const StateBronze State = "bronze"

// StateSilver is a lesson that passed the automatic checks but is not yet
// confirmed by the owner (OQ-1344 A).
const StateSilver State = "silver"

// StateGold is a lesson confirmed by the owner through a verified act.
const StateGold State = "gold"

// StateExcluded is a lesson that failed a check or was rejected. It returns
// only through an owner act.
const StateExcluded State = "excluded"

// Event is a reason a lesson's verification state may change.
type Event string

// EventAutoChecksPassed moves bronze to silver. Automatic checks never reach gold.
const EventAutoChecksPassed Event = "auto_checks_passed"

// EventCheckFailed moves any live state to excluded.
const EventCheckFailed Event = "check_failed"

// EventOwnerConfirmed moves silver to gold. It needs a verified owner act.
const EventOwnerConfirmed Event = "owner_confirmed"

// EventOwnerRejected moves any live state to excluded.
const EventOwnerRejected Event = "owner_rejected"

// EventOwnerReinstated moves excluded back to bronze. It needs a verified owner act.
const EventOwnerReinstated Event = "owner_reinstated"

// ErrIllegalTransition is returned for a move the state table does not allow.
var ErrIllegalTransition = errors.New("lessons: illegal verification transition")

// ErrUnverifiedOwnerAct is returned when an owner act is not verified. A chat
// message alone is never verified.
var ErrUnverifiedOwnerAct = errors.New("lessons: owner act needs verified confirmation")

// ErrReasonRequired is returned when a move to excluded has no reason.
var ErrReasonRequired = errors.New("lessons: reason required to exclude")

// Transition is the audit record of one state change.
type Transition struct {
	From   State
	To     State
	Event  Event
	Reason string
}

// Apply moves a lesson from one verification state to another on one event and
// returns the audit record. The state is unchanged when an error is returned.
//
// verified must be true for every owner act (confirmation or reinstatement). The
// caller proves it through the owner's signed path (T-881 / T-1009).
func Apply(from State, ev Event, verified bool, reason string) (State, Transition, error) {
	to, err := next(from, ev, verified)
	if err != nil {
		return from, Transition{}, err
	}
	if to == StateExcluded && strings.TrimSpace(reason) == "" {
		return from, Transition{}, ErrReasonRequired
	}
	return to, Transition{From: from, To: to, Event: ev, Reason: reason}, nil
}

// next is the state table. Every move not listed here is illegal.
func next(from State, ev Event, verified bool) (State, error) {
	switch ev {
	case EventAutoChecksPassed:
		if from == StateBronze {
			return StateSilver, nil
		}
	case EventCheckFailed, EventOwnerRejected:
		if from == StateBronze || from == StateSilver || from == StateGold {
			return StateExcluded, nil
		}
	case EventOwnerConfirmed:
		if from == StateSilver {
			if !verified {
				return from, ErrUnverifiedOwnerAct
			}
			return StateGold, nil
		}
	case EventOwnerReinstated:
		if from == StateExcluded {
			if !verified {
				return from, ErrUnverifiedOwnerAct
			}
			return StateBronze, nil
		}
	}
	return from, fmt.Errorf("%w: %s on %s", ErrIllegalTransition, ev, from)
}

// InDataset reports whether a lesson in this state may reach a dataset.
func (s State) InDataset() bool {
	return s == StateSilver || s == StateGold
}

// MayGrade reports whether a lesson in this state may grade (held-out and
// promotion sets). Only gold may.
func (s State) MayGrade() bool {
	return s == StateGold
}
