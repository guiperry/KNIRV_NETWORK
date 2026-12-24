package promotion

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
)

// HighWaterSchema is the epoch_high_water.json schema. v2 adds the owner veto
// key high-water, fsynced in the same file as the epoch (design §14.1). v1 was
// never applied, so no v1 file exists to read.
const HighWaterSchema = "knirv.oracle.epoch-high-water.v2"

const maxHighWaterBytes = 4096

// Class is how a verified head's epoch relates to the high-water (design §3.6,
// n1). E2 maps it to follower actions.
type Class string

const (
	// ClassStale: head.Epoch < high-water. Refuse as stale_epoch, keep state,
	// never mark diverged.
	ClassStale Class = "stale_epoch"
	// ClassSame: head.Epoch == high-water. The normal Compare path.
	ClassSame Class = "same_epoch"
	// ClassNext: head.Epoch == high-water+1, or the first head on an empty
	// high-water. Accept, then Raise.
	ClassNext Class = "next_epoch"
	// ClassGap: head.Epoch > high-water+1. Pause and page; never accept.
	ClassGap Class = "epoch_gap"
	// ClassInvalid: head.Epoch == 0.
	ClassInvalid Class = "invalid_epoch"
)

type highWaterFile struct {
	Schema        string `json:"schema"`
	NetworkID     string `json:"network_id"`
	OracleChainID string `json:"oracle_chain_id"`
	Epoch         uint64 `json:"epoch"`
	VetoKeyEpoch  uint64 `json:"veto_key_epoch,omitempty"`
	VetoKey       string `json:"veto_key,omitempty"`
}

// HighWater is a replica's durable, raise-only epoch high-water for one
// (network_id, oracle_chain_id). It is safe for concurrent use.
type HighWater struct {
	mu        sync.Mutex
	path      string
	networkID string
	chainID   string
	epoch     uint64
	vetoKey   VetoKey
}

// OpenHighWater loads dir/epoch_high_water.json for (networkID, chainID).
// A missing file starts at 0 (bootstrap, n3); a file for another network or
// chain, an unknown schema or a corrupt file refuses (fail closed).
func OpenHighWater(dir, networkID, chainID string) (*HighWater, error) {
	if err := checkID("network_id", networkID); err != nil {
		return nil, err
	}
	if err := checkID("oracle_chain_id", chainID); err != nil {
		return nil, err
	}
	h := &HighWater{path: filepath.Join(dir, HighWaterFile), networkID: networkID, chainID: chainID}
	data, err := readCapped(h.path, maxHighWaterBytes)
	if errors.Is(err, os.ErrNotExist) {
		return h, nil
	}
	if err != nil {
		return nil, fmt.Errorf("promotion: read high-water: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var f highWaterFile
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("promotion: decode high-water: %w", err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return nil, fmt.Errorf("promotion: trailing data in high-water")
	}
	if f.Schema != HighWaterSchema {
		return nil, fmt.Errorf("promotion: high-water schema %q", f.Schema)
	}
	if f.NetworkID != networkID || f.OracleChainID != chainID {
		return nil, ErrWrongNetwork
	}
	if f.Epoch == 0 && f.VetoKey == "" {
		return nil, fmt.Errorf("promotion: persisted high-water: %w", ErrEpochZero)
	}
	if f.VetoKey == "" && f.VetoKeyEpoch != 0 {
		return nil, fmt.Errorf("promotion: persisted high-water: veto_key_epoch without a veto_key")
	}
	if f.VetoKey != "" {
		if err := checkVetoKey("persisted veto_key", f.VetoKey); err != nil {
			return nil, err
		}
	}
	h.epoch = f.Epoch
	h.vetoKey = VetoKey{KeyEpoch: f.VetoKeyEpoch, Key: f.VetoKey}
	return h, nil
}

// Epoch returns the current high-water (0 = empty, bootstrap).
func (h *HighWater) Epoch() uint64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.epoch
}

// Bootstrap raises the high-water to the restored snapshot's head epoch when
// that is higher (n3: start at max(persisted, snapshot head epoch)). It never
// lowers it, so it is a Raise that tolerates an equal or lower snapshot.
func (h *HighWater) Bootstrap(snapshotHeadEpoch uint64) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if snapshotHeadEpoch <= h.epoch {
		return nil
	}
	return h.raiseLocked(snapshotHeadEpoch)
}

// Classify places a verified head's epoch against the high-water. An empty
// high-water accepts the first verified head of any epoch >= 1 (n3: bootstrap
// never pauses).
func (h *HighWater) Classify(headEpoch uint64) Class {
	h.mu.Lock()
	hw := h.epoch
	h.mu.Unlock()
	return ClassifyEpoch(hw, headEpoch)
}

// ClassifyEpoch is the pure rule behind Classify.
func ClassifyEpoch(highWater, headEpoch uint64) Class {
	switch {
	case headEpoch == 0:
		return ClassInvalid
	case highWater == 0:
		return ClassNext
	case headEpoch < highWater:
		return ClassStale
	case headEpoch == highWater:
		return ClassSame
	case headEpoch-highWater == 1:
		return ClassNext
	default:
		return ClassGap
	}
}

// Raise moves the high-water to epoch durably before memory changes. Equal is
// a no-op; lower is refused with ErrHighWaterDecrease; a jump of more than one
// above a non-empty high-water is refused (S3: exactly one per promotion).
func (h *HighWater) Raise(epoch uint64) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch ClassifyEpoch(h.epoch, epoch) {
	case ClassInvalid:
		return ErrEpochZero
	case ClassStale:
		return ErrHighWaterDecrease
	case ClassSame:
		return nil
	case ClassGap:
		return fmt.Errorf("promotion: high-water %d cannot jump to %d", h.epoch, epoch)
	}
	return h.raiseLocked(epoch)
}

func (h *HighWater) raiseLocked(epoch uint64) error {
	if err := h.writeLocked(epoch, h.vetoKey); err != nil {
		return err
	}
	h.epoch = epoch
	return nil
}

// writeLocked persists the epoch and the veto key together (§14.1).
func (h *HighWater) writeLocked(epoch uint64, vk VetoKey) error {
	body, err := json.Marshal(highWaterFile{Schema: HighWaterSchema, NetworkID: h.networkID, OracleChainID: h.chainID,
		Epoch: epoch, VetoKeyEpoch: vk.KeyEpoch, VetoKey: vk.Key})
	if err != nil {
		return err
	}
	return writeDurable(h.path, append(body, '\n'))
}

// VetoKey returns the veto-key high-water (zero = none seen). The promotion
// verifier reads the veto key from here, never from an older snapshot (§14.1).
func (h *HighWater) VetoKey() VetoKey {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.vetoKey
}

// CheckVetoKey applies the §14.1 rule to a chained key without persisting it:
// below the high-water's key epoch, or the same key epoch with a different key,
// is ErrVetoKeyRollback. An empty high-water accepts any well-formed key.
func (h *HighWater) CheckVetoKey(vk VetoKey) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	return checkVetoKeyAgainst(h.vetoKey, vk)
}

// RaiseVetoKey records a chained key (from ChainVetoKey) durably before memory
// changes. The same key at the same epoch is a no-op; a rollback or a fork is
// refused. A higher key epoch may skip several rotations: the chain itself was
// verified step by step.
func (h *HighWater) RaiseVetoKey(vk VetoKey) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := checkVetoKeyAgainst(h.vetoKey, vk); err != nil {
		return err
	}
	if vk == h.vetoKey {
		return nil
	}
	if err := h.writeLocked(h.epoch, vk); err != nil {
		return err
	}
	h.vetoKey = vk
	return nil
}

func checkVetoKeyAgainst(hw, vk VetoKey) error {
	if err := checkVetoKey("veto key", vk.Key); err != nil {
		return err
	}
	if hw.IsZero() {
		return nil
	}
	if vk.KeyEpoch < hw.KeyEpoch {
		return fmt.Errorf("%w: key epoch %d below high-water %d", ErrVetoKeyRollback, vk.KeyEpoch, hw.KeyEpoch)
	}
	if vk.KeyEpoch == hw.KeyEpoch && vk.Key != hw.Key {
		return fmt.Errorf("%w: a different key at key epoch %d", ErrVetoKeyRollback, vk.KeyEpoch)
	}
	return nil
}
