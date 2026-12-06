package oracle

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/knirvcorp/knirvoracle/internal/oracle/ledger"
	"github.com/knirvcorp/knirvoracle/internal/oracle/mmr"
	"github.com/knirvcorp/knirvoracle/internal/oracle/registry"
	"github.com/knirvcorp/knirvoracle/internal/oracle/types"
	"go.uber.org/zap"
)

// checkpointState is the Oracle's append-only checkpoint pipeline: a per-foreign
// chain registry, the single audit MMR, and an indexed view of admitted
// checkpoint leaves. It is the admission authority (merkle-math.md §3.3c).
type checkpointState struct {
	mu           sync.RWMutex
	registry     *registry.Registry
	mmr          *mmr.MMR
	records      map[string]*types.CheckpointRecord // key: chainID/startHeight
	leafLog      []mmr.Hash                         // append-only leaf digest log for replay
	registryPath string
	recordsPath  string
	leafLogPath  string
}

func newCheckpointState(dataDir string) *checkpointState {
	cs := &checkpointState{
		registry: registry.New(),
		mmr:      mmr.New(),
		records:  make(map[string]*types.CheckpointRecord),
	}
	if dataDir != "" {
		cs.registryPath = filepath.Join(dataDir, "chain_registry.json")
		cs.recordsPath = filepath.Join(dataDir, "checkpoint_records.json")
		cs.leafLogPath = filepath.Join(dataDir, "mmr_leaf_log.json")
	}
	return cs
}

// LoadCheckpointState reloads the registry, checkpoint records, and MMR leaf log
// from disk. A missing file yields the corresponding empty state (first-run).
func LoadCheckpointState(dataDir string) (*checkpointState, error) {
	cs := newCheckpointState(dataDir)
	if dataDir == "" {
		return cs, nil
	}
	reg, err := registry.Load(dataDir)
	if err != nil {
		return nil, err
	}
	cs.registry = reg

	if data, err := os.ReadFile(cs.recordsPath); err == nil {
		var recs []*types.CheckpointRecord
		if jerr := json.Unmarshal(data, &recs); jerr != nil {
			return nil, fmt.Errorf("decode checkpoint records: %w", jerr)
		}
		for _, r := range recs {
			if r != nil {
				cs.records[recordKeyFor(r)] = r
			}
		}
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("read checkpoint records: %w", err)
	}

	if data, err := os.ReadFile(cs.leafLogPath); err == nil {
		var leaves []mmr.Hash
		if jerr := json.Unmarshal(data, &leaves); jerr != nil {
			return nil, fmt.Errorf("decode mmr leaf log: %w", jerr)
		}
		cs.leafLog = leaves
		cs.mmr = mmr.FromLeaves(leaves)
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("read mmr leaf log: %w", err)
	}

	return cs, nil
}

func recordKey(chainID string, startHeight uint64) string {
	return fmt.Sprintf("%s/%d", chainID, startHeight)
}

// rollupRecordKey is the separate keyspace for projected legacy rollups, so a
// projection can never overwrite a signed checkpoint record (FINDINGS H2).
func rollupRecordKey(chainID string, startHeight uint64) string {
	return "rollup|" + recordKey(chainID, startHeight)
}

// recordKeyFor returns the map key of a checkpoint record: projected rollups
// (Source != "") live in their own keyspace.
func recordKeyFor(r *types.CheckpointRecord) string {
	if r.Source != "" {
		return rollupRecordKey(r.Checkpoint.ChainID, r.Checkpoint.StartHeight)
	}
	return recordKey(r.Checkpoint.ChainID, r.Checkpoint.StartHeight)
}

// isBondedAuthorityEnrollment reports whether this is a D14 authority/boot-node
// enrolment that must be backed by an enrolment hold (the escrow flow). The generic
// persistent authority-chain bond is not a bypass because only a bonded authority/*
// chain takes this path; an unbonded ordinary registration (verifier /
// authority-operator) has Bond == 0 and is a separate path that can never create a
// bonded authority chain.
func isBondedAuthorityEnrollment(c *types.ChainRegistration) bool {
	return strings.HasPrefix(c.ChainID, "authority/") && c.Bond > 0
}

// RegisterChain adds or replaces a chain registration (POST /oracle/v3/registry/register).
func (o *Oracle) RegisterChain(c *types.ChainRegistration) error {
	if c == nil {
		return fmt.Errorf("chain registration required")
	}
	if cur, exists := o.checkpoint.registry.Get(c.ChainID); exists {
		// Idempotent retry: a benign replay of an already-applied registration
		// (e.g. the HTTP response was lost after the Oracle committed it) must
		// succeed, not error, so a retrying caller cannot double-submit the bond.
		newDigest, nerr := types.ChainRegistrationDigest(c)
		curDigest, cerr := types.ChainRegistrationDigest(cur)
		if nerr == nil && cerr == nil && newDigest == curDigest {
			return nil
		}
		return fmt.Errorf("chain %s is already registered; use the rotation endpoint", c.ChainID)
	}
	digest, err := types.ChainRegistrationDigest(c)
	if err != nil {
		return fmt.Errorf("registration digest: %w", err)
	}
	if err := registry.VerifySignatureQuorum(c, digest, c.RotationSigs); err != nil {
		return fmt.Errorf("unauthorized initial registration: %w", err)
	}
	if c.Bond > 0 && c.BondOwner == "" && len(c.Authors) > 0 {
		c.BondOwner = c.Authors[0].Address
	}
	var bondOwner types.Address
	if c.Bond > 0 {
		addr, err := types.AddressFromString(c.BondOwner)
		if err != nil {
			return fmt.Errorf("invalid bond owner: %w", err)
		}
		bondOwner = addr
	}

	// D14 authority/boot-node enrolment must be backed by an enrolment hold (the
	// escrow flow). Reject an omitted hold id up front — before any chain-bond lock
	// or registry mutation — so a bonded authority registration can never bypass the
	// D14 escrow. The generic persistent authority-chain bond is not a bypass
	// because only a bonded authority/* chain takes this path; an unbonded ordinary
	// registration (verifier / authority-operator) has Bond == 0 and is a separate
	// path that can never create a bonded authority chain.
	if isBondedAuthorityEnrollment(c) && c.HoldID == "" {
		return fmt.Errorf("bonded authority registration requires an enrolment hold id")
	}

	// Validate any supplied enrolment hold BEFORE taking the chain-bond lock or
	// mutating the registry: a bonded authority registration must be backed by a
	// pending hold owned by the bond owner, covering the bond, for this root
	// registry. Rejecting an empty or invalid hold id here closes the D14 escrow
	// bypass — the lock and registration never happen.
	//
	// The hold is bound to the exact chain id that consumes it (see ConsumeHold): a
	// hold already consumed by THIS chain is an idempotent retry and is left alone;
	// a hold already consumed by a DIFFERENT chain is a double-spend attempt and is
	// rejected outright, so one D14 enrolment hold cannot authorise two concurrent
	// authority-chain registrations.
	holdAlreadyClaimed := false
	if c.HoldID != "" {
		if bondOwner.IsZero() {
			return fmt.Errorf("consume bond hold %q: registration has no bond owner", c.HoldID)
		}
		hold, herr := o.GetNRNToken().GetHold(c.HoldID)
		if herr != nil {
			return fmt.Errorf("registration hold %q invalid: %w", c.HoldID, herr)
		}
		if hold.Operator != bondOwner {
			return fmt.Errorf("registration hold %q is owned by %s, not bond owner %s", c.HoldID, hold.Operator, bondOwner)
		}
		if hold.RootRegistryID != o.GetNRNToken().RootRegistryID() {
			return fmt.Errorf("registration hold %q is for a different root registry id", c.HoldID)
		}
		switch hold.Status {
		case ledger.BondStatusPending:
			if hold.Amount.Cmp(new(big.Int).SetUint64(c.Bond)) < 0 {
				return fmt.Errorf("registration hold %q amount %s does not cover bond %d", c.HoldID, hold.Amount, c.Bond)
			}
		case ledger.BondStatusReleased:
			if hold.ConsumedChainID == c.ChainID {
				// Idempotent retry after a lost response: this chain already consumed the hold.
				holdAlreadyClaimed = true
			} else {
				return fmt.Errorf("registration hold %q already consumed by chain %s", c.HoldID, hold.ConsumedChainID)
			}
		case ledger.BondStatusRefunded:
			return fmt.Errorf("registration hold %q was already refunded", c.HoldID)
		default:
			return fmt.Errorf("registration hold %q has unexpected status %s", c.HoldID, hold.Status)
		}
	}

	locked := false
	if c.Bond > 0 && o.economicsEngine != nil {
		if _, err := o.economicsEngine.LockChainBond(c.ChainID, bondOwner, new(big.Int).SetUint64(c.Bond)); err != nil {
			return fmt.Errorf("lock chain bond: %w", err)
		}
		locked = true
	}
	// Consume the validated hold (moves the escrow to the bond owner) exactly once,
	// after the chain-bond lock is taken. A ledger write failure here releases the
	// lock and returns before any registry mutation, so the chain is left
	// unregistered and the hold stays pending/recoverable. ConsumeHold binds the
	// hold to c.ChainID atomically, so a concurrent registration for a different
	// chain that also passed the precheck is rejected here and rolled back.
	if c.HoldID != "" && !holdAlreadyClaimed {
		if err := o.GetNRNToken().ConsumeHold(c.HoldID, c.ChainID, bondOwner); err != nil {
			if locked {
				_ = o.economicsEngine.ReleaseChainBond(c.ChainID)
			}
			return fmt.Errorf("consume bond hold %q: %w", c.HoldID, err)
		}
	}
	// Only now mutate the in-memory registry and persist it. The hold has already
	// been durably consumed, so a failure here still leaves the chain unregistered
	// and a retry re-applies the same idempotent consume.
	if err := o.checkpoint.registry.Register(c); err != nil {
		if locked {
			_ = o.economicsEngine.ReleaseChainBond(c.ChainID)
		}
		return err
	}
	if err := o.persistRegistry(); err != nil {
		if locked {
			_ = o.economicsEngine.ReleaseChainBond(c.ChainID)
		}
		return fmt.Errorf("persist registry: %w", err)
	}
	return nil
}

// SetChainVerificationKey enrolls a SNARK verification key + preferred proof
// system for a registered chain. After this, the Oracle
// accepts groth16/plonk finality records for the chain; hashchain-v0 needs no key.
func (o *Oracle) SetChainVerificationKey(chainID, proofSystem string, vk []byte) error {
	if err := o.checkpoint.registry.SetVerificationKey(chainID, proofSystem, vk); err != nil {
		return err
	}
	return o.persistRegistry()
}

func (o *Oracle) GetChainRegistration(chainID string) (*types.ChainRegistration, bool) {
	reg, ok := o.checkpoint.registry.Get(chainID)
	if !ok {
		return nil, false
	}
	copyReg := *reg
	copyReg.Authors = append([]types.RegisteredAuthor(nil), reg.Authors...)
	copyReg.VerificationKey = append([]byte(nil), reg.VerificationKey...)
	return &copyReg, true
}

// RotateChain applies a quorum-signed author-set rotation (POST /oracle/v3/registry/rotate).
func (o *Oracle) RotateChain(c *types.ChainRegistration) error {
	// D10 hard-disable: an authority chain's author is its long-term key and must
	// never be rotated to a session key (or any other key) through registry
	// rotation. This is rejected at the Oracle acceptance boundary so removing the
	// server's normal rotation caller does not leave the operation open.
	if strings.HasPrefix(c.ChainID, registry.AuthorityChainPrefix) {
		return fmt.Errorf("authority chain author rotation is deprecated (D10)")
	}
	// Continuity: the rotating party must hold the current registration and prove
	// quorum over the new one. For now we require the new registration to carry
	// signatures from the existing author set (verified against the live registry).
	cur, ok := o.checkpoint.registry.Get(c.ChainID)
	if !ok {
		return fmt.Errorf("chain %s not registered", c.ChainID)
	}
	if err := verifyRegistryRotation(cur, c); err != nil {
		return err
	}
	// Author rotation cannot silently replace, release, or replenish the
	// economics-backed bond; that requires a separate governance operation.
	c.Bond = cur.Bond
	c.BondOwner = cur.BondOwner
	c.BondRemaining = cur.BondRemaining
	c.BondSlashed = cur.BondSlashed
	if err := o.checkpoint.registry.Register(c); err != nil {
		return err
	}
	return o.persistRegistry()
}

// SubmitCheckpoint verifies the checkpoint against the registry and, on success,
// appends a LeafCheckpoint to the MMR and records its position. It enforces the
// 5-step admission (merkle-math.md §3.3c).
func (o *Oracle) SubmitCheckpoint(cp *types.Checkpoint) (*types.CheckpointRecord, error) {
	o.checkpoint.mu.Lock()
	committed := false
	defer func() {
		o.checkpoint.mu.Unlock()
		// Head production takes a checkpoint read lock to build its snapshot.
		// It must run after releasing the write lock held during admission.
		if committed && o.replication != nil && o.Mode() == ModeActive {
			if _, _, err := o.replication.ProduceHeadIfChanged(); err != nil {
				o.logger.Warn("replication head not produced after commit", zap.Error(err))
			}
		}
	}()

	if err := o.checkpoint.registry.VerifyCheckpointQuorum(cp); err != nil {
		return nil, err
	}
	// Only a REJECTED record may be replaced (the chain re-posting a range after
	// a window miss rewound its cursor). A provisional or final record is never
	// overwritten (FINDINGS H2/M2).
	if have, ok := o.checkpoint.records[recordKey(cp.ChainID, cp.StartHeight)]; ok && have.Status != types.CheckpointRejected {
		return nil, fmt.Errorf("checkpoint %s/%d already recorded (%s)", cp.ChainID, cp.StartHeight, have.Status)
	}

	// Build the stable leaf payload: canonical checkpoint body (no signatures).
	leafData, err := json.Marshal(cp.CanonicalBytes())
	if err != nil {
		return nil, fmt.Errorf("marshal checkpoint leaf: %w", err)
	}
	pos, leaf := o.appendAuditLeafLocked(leafData)

	receivedAt := time.Now().UTC()
	rec := &types.CheckpointRecord{
		Checkpoint:  *cp,
		MMRPosition: pos,
		LeafHash:    [32]byte(leaf),
		Status:      types.CheckpointProvisional,
		ReceivedAt:  receivedAt,
		FinalBy:     receivedAt.Add(proofWindowFor(o, cp.ChainID)),
	}

	o.checkpoint.records[recordKey(cp.ChainID, cp.StartHeight)] = rec

	// Advance the registry continuity cursor.
	_ = o.checkpoint.registry.Advance(cp.ChainID, cp.EndHeight, cp.Digest())

	if err := o.persistCheckpointLocked(); err != nil {
		return nil, err
	}
	// Commit the audit leaf into the Oracle AppHash and persist it so
	// the AppHash recovers across restarts. The Oracle runs non-validator, so
	// this must be done at admission time (the consensus loop does not commit).
	if err := o.commitAuditMMR(); err != nil {
		return nil, err
	}
	committed = true
	o.logger.Info("checkpoint admitted",
		zap.String("chain_id", cp.ChainID),
		zap.Uint64("start", cp.StartHeight),
		zap.Uint64("end", cp.EndHeight),
		zap.Uint64("mmr_position", pos),
	)
	return rec, nil
}

// proofWindowFor returns the wall-clock dispute/finality window for chainID
// (registry.ChainRegistration.ProofWindow is in seconds — see its doc
// comment), falling back to registry.DefaultProofWindow when the chain did
// not specify its own.
func proofWindowFor(o *Oracle, chainID string) time.Duration {
	seconds := registry.DefaultProofWindow
	if reg, ok := o.checkpoint.registry.Get(chainID); ok && reg.ProofWindow > 0 {
		seconds = reg.ProofWindow
	}
	return time.Duration(seconds) * time.Second
}

// ProjectRollup bridges a legacy, unsigned RollupRecord into the new checkpoint
// MMR (see merkle-math.md): it appends a provisional checkpoint leaf WITHOUT
// requiring the author quorum (legacy rollups carry no signatures), so the same
// MMR/AppHash that anchors signed checkpoints also covers rollup history. The
// record's Source is tagged "rollup:<id>" and it is never promoted to final.
func (o *Oracle) ProjectRollup(rec *types.RollupRecord) (*types.CheckpointRecord, error) {
	o.checkpoint.mu.Lock()
	committed := false
	defer func() {
		o.checkpoint.mu.Unlock()
		if committed && o.replication != nil && o.Mode() == ModeActive {
			if _, _, err := o.replication.ProduceHeadIfChanged(); err != nil {
				o.logger.Warn("replication head not produced after commit", zap.Error(err))
			}
		}
	}()

	var root [32]byte
	if b, err := hex.DecodeString(strip0x(rec.BatchRoot)); err == nil && len(b) == 32 {
		copy(root[:], b)
	}

	// Projections live in their own keyspace (FINDINGS H2). Re-projecting the
	// same rollup is idempotent; a different rollup for the same start is a
	// conflict and is refused rather than overwriting the earlier projection.
	if have, ok := o.checkpoint.records[rollupRecordKey(rec.ChainID, rec.StartHeight)]; ok {
		if have.Source == "rollup:"+rec.ID {
			return have, nil
		}
		return nil, fmt.Errorf("rollup projection %s/%d already recorded from %q", rec.ChainID, rec.StartHeight, have.Source)
	}

	cp := &types.Checkpoint{
		SchemaVersion: "knirv.checkpoint.v1.rollup",
		ChainID:       rec.ChainID,
		StartHeight:   rec.StartHeight,
		EndHeight:     rec.EndHeight,
		Root:          root,
		Proposer:      "rollup:" + rec.ID,
	}

	leafData, err := json.Marshal(cp.CanonicalBytes())
	if err != nil {
		return nil, fmt.Errorf("marshal rollup leaf: %w", err)
	}
	pos, leaf := o.appendAuditLeafLocked(leafData)

	receivedAt := time.Now().UTC()
	record := &types.CheckpointRecord{
		Checkpoint:  *cp,
		MMRPosition: pos,
		LeafHash:    [32]byte(leaf),
		Status:      types.CheckpointProvisional,
		ReceivedAt:  receivedAt,
		FinalBy:     receivedAt.Add(time.Duration(registry.DefaultProofWindow) * time.Second),
		Source:      "rollup:" + rec.ID,
	}

	o.checkpoint.records[recordKeyFor(record)] = record

	if err := o.persistCheckpointLocked(); err != nil {
		return nil, err
	}
	// Commit the projected rollup leaf into the AppHash and persist it.
	if err := o.commitAuditMMR(); err != nil {
		return nil, err
	}
	committed = true
	o.logger.Info("rollup projected to checkpoint leaf",
		zap.String("rollup_id", rec.ID),
		zap.Uint64("mmr_position", pos),
	)
	return record, nil
}

// appendAuditLeafLocked is the only checkpoint-pipeline append path. The
// consensus application and proof index share checkpoint.mmr, so this performs
// one mutation and records the corresponding leaf for recovery.
func (o *Oracle) appendAuditLeafLocked(leafData []byte) (uint64, mmr.Hash) {
	if o.consensusEngine != nil {
		o.consensusEngine.SetAuditMMR(o.checkpoint.mmr)
		// AddAuditLeaf returns the MMR bag root, not the leaf. Only the leaf is
		// recorded, so the leaf log stays a list of leaves (a bag root in it made
		// every restart after the first leaf look like missing audit leaves).
		pos, _ := o.consensusEngine.AddAuditLeaf(leafData)
		leaf := mmr.LeafHash(leafData)
		o.checkpoint.leafLog = append(o.checkpoint.leafLog, leaf)
		return pos, leaf
	}
	leaf := mmr.LeafHash(leafData)
	pos, _ := o.checkpoint.mmr.AddRaw(leaf)
	o.checkpoint.leafLog = append(o.checkpoint.leafLog, leaf)
	return pos, leaf
}

func strip0x(s string) string {
	if len(s) >= 2 && s[0] == '0' && (s[1] == 'x' || s[1] == 'X') {
		return s[2:]
	}
	return s
}

// GetCheckpointRecords returns all admitted checkpoint records for a chain.
func (o *Oracle) GetCheckpointRecords(chainID string) []*types.CheckpointRecord {
	o.checkpoint.mu.RLock()
	defer o.checkpoint.mu.RUnlock()
	out := make([]*types.CheckpointRecord, 0)
	for _, r := range o.checkpoint.records {
		if r.Checkpoint.ChainID == chainID {
			out = append(out, r)
		}
	}
	return out
}

// MMRRoot returns the current bagged MMR root (the Oracle AppHash source).
func (o *Oracle) MMRRoot() mmr.Hash {
	o.checkpoint.mu.RLock()
	defer o.checkpoint.mu.RUnlock()
	return o.checkpoint.mmr.BagRoot()
}

// CheckpointCount returns the number of admitted checkpoint leaves in the MMR.
func (o *Oracle) CheckpointCount() uint64 {
	o.checkpoint.mu.RLock()
	defer o.checkpoint.mu.RUnlock()
	return o.checkpoint.mmr.Size()
}

// MMRProof returns an inclusion proof for the leaf at the given index.
func (o *Oracle) MMRProof(index uint64) (mmr.Proof, error) {
	o.checkpoint.mu.RLock()
	defer o.checkpoint.mu.RUnlock()
	return o.checkpoint.mmr.GenerateProof(index)
}

// --- persistence ---

func (o *Oracle) persistRegistry() error {
	return o.checkpoint.registry.Persist() // path already set by registry.Load
}

func (o *Oracle) persistCheckpointLocked() error {
	if o.checkpoint.recordsPath == "" {
		return nil
	}
	recs := make([]*types.CheckpointRecord, 0, len(o.checkpoint.records))
	for _, r := range o.checkpoint.records {
		recs = append(recs, r)
	}
	payload, err := json.MarshalIndent(recs, "", "  ")
	if err != nil {
		return err
	}
	if err := writeAtomic(o.checkpoint.recordsPath, payload); err != nil {
		return err
	}
	leaves := make([]mmr.Hash, len(o.checkpoint.leafLog))
	copy(leaves, o.checkpoint.leafLog)
	lpayload, err := json.MarshalIndent(leaves, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(o.checkpoint.leafLogPath, lpayload)
}

func writeAtomic(path string, payload []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, payload, 0644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// verifyRegistryRotation checks that the new registration's author set signed
// over the new registration body with quorum against the current set. The
// rotation body carries AuthorSigs in the same shape as checkpoints.
func verifyRegistryRotation(cur *types.ChainRegistration, next *types.ChainRegistration) error {
	digest, err := types.ChainRegistrationDigest(next)
	if err != nil {
		return err
	}
	return registry.VerifySignatureQuorum(cur, digest, next.RotationSigs)
}
