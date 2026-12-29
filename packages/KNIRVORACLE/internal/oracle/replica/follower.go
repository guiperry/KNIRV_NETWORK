// Package replica implements the read-only side of Oracle replication.
//
// It intentionally owns only verified mirror files.  The Oracle supplies the
// transport (gateway, direct HTTP, or a test fake) and consumes the snapshot;
// keeping the protocol here prevents the standby from accidentally acquiring a
// second state-transition implementation.
package replica

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/guiperry/knirv-sdk-go/replication"
	"github.com/knirvcorp/knirvoracle/internal/oracle/ledger"
	"github.com/knirvcorp/knirvoracle/internal/oracle/mmr"
	"github.com/knirvcorp/knirvoracle/internal/oracle/promotion"
	"github.com/knirvcorp/knirvoracle/internal/oracle/types"
)

var (
	// ErrGap is recoverable: callers should try the next source or retry once
	// that source has published the missing heads.
	ErrGap = errors.New("replica: source has a gap")

	// ErrSourceFault marks a source that served data (leaves, state records,
	// registry, checkpoints, aux) that does not match a correctly signed head
	// that extends the local history. That is a fault of the source, not a fork
	// of the signed history, so it never marks the follower diverged (FINDINGS
	// M4). Errors carrying it also match ErrGap, so callers try the next source.
	ErrSourceFault = errors.New("replica: source data does not match its signed head")

	// ErrStaleEpoch refuses a correctly signed head whose epoch is below the
	// replica's epoch high-water (T-222 E2, design §3.6): a fenced old active.
	// It is a refusal, not a fork: the mirror is kept and never marked
	// diverged. It also matches ErrGap, so callers try the next source.
	ErrStaleEpoch = errors.New("replica: head epoch is below the epoch high-water (stale_epoch)")

	// ErrEpochGap refuses a head more than one epoch above the high-water: a
	// promotion this replica has not seen. The head is never applied; the
	// standby pauses until the intermediate heads are supplied. It matches ErrGap.
	ErrEpochGap = errors.New("replica: head epoch skips a promotion (epoch_gap)")

	// ErrEpochInvalid refuses a head with epoch 0 (fail closed). It matches ErrGap.
	ErrEpochInvalid = errors.New("replica: head epoch 0 is invalid (invalid_epoch)")
)

// EpochHighWater is the replica's durable, raise-only epoch high-water (T-222
// E1; *promotion.HighWater satisfies it). The follower classifies every
// verified head against it with promotion.ClassifyEpoch, before Compare.
type EpochHighWater interface {
	Epoch() uint64
	Bootstrap(snapshotHeadEpoch uint64) error
	Raise(epoch uint64) error
}

// sourceFault wraps a data-mismatch error as a recoverable source fault. Any
// ErrDiverged inside detail is flattened to text so the result does not match
// ErrDiverged.
func sourceFault(detail error) error {
	return fmt.Errorf("%w: %w: %v", ErrSourceFault, ErrGap, detail)
}

// Source is deliberately narrow and transport-neutral. Production can use the
// Gateway proxy while tests use an in-process fake without weakening any
// verification done by Follower.
type Source interface {
	Head(context.Context) (replication.SignedHead, error)
	HeadsAfter(context.Context, uint64) ([]replication.SignedHead, error)
	Leaves(context.Context, uint64, int) ([]string, error)
	State(context.Context, uint64, int) ([]StateRecord, error)
	Registry(context.Context) (RegistrySnapshot, error)
	Aux(context.Context) (AuxSnapshot, error)
	Checkpoints(context.Context, string, uint64, int) ([]*types.CheckpointRecord, error)
}

// StateRecord is the wire representation served by /replication/state.
type StateRecord struct {
	Seq      uint64          `json:"seq"`
	Kind     string          `json:"kind"`
	Payload  json.RawMessage `json:"payload"`
	PrevHash string          `json:"prev_hash"`
	Hash     string          `json:"hash"`
	Leaf     string          `json:"leaf"`
}

// RegistrySnapshot and AuxSnapshot are the versioned classes R3 and R6. Their
// hashes are checked against the signed head before any standby read model is
// replaced.
type RegistrySnapshot struct {
	Chains []*types.ChainRegistration `json:"chains"`
	Hash   string                     `json:"hash"`
}

type AuxSnapshot struct {
	SkillOwnership map[string]*types.SkillOwnershipRecord `json:"skill_ownership"`
	Rollups        map[string]*types.RollupRecord         `json:"rollups"`
	Hash           string                                 `json:"hash"`
}

// Snapshot is written atomically before Head is advanced. A consumer can
// hydrate a read model from it, but it must never mutate it.
type Snapshot struct {
	Head        replication.SignedHead    `json:"head"`
	Heads       []replication.SignedHead  `json:"heads,omitempty"`
	Leaves      []string                  `json:"leaves"`
	Records     []ledger.Record           `json:"records"`
	State       *ledger.State             `json:"state"`
	Registry    RegistrySnapshot          `json:"registry"`
	Aux         AuxSnapshot               `json:"aux"`
	Checkpoints []*types.CheckpointRecord `json:"checkpoints"`
}

// Status is safe to expose from the Oracle status endpoint.
type Status struct {
	HeadSeq           uint64   `json:"head_seq"`
	LagSeq            uint64   `json:"lag_seq"`
	LagSeconds        int64    `json:"lag_seconds"`
	Diverged          bool     `json:"diverged"`
	Paused            bool     `json:"paused"`
	PausedReason      string   `json:"paused_reason,omitempty"` // why paused, when known (PausedReasonRateLimited)
	UnverifiedClasses []string `json:"unverified_classes,omitempty"`
	// EpochHighWater is the replica's epoch high-water (0 = none installed or
	// bootstrap). EpochRefusal is the last epoch refusal (stale_epoch,
	// epoch_gap, invalid_epoch); a later applied head clears it.
	EpochHighWater uint64 `json:"epoch_high_water,omitempty"`
	EpochRefusal   string `json:"epoch_refusal,omitempty"`
}

// Follower verifies a root-signed sequence of heads and mirrors its committed
// MMR leaves and ledger records. Once Diverged becomes true it is absorbing:
// no future pull can overwrite the retained mirror.
type Follower struct {
	trustAnchor string
	path        string
	now         func() time.Time
	verifyHead  func(replication.SignedHead, string, time.Time) (replication.Head, error)
	compare     func(replication.Head, replication.Head) (replication.FollowResult, error)
	onApplied   func(Snapshot) error
	syncMu      sync.Mutex
	retries     map[string]sourceRetry
	// rateLimitWindow bounds how long only-429 rounds keep eligibility;
	// rateLimitedSince is the start of the current only-429 run (zero = none).
	rateLimitWindow  time.Duration
	rateLimitedSince time.Time

	// epochs is the epoch high-water (T-222 E2). Nil keeps the pre-E2
	// behaviour for callers that install none; the Oracle standby always
	// installs one (initFollower).
	epochs EpochHighWater

	mu       sync.RWMutex
	snapshot Snapshot
	status   Status
	// statusDirty is set when the divergence sidecar could not be written;
	// every later Sync retries the write first (FINDINGS L2).
	statusDirty bool
}

type sourceRetry struct {
	failures uint
	next     time.Time
	// rateLimited marks a wait set by a 429 (RateLimitedError): the source is
	// busy, not failing, so it neither grows the backoff nor pauses the mirror.
	rateLimited bool
}

// maxRateLimitedWait caps how long SyncSources skips a rate-limited source.
const maxRateLimitedWait = 30 * time.Second

// A source that only answers 429 keeps the mirror's eligibility for a bounded
// window; after it the standby is paused with PausedReasonRateLimited, and the
// next successful pull resumes it. The window is configurable:
//
//	ORACLE_REPLICATION_RATE_LIMIT_PAUSE  Go duration > 0 (e.g. "5m"); default 5m
//
// A set but invalid value makes Open fail.
const (
	DefaultRateLimitPauseWindow = 5 * time.Minute
	PausedReasonRateLimited     = "rate limited"

	envRateLimitPauseWindow = "ORACLE_REPLICATION_RATE_LIMIT_PAUSE"
)

func rateLimitPauseWindow() (time.Duration, error) {
	raw := os.Getenv(envRateLimitPauseWindow)
	if raw == "" {
		return DefaultRateLimitPauseWindow, nil
	}
	window, err := time.ParseDuration(raw)
	if err != nil || window <= 0 {
		return 0, fmt.Errorf("replica: invalid %s: %q (want a Go duration > 0, e.g. 5m)", envRateLimitPauseWindow, raw)
	}
	return window, nil
}

func retryKey(index int, source Source) string {
	v := reflect.ValueOf(source)
	if v.IsValid() && v.Kind() == reflect.Pointer {
		return fmt.Sprintf("%T:%x", source, v.Pointer())
	}
	return fmt.Sprintf("%T:%d", source, index)
}

// Open creates or reloads a standby mirror at path. The path must live in the
// standby Oracle data directory; callers never pass an active data directory.
func Open(path, trustAnchor string) (*Follower, error) {
	if path == "" {
		return nil, fmt.Errorf("replica: state path is required")
	}
	window, err := rateLimitPauseWindow()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, fmt.Errorf("replica: create directory: %w", err)
	}
	f := &Follower{path: path, trustAnchor: trustAnchor, now: time.Now, verifyHead: replication.VerifyHead, compare: replication.Compare,
		status: Status{Paused: true, UnverifiedClasses: []string{"R1", "R2", "R3", "R4", "R5", "R6"}}, rateLimitWindow: window}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return f, nil
	}
	if err != nil {
		return nil, fmt.Errorf("replica: read state: %w", err)
	}
	var persisted struct {
		Snapshot Snapshot `json:"snapshot"`
		Status   Status   `json:"status"`
	}
	if err := json.Unmarshal(data, &persisted); err != nil {
		return nil, fmt.Errorf("replica: decode state: %w", err)
	}
	if err := validateSnapshot(persisted.Snapshot); err != nil {
		return nil, fmt.Errorf("replica: invalid persisted mirror: %w", err)
	}
	f.snapshot, f.status = persisted.Snapshot, persisted.Status
	f.status.HeadSeq = f.snapshot.Head.Head.Seq
	if statusBytes, err := os.ReadFile(path + ".status"); err == nil {
		var saved Status
		if err := json.Unmarshal(statusBytes, &saved); err != nil {
			return nil, fmt.Errorf("replica: decode status: %w", err)
		}
		// The sidecar is the durable, operator-auditable disposition of a
		// detected fork.  It intentionally overlays only the safety gates;
		// sequence and lag continue to come from the verified snapshot.
		f.status.Diverged = saved.Diverged
		if saved.Paused {
			f.status.Paused = true
		}
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("replica: read status: %w", err)
	}
	return f, nil
}

// SetEpochHighWater installs the epoch high-water and raises it to the
// restored snapshot's head epoch (design n3: start at max(persisted, snapshot)).
// It must be called before the first Sync.
func (f *Follower) SetEpochHighWater(hw EpochHighWater) error {
	if hw == nil {
		return fmt.Errorf("replica: epoch high-water is nil")
	}
	f.syncMu.Lock()
	defer f.syncMu.Unlock()
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := hw.Bootstrap(f.snapshot.Head.Head.Epoch); err != nil {
		return fmt.Errorf("replica: bootstrap epoch high-water: %w", err)
	}
	f.epochs = hw
	f.status.EpochHighWater = hw.Epoch()
	return nil
}

// checkEpoch classifies a verified head against the high-water. It returns nil
// for same_epoch and next_epoch (the caller then follows the normal path) and
// a refusal for stale_epoch, epoch_gap and invalid_epoch. A refusal changes no
// mirror data and never marks the follower diverged.
func (f *Follower) checkEpoch(head replication.Head) error {
	if f.epochs == nil {
		return nil
	}
	var refusal error
	switch promotion.ClassifyEpoch(f.epochs.Epoch(), head.Epoch) {
	case promotion.ClassSame, promotion.ClassNext:
		return nil
	case promotion.ClassStale:
		refusal = ErrStaleEpoch
	case promotion.ClassGap:
		refusal = ErrEpochGap
	default:
		refusal = ErrEpochInvalid
	}
	f.mu.Lock()
	f.status.EpochRefusal = epochReason(refusal)
	f.mu.Unlock()
	return fmt.Errorf("%w: %w: head epoch %d, high-water %d (seq %d)", refusal, ErrGap, head.Epoch, f.epochs.Epoch(), head.Seq)
}

func epochReason(refusal error) string {
	switch refusal {
	case ErrStaleEpoch:
		return string(promotion.ClassStale)
	case ErrEpochGap:
		return string(promotion.ClassGap)
	}
	return string(promotion.ClassInvalid)
}

// raiseEpoch records an applied head's epoch in the high-water. It runs after
// the mirror is durable; a crash in between is healed at the next Sync by
// Bootstrap from the persisted snapshot head.
func (f *Follower) raiseEpoch(epoch uint64) error {
	if f.epochs == nil {
		return nil
	}
	if err := f.epochs.Raise(epoch); err != nil {
		return fmt.Errorf("replica: raise epoch high-water: %w", err)
	}
	f.mu.Lock()
	f.status.EpochHighWater = f.epochs.Epoch()
	f.status.EpochRefusal = ""
	f.mu.Unlock()
	return nil
}

// Status returns a copy so callers cannot clear divergence accidentally.
func (f *Follower) Status() Status {
	f.mu.RLock()
	defer f.mu.RUnlock()
	out := f.status
	out.UnverifiedClasses = append([]string(nil), f.status.UnverifiedClasses...)
	return out
}

// SetPaused records whether the standby currently has a usable authenticated
// source. A paused standby retains its last verified mirror but deliberately
// reports zero eligibility to the failover scorer.
func (f *Follower) SetPaused(paused bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status.Paused = paused
	f.status.PausedReason = ""
}

// pauseWithReason pauses the standby and records why (shown in its status).
func (f *Follower) pauseWithReason(reason string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status.Paused = true
	f.status.PausedReason = reason
}

// ClearDivergence is the deliberately narrow recovery operation for a forked
// standby.  It never replaces or rewinds the mirrored snapshot: an operator
// must name the hash of the retained, independently-audited signed head and
// that head is verified again against the configured trust anchor.  Recovery
// stays paused until the normal authenticated sync loop proves extension.
func (f *Follower) ClearDivergence(expectedHeadHash string) error {
	expectedHeadHash = strings.TrimSpace(expectedHeadHash)
	if expectedHeadHash == "" {
		return fmt.Errorf("replica: expected head hash is required")
	}
	f.syncMu.Lock()
	defer f.syncMu.Unlock()

	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.status.Diverged {
		return fmt.Errorf("replica: standby is not diverged")
	}
	if f.snapshot.Head.Head.Seq == 0 {
		return fmt.Errorf("replica: no retained head to acknowledge")
	}
	verified, err := f.verifyHead(f.snapshot.Head, f.trustAnchor, f.now())
	if err != nil {
		return fmt.Errorf("replica: retained head no longer verifies: %w", err)
	}
	if verified != f.snapshot.Head.Head {
		return fmt.Errorf("replica: retained signed head does not match mirror")
	}
	actualHash, err := f.snapshot.Head.Head.Hash()
	if err != nil {
		return fmt.Errorf("replica: hash retained head: %w", err)
	}
	if !strings.EqualFold(expectedHeadHash, actualHash) {
		return fmt.Errorf("replica: expected head hash does not match retained mirror")
	}
	next := f.status
	next.Diverged = false
	next.Paused = true
	if err := f.persistStatus(next); err != nil {
		return err
	}
	f.status = next
	return nil
}

// SyncSources tries the configured sources in order. Failure of every source
// pauses eligibility until a later successful pull. A source that only
// answered 429 (ErrRateLimited) is retried after its Retry-After and does not
// pause the mirror; any other error still pauses it (fail closed).
func (f *Follower) SyncSources(ctx context.Context, sources []Source) error {
	f.syncMu.Lock()
	defer f.syncMu.Unlock()
	if f.retries == nil {
		f.retries = make(map[string]sourceRetry)
	}
	active := make(map[string]bool, len(sources))
	for index, source := range sources {
		active[retryKey(index, source)] = true
	}
	for key := range f.retries {
		if !active[key] {
			delete(f.retries, key)
		}
	}
	var lastErr error
	rateLimitedOnly := len(sources) > 0
	for index, source := range sources {
		key := retryKey(index, source)
		retry := f.retries[key]
		if f.now().Before(retry.next) {
			if !retry.rateLimited {
				rateLimitedOnly = false
			}
			continue
		}
		if err := f.Sync(ctx, source); err == nil {
			delete(f.retries, key)
			f.rateLimitedSince = time.Time{}
			f.SetPaused(false)
			return nil
		} else {
			lastErr = err
			var limited *RateLimitedError
			if errors.As(err, &limited) {
				wait := limited.RetryAfter
				if wait <= 0 {
					wait = defaultRetryAfter
				}
				if wait > maxRateLimitedWait {
					wait = maxRateLimitedWait
				}
				retry.next = f.now().Add(wait)
				retry.rateLimited = true
				f.retries[key] = retry
				continue
			}
			rateLimitedOnly = false
			retry.rateLimited = false
			if retry.failures < 8 {
				retry.failures++
			}
			delay := time.Second << (retry.failures - 1)
			if delay > 5*time.Minute {
				delay = 5 * time.Minute
			}
			retry.next = f.now().Add(delay)
			f.retries[key] = retry
			if errors.Is(err, replication.ErrDiverged) {
				break
			}
		}
	}
	if rateLimitedOnly {
		// Every source is only busy: keep the current eligibility, but only for
		// a bounded window. After it the standby pauses with a reason.
		if lastErr == nil {
			lastErr = fmt.Errorf("%w: waiting for Retry-After", ErrRateLimited)
		}
		now := f.now()
		if f.rateLimitedSince.IsZero() {
			f.rateLimitedSince = now
		}
		window := f.rateLimitWindow
		if window <= 0 {
			window = DefaultRateLimitPauseWindow
		}
		if now.Sub(f.rateLimitedSince) >= window {
			f.pauseWithReason(PausedReasonRateLimited)
			return fmt.Errorf("replica: standby paused (%s): only 429 answers for %s: %w", PausedReasonRateLimited, now.Sub(f.rateLimitedSince), lastErr)
		}
		return lastErr
	}
	f.rateLimitedSince = time.Time{}
	f.SetPaused(true)
	if lastErr == nil {
		lastErr = fmt.Errorf("replica: no source ready")
	}
	return lastErr
}

// SetOnApplied installs the Oracle-owned read-model hydrator. It receives only
// a fully verified candidate snapshot and may reject it before the follower
// writes its head, preserving the atomic "data then head" advancement rule.
func (f *Follower) SetOnApplied(apply func(Snapshot) error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.onApplied = apply
}

// Snapshot returns a deep-enough copy for read-only consumers.
func (f *Follower) Snapshot() Snapshot {
	f.mu.RLock()
	defer f.mu.RUnlock()
	out := f.snapshot
	out.Leaves = append([]string(nil), f.snapshot.Leaves...)
	out.Records = append([]ledger.Record(nil), f.snapshot.Records...)
	out.Heads = append([]replication.SignedHead(nil), f.snapshot.Heads...)
	return out
}

// Sync follows one source up to its current head. A bad signature or a source
// outage is returned without changing local data. A non-extending history is
// different: it marks the follower diverged and stays that way until an
// explicit operator action replaces the mirror.
func (f *Follower) Sync(ctx context.Context, source Source) error {
	if source == nil {
		return fmt.Errorf("replica: source is nil")
	}
	if err := f.retryStatusPersist(); err != nil {
		return err
	}
	f.mu.RLock()
	if f.status.Diverged {
		f.mu.RUnlock()
		return replication.ErrDiverged
	}
	localSeq := f.snapshot.Head.Head.Seq
	localHead := f.snapshot.Head.Head
	f.mu.RUnlock()
	if f.epochs != nil {
		// Heal a crash between a durable apply and its Raise (n3).
		if err := f.epochs.Bootstrap(localHead.Epoch); err != nil {
			return fmt.Errorf("replica: epoch high-water: %w", err)
		}
	}

	remote, err := source.Head(ctx)
	if err != nil {
		return fmt.Errorf("replica: fetch head: %w", err)
	}
	head, err := f.verifyHead(remote, f.trustAnchor, f.now())
	if err != nil {
		return err
	}
	// Epoch fence (T-222 E2, §3.6): after VerifyHead, before any sequence
	// comparison, so a fenced old active's head at the same sequence is
	// refused as stale_epoch and never read as a fork. An epoch gap on the
	// advertised head is decided per head below, once intermediate heads are
	// fetched.
	if err := f.checkEpoch(head); err != nil && !errors.Is(err, ErrEpochGap) {
		return err
	}
	if head.Seq == 0 {
		return fmt.Errorf("%w: source has no verified head", ErrGap)
	}
	f.setRemote(head)
	if head.Seq == localSeq && localSeq != 0 && head != localHead {
		return f.diverge(head, fmt.Errorf("%w: conflicting head at sequence %d", replication.ErrDiverged, head.Seq))
	}
	if head.Seq < localSeq {
		return fmt.Errorf("%w: source head %d is behind local head %d", ErrGap, head.Seq, localSeq)
	}
	if head.Seq == localSeq {
		return nil
	}

	heads := []replication.SignedHead{remote}
	if head.Seq > localSeq+1 {
		heads, err = source.HeadsAfter(ctx, localSeq)
		if err != nil {
			return fmt.Errorf("replica: fetch missing heads: %w", err)
		}
		sort.Slice(heads, func(i, j int) bool { return heads[i].Head.Seq < heads[j].Head.Seq })
	}
	for _, signed := range heads {
		if err := f.applyHead(ctx, source, signed); err != nil {
			return err
		}
	}
	// A bounded page can stop short of the advertised head; retain the true
	// remaining lag rather than reporting the last applied page as current.
	f.setRemote(head)
	if f.Status().HeadSeq < head.Seq {
		return fmt.Errorf("%w: source did not supply all advertised heads", ErrGap)
	}
	return nil
}

func (f *Follower) applyHead(ctx context.Context, source Source, signed replication.SignedHead) error {
	head, err := f.verifyHead(signed, f.trustAnchor, f.now())
	if err != nil {
		return err
	}
	if err := f.checkEpoch(head); err != nil {
		return err
	}
	f.mu.RLock()
	local := f.snapshot
	diverged := f.status.Diverged
	f.mu.RUnlock()
	if diverged {
		return replication.ErrDiverged
	}
	if local.Head.Head.Seq == 0 {
		if head.Seq != 1 || head.PrevHeadHash != "" {
			return ErrGap
		}
	} else {
		if head.ConsensusHeight < local.Head.Head.ConsensusHeight {
			return f.diverge(head, fmt.Errorf("%w: consensus height moved backwards", replication.ErrDiverged))
		}
		result, compareErr := f.compare(local.Head.Head, head)
		if result == replication.FollowOld {
			return nil
		}
		if result == replication.FollowGap {
			return ErrGap
		}
		if compareErr != nil || result == replication.FollowDiverged {
			if compareErr != nil {
				return f.diverge(head, compareErr)
			}
			return f.diverge(head, replication.ErrDiverged)
		}
	}

	leaves, err := f.fetchLeaves(ctx, source, uint64(len(local.Leaves)), head.MMRSize)
	if err != nil {
		return err
	}
	allLeaves := append(append([]string(nil), local.Leaves...), leaves...)
	// The signed head was verified and extends the local history (compare
	// above). From here on, data that does not match it is a source fault, not
	// a fork: return a recoverable error and keep the mirror unchanged.
	if uint64(len(allLeaves)) != head.MMRSize || !matchesRoot(allLeaves, head.MMRRoot) {
		return sourceFault(fmt.Errorf("MMR leaves do not match signed head %d", head.Seq))
	}
	records, state, err := f.fetchState(ctx, source, local.Records, local.State, head.StateLogSize, allLeaves)
	if err != nil {
		if errors.Is(err, replication.ErrDiverged) {
			return sourceFault(err)
		}
		return err
	}
	root, err := ledger.StateRoot(state)
	if err != nil {
		return err
	}
	if root != head.StateRoot {
		return sourceFault(fmt.Errorf("state root mismatch"))
	}
	registry, err := source.Registry(ctx)
	if err != nil {
		return fmt.Errorf("replica: fetch registry: %w", err)
	}
	if registry.Hash != head.RegistryHash || registryHash(registry.Chains) != head.RegistryHash {
		return sourceFault(fmt.Errorf("registry hash mismatch"))
	}
	checkpoints, err := fetchCheckpoints(ctx, source, registry.Chains)
	if err != nil {
		if errors.Is(err, replication.ErrDiverged) {
			return sourceFault(err)
		}
		return err
	}
	if err := verifyCheckpoints(checkpoints, allLeaves); err != nil {
		return sourceFault(err)
	}
	aux, err := source.Aux(ctx)
	if err != nil {
		return fmt.Errorf("replica: fetch aux: %w", err)
	}
	if aux.Hash != head.AuxHash || auxHash(aux) != head.AuxHash {
		return sourceFault(fmt.Errorf("auxiliary snapshot hash mismatch"))
	}

	verified := replication.SignedHead{Head: head, Signed: signed.Signed}
	heads := append([]replication.SignedHead(nil), local.Heads...)
	if len(heads) == 0 && local.Head.Head.Seq != 0 {
		heads = append(heads, local.Head)
	}
	heads = append(heads, verified)
	if len(heads) > 1024 {
		heads = heads[len(heads)-1024:]
	}
	next := Snapshot{Head: verified, Heads: heads, Leaves: allLeaves, Records: records, State: state, Registry: registry, Aux: aux, Checkpoints: checkpoints}
	f.mu.RLock()
	onApplied := f.onApplied
	f.mu.RUnlock()
	// Persist first: after a crash, startup hydrates the durable snapshot. A
	// failed write must never expose a newer read model with an older head.
	staged := statusFor(next, head, false)
	staged.Paused = true
	if err := f.persist(next, staged); err != nil {
		return err
	}
	f.SetPaused(true)
	if onApplied != nil {
		if err := onApplied(next); err != nil {
			// Keep the staged snapshot for restart/retry: hydration may have
			// partially updated read-model files and cannot safely be undone.
			return fmt.Errorf("replica: hydrate read model: %w", err)
		}
	}
	if err := f.persist(next, statusFor(next, head, false)); err != nil {
		return err
	}
	f.mu.Lock()
	f.snapshot = next
	prev := f.status
	f.status = statusFor(next, head, false)
	f.status.EpochHighWater, f.status.EpochRefusal = prev.EpochHighWater, prev.EpochRefusal
	f.mu.Unlock()
	return f.raiseEpoch(head.Epoch)
}

func (f *Follower) fetchLeaves(ctx context.Context, source Source, from, want uint64) ([]string, error) {
	var out []string
	for from+uint64(len(out)) < want {
		page, err := source.Leaves(ctx, from+uint64(len(out)), 1024)
		if err != nil {
			return nil, fmt.Errorf("replica: fetch leaves: %w", err)
		}
		if len(page) == 0 {
			return nil, ErrGap
		}
		out = append(out, page...)
	}
	if from+uint64(len(out)) != want {
		return nil, fmt.Errorf("%w: source returned too many leaves", replication.ErrDiverged)
	}
	return out, nil
}

func (f *Follower) fetchState(ctx context.Context, source Source, current []ledger.Record, currentState *ledger.State, want uint64, allLeaves []string) ([]ledger.Record, *ledger.State, error) {
	records := append([]ledger.Record(nil), current...)
	state, err := cloneState(currentState)
	if err != nil {
		return nil, nil, err
	}
	for uint64(len(records)) < want {
		page, err := source.State(ctx, uint64(len(records)), 256)
		if err != nil {
			return nil, nil, fmt.Errorf("replica: fetch state: %w", err)
		}
		if len(page) == 0 {
			return nil, nil, ErrGap
		}
		for _, wire := range page {
			record := ledger.Record{Seq: wire.Seq, Kind: wire.Kind, Payload: wire.Payload, PrevHash: wire.PrevHash, Hash: wire.Hash}
			previous := ""
			if len(records) > 0 {
				previous = records[len(records)-1].Hash
			}
			if err := ledger.ValidateRecord(record, previous, uint64(len(records)+1)); err != nil {
				return nil, nil, fmt.Errorf("%w: %v", replication.ErrDiverged, err)
			}
			if record.Seq != 1 {
				wantLeaf := mmr.LeafHash([]byte("state:" + record.Hash))
				if hex.EncodeToString(wantLeaf[:]) != wire.Leaf || !contains(allLeaves, wire.Leaf) {
					return nil, nil, fmt.Errorf("%w: state record %d is not committed to the MMR", replication.ErrDiverged, record.Seq)
				}
			}
			if err := ledger.ApplyReplay(state, record); err != nil {
				return nil, nil, fmt.Errorf("%w: apply state record %d: %v", replication.ErrDiverged, record.Seq, err)
			}
			records = append(records, record)
			if uint64(len(records)) == want {
				break
			}
		}
	}
	return records, state, nil
}

func cloneState(in *ledger.State) (*ledger.State, error) {
	if in == nil {
		return ledger.NewState(), nil
	}
	// Clone is a real deep copy that keeps every map non-nil. A JSON round trip
	// does not: Bonds, SpendHolds and Starters are omitempty, so an empty map came
	// back nil and the first replayed hold or starter record panicked (T-197).
	return in.Clone(), nil
}

func (f *Follower) persist(snapshot Snapshot, status Status) error {
	body, err := json.Marshal(struct {
		Snapshot Snapshot `json:"snapshot"`
		Status   Status   `json:"status"`
	}{Snapshot: snapshot, Status: status})
	if err != nil {
		return fmt.Errorf("replica: encode mirror: %w", err)
	}
	tmp := f.path + ".tmp"
	if err := os.WriteFile(tmp, body, 0600); err != nil {
		return fmt.Errorf("replica: write mirror: %w", err)
	}
	return os.Rename(tmp, f.path)
}

// diverge marks the follower diverged and returns cause, noting when the
// divergence could not yet be made durable.
func (f *Follower) diverge(remote replication.Head, cause error) error {
	if err := f.markDiverged(remote); err != nil {
		return fmt.Errorf("%w (divergence not yet durable, will retry: %v)", cause, err)
	}
	return cause
}

func (f *Follower) markDiverged(remote replication.Head) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status.Diverged = true
	f.status.LagSeq = sequenceLag(remote.Seq, f.snapshot.Head.Head.Seq)
	f.status.LagSeconds = age(remote.ProducedAt, f.now())
	// Keep the verified snapshot byte-identical when a source forks. The
	// in-memory gate fails closed at once; a failed sidecar write is retried
	// at the start of every later Sync until it is durable (FINDINGS L2).
	if err := f.persistStatus(f.status); err != nil {
		f.statusDirty = true
		return err
	}
	f.statusDirty = false
	return nil
}

// retryStatusPersist rewrites the divergence sidecar when an earlier write
// failed. It returns the write error, so the caller does no further work until
// the divergence is durable.
func (f *Follower) retryStatusPersist() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.statusDirty {
		return nil
	}
	if err := f.persistStatus(f.status); err != nil {
		return fmt.Errorf("replica: divergence status still not durable: %w", err)
	}
	f.statusDirty = false
	return nil
}

// StatusDurable reports whether the in-memory safety status has been written.
func (f *Follower) StatusDurable() bool {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return !f.statusDirty
}

func (f *Follower) persistStatus(status Status) error {
	body, err := json.Marshal(status)
	if err != nil {
		return fmt.Errorf("replica: encode status: %w", err)
	}
	tmp := f.path + ".status.tmp"
	if err := os.WriteFile(tmp, body, 0600); err != nil {
		return fmt.Errorf("replica: write status: %w", err)
	}
	if err := os.Rename(tmp, f.path+".status"); err != nil {
		return fmt.Errorf("replica: replace status: %w", err)
	}
	return nil
}

func (f *Follower) setRemote(remote replication.Head) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status.LagSeq = sequenceLag(remote.Seq, f.snapshot.Head.Head.Seq)
	f.status.LagSeconds = age(remote.ProducedAt, f.now())
}

func statusFor(snapshot Snapshot, remote replication.Head, diverged bool) Status {
	seq := snapshot.Head.Head.Seq
	return Status{HeadSeq: seq, LagSeq: sequenceLag(remote.Seq, seq), LagSeconds: age(remote.ProducedAt, time.Now()), Diverged: diverged}
}

func sequenceLag(remote, local uint64) uint64 {
	if remote <= local {
		return 0
	}
	return remote - local
}

func age(producedAt int64, now time.Time) int64 {
	if producedAt == 0 {
		return 0
	}
	seconds := now.Unix() - producedAt
	if seconds < 0 {
		return 0
	}
	return seconds
}

func matchesRoot(leaves []string, expected string) bool {
	raw := make([]mmr.Hash, 0, len(leaves))
	for _, text := range leaves {
		decoded, err := hex.DecodeString(text)
		if err != nil || len(decoded) != len(mmr.Hash{}) {
			return false
		}
		var leaf mmr.Hash
		copy(leaf[:], decoded)
		raw = append(raw, leaf)
	}
	root := mmr.FromLeaves(raw).BagRoot()
	return hex.EncodeToString(root[:]) == expected
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func validateSnapshot(snapshot Snapshot) error {
	if snapshot.Head.Head.Seq == 0 {
		return nil
	}
	if !matchesRoot(snapshot.Leaves, snapshot.Head.Head.MMRRoot) {
		return fmt.Errorf("MMR root mismatch")
	}
	previous := ""
	for i, record := range snapshot.Records {
		if err := ledger.ValidateRecord(record, previous, uint64(i+1)); err != nil {
			return err
		}
		previous = record.Hash
	}
	state, err := ledger.Replay(snapshot.Records)
	if err != nil {
		return err
	}
	root, err := ledger.StateRoot(state)
	if err != nil || root != snapshot.Head.Head.StateRoot {
		return fmt.Errorf("state root mismatch")
	}
	if snapshot.Registry.Hash != snapshot.Head.Head.RegistryHash || registryHash(snapshot.Registry.Chains) != snapshot.Head.Head.RegistryHash {
		return fmt.Errorf("registry hash mismatch")
	}
	if snapshot.Aux.Hash != snapshot.Head.Head.AuxHash || auxHash(snapshot.Aux) != snapshot.Head.Head.AuxHash {
		return fmt.Errorf("auxiliary snapshot hash mismatch")
	}
	if err := verifyCheckpoints(snapshot.Checkpoints, snapshot.Leaves); err != nil {
		return err
	}
	return nil
}

func fetchCheckpoints(ctx context.Context, source Source, chains []*types.ChainRegistration) ([]*types.CheckpointRecord, error) {
	all := make([]*types.CheckpointRecord, 0)
	for _, chain := range chains {
		if chain == nil || chain.ChainID == "" {
			return nil, fmt.Errorf("%w: invalid replicated chain", replication.ErrDiverged)
		}
		var after uint64
		for {
			page, err := source.Checkpoints(ctx, chain.ChainID, after, 256)
			if err != nil {
				return nil, fmt.Errorf("replica: fetch checkpoints for %s: %w", chain.ChainID, err)
			}
			if len(page) == 0 {
				break
			}
			all = append(all, page...)
			last := page[len(page)-1]
			if last == nil || last.Checkpoint.EndHeight <= after {
				return nil, fmt.Errorf("%w: checkpoint page for %s did not advance", replication.ErrDiverged, chain.ChainID)
			}
			after = last.Checkpoint.EndHeight
			if len(page) < 256 {
				break
			}
		}
	}
	return all, nil
}

func verifyCheckpoints(records []*types.CheckpointRecord, leaves []string) error {
	seen := make(map[string]bool, len(records))
	for _, record := range records {
		if record == nil || record.Checkpoint.ChainID == "" || record.MMRPosition >= uint64(len(leaves)) {
			return fmt.Errorf("%w: invalid checkpoint replica record", replication.ErrDiverged)
		}
		key := fmt.Sprintf("%s/%d", record.Checkpoint.ChainID, record.Checkpoint.StartHeight)
		if record.Source != "" {
			// Projected rollups live in their own keyspace (FINDINGS H2).
			key = "rollup|" + key
		}
		if seen[key] {
			return fmt.Errorf("%w: duplicate checkpoint %s", replication.ErrDiverged, key)
		}
		seen[key] = true
		if hex.EncodeToString(record.LeafHash[:]) != leaves[record.MMRPosition] {
			return fmt.Errorf("%w: checkpoint %s is not committed at its MMR position", replication.ErrDiverged, key)
		}
	}
	return nil
}

func registryHash(chains []*types.ChainRegistration) string {
	ordered := append(make([]*types.ChainRegistration, 0, len(chains)), chains...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].ChainID < ordered[j].ChainID })
	body, err := json.Marshal(ordered)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

func auxHash(aux AuxSnapshot) string {
	if aux.SkillOwnership == nil {
		aux.SkillOwnership = map[string]*types.SkillOwnershipRecord{}
	}
	if aux.Rollups == nil {
		aux.Rollups = map[string]*types.RollupRecord{}
	}
	body, err := json.Marshal(map[string]any{"skill_ownership": aux.SkillOwnership, "rollups": aux.Rollups})
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}
