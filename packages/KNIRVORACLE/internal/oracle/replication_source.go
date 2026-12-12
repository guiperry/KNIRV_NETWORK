package oracle

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/guiperry/knirv-sdk-go/replication"
	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
	"github.com/knirvcorp/knirvoracle/internal/oracle/ledger"
	"github.com/knirvcorp/knirvoracle/internal/oracle/mmr"
	"github.com/knirvcorp/knirvoracle/internal/oracle/types"
	"go.uber.org/zap"
)

// ReplicationSource is the active side: it produces signed heads
// when state advances and serves the ranges each head commits to.
type ReplicationSource struct {
	oracle *Oracle
	logger *zap.Logger
	signer knirvsigning.RemoteSigner
	path   string

	mu       sync.Mutex
	heads    []replication.SignedHead
	epoch    uint64
	nonces   map[string]int64
	interval time.Duration

	// Authenticated pull rate limit: one token bucket per verified signer.
	pullBuckets map[string]*pullBucket
	pullBurst   float64
	pullRefill  float64

	// loop tracks the periodic run goroutine so Stop can wait for it to exit.
	loop sync.WaitGroup
}

// Replication returns the source (nil on a node that never produced one).
func (o *Oracle) Replication() *ReplicationSource { return o.replication }

// replicationTickInterval is the periodic head interval given to a new source.
// Production never changes it (30 seconds); only tests override it, so a Stop
// test can drive the loop without waiting half a minute per tick.
var replicationTickInterval = 30 * time.Second

// Authenticated replication pulls are rate limited per signer with a token
// bucket. One follower sync makes at least three authenticated pulls back to
// back (state, registry, aux), so the burst must cover a whole sync; the
// refill rate bounds what one validator identity can pull over time.
//
// Configuration (environment, read when the source is built; unset = default):
//
//	ORACLE_REPLICATION_PULL_BURST   bucket size in pulls, integer >= 1 (default 8)
//	ORACLE_REPLICATION_PULL_REFILL  pulls added per second, number > 0 (default 4)
//
// An over-limit pull is refused with *PullRateLimitedError (HTTP 429 and
// Retry-After at the route). Buckets exist only for signers that passed the
// signature and validator-set checks, so unauthenticated callers cannot make
// the source allocate memory.
const (
	DefaultReplicationPullBurst  = 8
	DefaultReplicationPullRefill = 4.0

	envReplicationPullBurst  = "ORACLE_REPLICATION_PULL_BURST"
	envReplicationPullRefill = "ORACLE_REPLICATION_PULL_REFILL"
)

type pullBucket struct {
	tokens float64
	at     time.Time
}

// PullRateLimitedError is returned by AuthorizePull when an authenticated
// signer has used its burst. RetryAfter is when the next pull will be accepted.
type PullRateLimitedError struct {
	RetryAfter time.Duration
}

func (e *PullRateLimitedError) Error() string {
	return fmt.Sprintf("replication pull rate limited, retry after %s", e.RetryAfter)
}

// RetryAfterSeconds is the Retry-After header value: whole seconds, rounded
// up, at least 1.
func (e *PullRateLimitedError) RetryAfterSeconds() int64 {
	seconds := int64(math.Ceil(e.RetryAfter.Seconds()))
	if seconds < 1 {
		seconds = 1
	}
	return seconds
}

// replicationPullLimits reads the pull rate limit from the environment. A set
// but invalid value is an error: the operator asked for something else.
func replicationPullLimits() (float64, float64, error) {
	burst, refill := float64(DefaultReplicationPullBurst), DefaultReplicationPullRefill
	if raw := os.Getenv(envReplicationPullBurst); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 1 {
			return 0, 0, fmt.Errorf("invalid %s: %q (want an integer >= 1)", envReplicationPullBurst, raw)
		}
		burst = float64(value)
	}
	if raw := os.Getenv(envReplicationPullRefill); raw != "" {
		value, err := strconv.ParseFloat(raw, 64)
		if err != nil || !(value > 0) || math.IsInf(value, 0) {
			return 0, 0, fmt.Errorf("invalid %s: %q (want a number > 0)", envReplicationPullRefill, raw)
		}
		refill = value
	}
	return burst, refill, nil
}

// initReplicationSource builds the signer and loads the persisted head chain.
// It runs for active and standby nodes: a standby re-serves the root-signed
// head it verified, so it needs the same storage.
func (o *Oracle) initReplicationSource() error {
	burst, refill, err := replicationPullLimits()
	if err != nil {
		return fmt.Errorf("replication source: %w", err)
	}
	source := &ReplicationSource{
		oracle:      o,
		logger:      o.logger,
		path:        filepath.Join(o.config.DataDir, "replication_heads.json"),
		epoch:       1,
		nonces:      map[string]int64{},
		interval:    replicationTickInterval,
		pullBuckets: map[string]*pullBucket{},
		pullBurst:   burst,
		pullRefill:  refill,
	}

	if o.config.ReplicationSigner != nil {
		source.signer = o.config.ReplicationSigner
	} else if o.config.OwnerPrivateKey != "" {
		// Legacy direct configuration remains available for tests and older
		// interactive deployments until the secrets cutover is complete.
		key, err := hex.DecodeString(strip0x(o.config.OwnerPrivateKey))
		if err != nil {
			return fmt.Errorf("replication signer: %w", err)
		}
		signer, err := knirvsigning.NewLocalSigner(key)
		if err != nil {
			return fmt.Errorf("replication signer: %w", err)
		}
		source.signer = signer
	}

	if err := source.load(); err != nil {
		return err
	}
	o.replication = source
	return nil
}

func (s *ReplicationSource) load() error {
	data, err := os.ReadFile(s.path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("replication: read heads: %w", err)
	}
	var heads []replication.SignedHead
	if err := json.Unmarshal(data, &heads); err != nil {
		return fmt.Errorf("replication: decode heads: %w", err)
	}
	s.heads = heads
	if len(heads) > 0 {
		s.epoch = heads[len(heads)-1].Head.Epoch
	}
	return nil
}

func (s *ReplicationSource) persistLocked() error {
	// Bounded index: the chain is recoverable from the Oracle's own history,
	// the file is an index, not the authority.
	const keep = 1024
	heads := s.heads
	if len(heads) > keep {
		heads = heads[len(heads)-keep:]
	}
	body, err := json.MarshalIndent(heads, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, body, 0600); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.path); err != nil {
		return err
	}
	s.heads = heads
	return nil
}

// ProduceHead appends and signs one head for the current state. Callers are the
// checkpoint commit path and the periodic ticker; it is safe to call twice for
// an unchanged state (the second head names the first and carries no new data).
func (s *ReplicationSource) ProduceHead() (replication.SignedHead, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	head, _, err := s.produceHeadLocked(false)
	return head, err
}

func (s *ReplicationSource) produceHeadLocked(onlyChanged bool) (replication.SignedHead, bool, error) {
	if s.signer == nil {
		return replication.SignedHead{}, false, fmt.Errorf("replication: no signing identity")
	}

	// Ledger writes hold ledgerMu before the checkpoint lock. Capture their
	// state and audit leaf together, in that same order, so a head cannot
	// pair a newer state root with an older MMR root.
	s.oracle.ledgerMu.Lock()
	if s.oracle.ledger == nil {
		s.oracle.ledgerMu.Unlock()
		return replication.SignedHead{}, false, fmt.Errorf("replication: no state ledger to produce a head from")
	}
	mmrSize, mmrRoot, height := s.oracle.replicationCheckpointView()
	stateLogSize := uint64(s.oracle.ledger.Len())
	stateRoot := s.oracle.stateRoot
	s.oracle.ledgerMu.Unlock()
	head := replication.Head{
		Version:         replication.Version,
		NetworkID:       s.oracle.config.NetworkID,
		OracleChainID:   s.oracle.config.ChainID,
		OwnerAddress:    s.signer.Address(),
		Epoch:           s.epoch,
		MMRSize:         mmrSize,
		MMRRoot:         mmrRoot,
		RegistryHash:    s.oracle.registryHash(),
		StateLogSize:    stateLogSize,
		StateRoot:       stateRoot,
		AuxHash:         s.oracle.auxHash(),
		ConsensusHeight: height,
		ProducedAt:      time.Now().Unix(),
	}

	head.Seq = 1
	if len(s.heads) > 0 {
		previous := s.heads[len(s.heads)-1]
		last := previous.Head
		if onlyChanged && last.MMRSize == head.MMRSize && last.MMRRoot == head.MMRRoot &&
			last.StateLogSize == head.StateLogSize && last.StateRoot == head.StateRoot &&
			last.ConsensusHeight == head.ConsensusHeight && last.RegistryHash == head.RegistryHash && last.AuxHash == head.AuxHash {
			return previous, false, nil
		}
		head.Seq = last.Seq + 1
		prevHash, err := last.Hash()
		if err != nil {
			return replication.SignedHead{}, false, err
		}
		head.PrevHeadHash = prevHash
	}
	signed, err := replication.SignHead(s.signer, head)
	if err != nil {
		return replication.SignedHead{}, false, err
	}
	s.heads = append(s.heads, signed)
	if err := s.persistLocked(); err != nil {
		s.heads = s.heads[:len(s.heads)-1]
		return replication.SignedHead{}, false, err
	}
	s.logger.Info("Replication head produced",
		zap.Uint64("seq", head.Seq), zap.Uint64("mmr_size", head.MMRSize),
		zap.Uint64("state_log_size", head.StateLogSize), zap.String("state_root", head.StateRoot))
	return signed, true, nil
}

// ProduceHeadIfChanged produces a head only when the committed state differs
// from the last head (checkpoint commits and the periodic ticker both use it).
func (s *ReplicationSource) ProduceHeadIfChanged() (replication.SignedHead, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.produceHeadLocked(true)
}

// startLoop runs the periodic loop in its own goroutine. Adding to the
// WaitGroup here, before the goroutine starts, lets Stop wait for it.
func (s *ReplicationSource) startLoop() {
	s.loop.Add(1)
	go func() {
		defer s.loop.Done()
		s.run()
	}()
}

// stopLoop blocks until the periodic loop has exited. Callers cancel the
// oracle context first, so the loop cannot start a new tick after this returns.
func (s *ReplicationSource) stopLoop() {
	s.loop.Wait()
}

// stopReplicationLoop waits for the periodic loop; nodes that never produced a
// source (or standby nodes, which never start the loop) return at once.
func (o *Oracle) stopReplicationLoop() {
	if o.replication != nil {
		o.replication.stopLoop()
	}
}

// run publishes state changes that do not pass through checkpoint admission.
func (s *ReplicationSource) run() {
	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()
	for {
		select {
		case <-s.oracle.ctx.Done():
			return
		case <-ticker.C:
			// select picks at random when the context and the ticker are both
			// ready, so a tick can arrive after cancellation. Do not produce then.
			if s.oracle.ctx.Err() != nil {
				return
			}
			if _, _, err := s.ProduceHeadIfChanged(); err != nil {
				s.logger.Warn("periodic replication head not produced", zap.Error(err))
			}
		}
	}
}

// CurrentHead returns the newest signed head.
func (s *ReplicationSource) CurrentHead() (replication.SignedHead, bool) {
	if s.oracle.Mode() == ModeStandby {
		if s.oracle.follower == nil {
			return replication.SignedHead{}, false
		}
		head := s.oracle.follower.Snapshot().Head
		return head, head.Head.Seq != 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.heads) == 0 {
		return replication.SignedHead{}, false
	}
	return s.heads[len(s.heads)-1], true
}

// HeadsSince returns heads with Seq > after, oldest first.
func (s *ReplicationSource) HeadsSince(after uint64, limit int) []replication.SignedHead {
	if s.oracle.Mode() == ModeStandby {
		if s.oracle.follower == nil {
			return nil
		}
		snapshot := s.oracle.follower.Snapshot()
		heads := snapshot.Heads
		if len(heads) == 0 && snapshot.Head.Head.Seq != 0 {
			heads = []replication.SignedHead{snapshot.Head}
		}
		if limit <= 0 || limit > 512 {
			limit = 512
		}
		out := make([]replication.SignedHead, 0, len(heads))
		for _, head := range heads {
			if head.Head.Seq > after && len(out) < limit {
				out = append(out, head)
			}
		}
		return out
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if limit <= 0 || limit > 512 {
		limit = 512
	}
	out := make([]replication.SignedHead, 0, limit)
	for _, h := range s.heads {
		if h.Head.Seq > after && len(out) < limit {
			out = append(out, h)
		}
	}
	return out
}

// Leaves returns hex-encoded audit leaves [from, from+limit).
func (s *ReplicationSource) Leaves(from uint64, limit int) []string {
	if s.oracle.Mode() == ModeStandby {
		if s.oracle.follower == nil {
			return nil
		}
		leaves := s.oracle.follower.Snapshot().Leaves
		if limit <= 0 || limit > 1024 {
			limit = 1024
		}
		if from >= uint64(len(leaves)) {
			return nil
		}
		end := from + uint64(limit)
		if end > uint64(len(leaves)) {
			end = uint64(len(leaves))
		}
		return leaves[from:end]
	}
	s.oracle.checkpoint.mu.RLock()
	defer s.oracle.checkpoint.mu.RUnlock()
	if limit <= 0 || limit > 1024 {
		limit = 1024
	}
	if from >= uint64(len(s.oracle.checkpoint.leafLog)) {
		return nil
	}
	end := from + uint64(limit)
	if end > uint64(len(s.oracle.checkpoint.leafLog)) {
		end = uint64(len(s.oracle.checkpoint.leafLog))
	}
	out := make([]string, 0, end-from)
	for _, leaf := range s.oracle.checkpoint.leafLog[from:end] {
		out = append(out, hex.EncodeToString(leaf[:]))
	}
	return out
}

// StateRecords returns ledger records [from, from+limit) with the leaf they
// commit to.
func (s *ReplicationSource) StateRecords(from uint64, limit int) []map[string]any {
	var records []ledger.Record
	if s.oracle.Mode() == ModeStandby {
		if s.oracle.follower == nil {
			return nil
		}
		if limit <= 0 || limit > 1024 {
			limit = 1024
		}
		for _, record := range s.oracle.follower.Snapshot().Records {
			if record.Seq > from && len(records) < limit {
				records = append(records, record)
			}
		}
	} else {
		records = s.oracle.ledger.RecordsRange(from, limit)
	}
	out := make([]map[string]any, 0, len(records))
	for _, record := range records {
		leaf := mmr.LeafHash([]byte("state:" + record.Hash))
		out = append(out, map[string]any{
			"seq":       record.Seq,
			"kind":      record.Kind,
			"payload":   json.RawMessage(record.Payload),
			"prev_hash": record.PrevHash,
			"hash":      record.Hash,
			"leaf":      hex.EncodeToString(leaf[:]),
		})
	}
	return out
}

// AuthorizePull validates the X-Knirv-Replica-Auth header: a base64-encoded
// signed replication-pull envelope. Nonce replay and the per-signer token
// bucket are enforced here, only after the SDK's signature and validator-set
// checks pass. An over-limit pull returns *PullRateLimitedError.
func (s *ReplicationSource) AuthorizePull(header string, now time.Time) error {
	if header == "" {
		return fmt.Errorf("%w: missing X-Knirv-Replica-Auth", replication.ErrPullAuth)
	}
	raw, err := base64.StdEncoding.DecodeString(header)
	if err != nil {
		return fmt.Errorf("%w: header is not base64", replication.ErrPullAuth)
	}
	var signed knirvsigning.SignedMessage
	if err := json.Unmarshal(raw, &signed); err != nil {
		return fmt.Errorf("%w: header is not a signed message", replication.ErrPullAuth)
	}

	allowed := map[string]bool{}
	for _, validator := range s.oracle.governanceSystem.ListValidators() {
		allowed[validator.Address.String()] = true
	}
	request, err := replication.VerifyPull(signed, allowed, now, replication.MaxClockSkew)
	if err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if _, seen := s.nonces[request.Nonce]; seen {
		return fmt.Errorf("%w: nonce already used", replication.ErrPullAuth)
	}
	// Addresses are bech32 (one canonical lower-case form), so a case variant
	// of the same address shares its bucket.
	if wait, ok := s.takePullTokenLocked(strings.ToLower(signed.Address), now); !ok {
		return &PullRateLimitedError{RetryAfter: wait}
	}
	s.nonces[request.Nonce] = now.Unix()
	// Buckets are keyed by verified validator addresses only; drop those of
	// signers that left the validator set so the map stays bounded by it.
	if len(s.pullBuckets) > len(allowed) {
		for address := range s.pullBuckets {
			if !allowed[address] {
				delete(s.pullBuckets, address)
			}
		}
	}
	// Keep the replay set bounded: drop entries older than the skew window.
	for nonce, at := range s.nonces {
		if now.Unix()-at > int64(replication.MaxClockSkew/time.Second)*2 {
			delete(s.nonces, nonce)
		}
	}
	return nil
}

// takePullTokenLocked refills the signer's bucket for the time since its last
// pull and takes one token. When none is left it returns how long until one is.
// A clock that moved backwards refills nothing. Caller holds s.mu.
func (s *ReplicationSource) takePullTokenLocked(address string, now time.Time) (time.Duration, bool) {
	bucket, ok := s.pullBuckets[address]
	if !ok {
		bucket = &pullBucket{tokens: s.pullBurst, at: now}
		s.pullBuckets[address] = bucket
	}
	if elapsed := now.Sub(bucket.at); elapsed > 0 {
		bucket.tokens = math.Min(s.pullBurst, bucket.tokens+elapsed.Seconds()*s.pullRefill)
		bucket.at = now
	}
	if bucket.tokens >= 1 {
		bucket.tokens--
		return 0, true
	}
	return time.Duration((1 - bucket.tokens) / s.pullRefill * float64(time.Second)), false
}

// replicationCheckpointView snapshots the audit MMR and highest checkpoint end
// height under one lock.
func (o *Oracle) replicationCheckpointView() (uint64, string, uint64) {
	o.checkpoint.mu.RLock()
	defer o.checkpoint.mu.RUnlock()
	size := uint64(o.checkpoint.mmr.Size())
	bag := o.checkpoint.mmr.BagRoot()
	root := hex.EncodeToString(bag[:])
	var height uint64
	for _, record := range o.checkpoint.records {
		if record.Checkpoint.EndHeight > height {
			height = record.Checkpoint.EndHeight
		}
	}
	return size, root, height
}

// registryHash hashes the chain registry deterministically.
func (o *Oracle) registryHash() string {
	chains := o.checkpoint.registry.List()
	sort.Slice(chains, func(i, j int) bool { return chains[i].ChainID < chains[j].ChainID })
	body, err := json.Marshal(chains)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

// auxHash hashes the skill-ownership registry and rollups (R6).
func (o *Oracle) auxHash() string {
	o.skillOwnershipMu.RLock()
	skills := make(map[string]any, len(o.skillOwnership))
	for id, record := range o.skillOwnership {
		skills[id] = record
	}
	o.skillOwnershipMu.RUnlock()

	o.rollupsMu.RLock()
	rollups := make(map[string]any, len(o.rollups))
	for id, record := range o.rollups {
		rollups[id] = record
	}
	o.rollupsMu.RUnlock()

	body, err := json.Marshal(map[string]any{"skill_ownership": skills, "rollups": rollups})
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

// AuxSnapshot returns the R6 data and its hash.
func (s *ReplicationSource) AuxSnapshot() map[string]any {
	o := s.oracle
	if o.Mode() == ModeStandby && o.follower != nil {
		aux := o.follower.Snapshot().Aux
		return map[string]any{"skill_ownership": aux.SkillOwnership, "rollups": aux.Rollups, "hash": aux.Hash}
	}
	o.skillOwnershipMu.RLock()
	skills := make(map[string]any, len(o.skillOwnership))
	for id, record := range o.skillOwnership {
		skills[id] = record
	}
	o.skillOwnershipMu.RUnlock()

	o.rollupsMu.RLock()
	rollups := make(map[string]any, len(o.rollups))
	for id, record := range o.rollups {
		rollups[id] = record
	}
	o.rollupsMu.RUnlock()

	return map[string]any{
		"skill_ownership": skills,
		"rollups":         rollups,
		"hash":            o.auxHash(),
	}
}

// RegistrySnapshot returns the chain registrations (R3) in a stable order.
func (o *Oracle) RegistrySnapshot() []*types.ChainRegistration {
	if o.Mode() == ModeStandby && o.follower != nil {
		return o.follower.Snapshot().Registry.Chains
	}
	o.checkpoint.mu.RLock()
	defer o.checkpoint.mu.RUnlock()
	chains := o.checkpoint.registry.List()
	out := make([]*types.ChainRegistration, len(chains))
	copy(out, chains)
	return out
}

// ReplicationRegistryHash exposes the head's registry hash to the endpoint.
func (o *Oracle) ReplicationRegistryHash() string {
	if o.Mode() == ModeStandby && o.follower != nil {
		return o.follower.Snapshot().Registry.Hash
	}
	return o.registryHash()
}
