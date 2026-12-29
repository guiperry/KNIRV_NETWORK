package nrvtrainer

// Gate wiring for per-user adapter training (S-1/28, T-1021 step 2).
//
// TrainGated is the only path in this package that can change the active
// adapter during training. It holds out records with SplitHeldOut, trains a
// candidate on the rest, registers it, and lets Registry.Gate decide activation.
// The owner ruling (OQ-1371, option A) is enforced by Gate itself.

import (
	"context"
	"errors"
	"fmt"
)

// ErrNoTrainRecords is returned when the held-out split leaves nothing to train on.
var ErrNoTrainRecords = errors.New("adapter gate: no training records after held-out split")

// CandidateTrainer trains one candidate adapter on the training split and returns
// its adapter id. The id must not be registered yet.
type CandidateTrainer func(ctx context.Context, train []Record) (adapterID string, err error)

// CandidateDiscarder deletes the weight files of one candidate adapter that was
// trained but will never be activated.
type CandidateDiscarder func(adapterID string) error

// TrainGated trains a candidate adapter and activates it only through Gate.
// It does not delete candidate weights; use TrainGatedDiscard for that.
func (r *Registry) TrainGated(ctx context.Context, dataset string, records []Record, train CandidateTrainer, eval Evaluator) (Decision, error) {
	return r.TrainGatedDiscard(ctx, dataset, records, train, eval, nil)
}

// TrainGatedDiscard is TrainGated with weight cleanup. Any candidate that does
// not become active (rejected, evaluation failed, registration refused, active
// pointer moved, or context cancelled after training) is removed from the
// registry when it is not active or in history, and discard (if non-nil) is
// called for its id. A candidate that is never activated therefore leaves no
// registry entry and no weight file. Rollback can never reach it.
func (r *Registry) TrainGatedDiscard(ctx context.Context, dataset string, records []Record, train CandidateTrainer, eval Evaluator, discard CandidateDiscarder) (Decision, error) {
	if dataset == "" {
		return Decision{}, errors.New("adapter gate: empty dataset")
	}
	if train == nil || eval == nil {
		return Decision{}, errors.New("adapter gate: trainer and evaluator are required")
	}
	if len(records) == 0 {
		return Decision{}, ErrNoHeldOut
	}
	trainSet, heldOut := SplitHeldOut(records, DefaultHeldOutFraction)
	if len(heldOut) == 0 {
		return Decision{}, ErrNoHeldOut
	}
	if len(trainSet) == 0 {
		return Decision{}, ErrNoTrainRecords
	}
	if err := ctx.Err(); err != nil {
		return Decision{}, err
	}
	id, err := train(ctx, trainSet)
	if err != nil {
		return Decision{}, errors.Join(fmt.Errorf("adapter gate: train candidate: %w", err), r.discardIfSet(discard, id))
	}
	if err := ctx.Err(); err != nil {
		return Decision{}, errors.Join(err, r.discardIfSet(discard, id))
	}
	version := DatasetVersion(records)
	if err := r.registerNew(dataset, id, version); err != nil {
		return Decision{Candidate: id}, errors.Join(err, r.discardIfSet(discard, id))
	}
	d, gerr := r.Gate(dataset, id, heldOut, eval)
	if gerr == nil {
		return d, nil
	}
	// Not activated: forget the registry entry (no-op if it is active or in
	// history) and delete the weights.
	forgetErr := r.forgetCandidate(dataset, id)
	return d, errors.Join(gerr, forgetErr, r.discardIfSet(discard, id))
}

// discardIfSet calls discard for id when a discarder is set, id is non-empty,
// and the registry does not own id. An id that is still registered belongs to
// some dataset (possibly an active adapter), so its weights are never deleted here.
func (r *Registry) discardIfSet(discard CandidateDiscarder, id string) error {
	if discard == nil || id == "" {
		return nil
	}
	r.mu.Lock()
	_, owned := r.state.Datasets[id]
	r.mu.Unlock()
	if owned {
		return nil
	}
	if err := discard(id); err != nil {
		return fmt.Errorf("adapter gate: discard candidate: %w", err)
	}
	return nil
}

// registerNew registers id for dataset only if no dataset already owns that id.
// The check and the insert happen under one lock, so two concurrent callers
// cannot both succeed for the same id.
func (r *Registry) registerNew(dataset, id, version string) error {
	if id == "" {
		return errors.New("adapter gate: empty adapter id")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, taken := r.state.Datasets[id]; taken {
		return fmt.Errorf("adapter gate: adapter id %q already registered", id)
	}
	return r.commitLocked(func(s *registryState) {
		s.Datasets[id] = dataset
		s.Versions[id] = version
	})
}

// forgetCandidate removes a registered candidate that was never activated. It
// leaves active and historical adapters alone.
func (r *Registry) forgetCandidate(dataset, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.state.Datasets[id] != dataset || r.state.Active[dataset] == id {
		return nil
	}
	for _, h := range r.state.History[dataset] {
		if h == id {
			return nil
		}
	}
	return r.commitLocked(func(s *registryState) {
		delete(s.Datasets, id)
		delete(s.Versions, id)
	})
}
