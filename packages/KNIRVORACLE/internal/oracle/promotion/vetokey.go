package promotion

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/guiperry/knirv-sdk-go/signing"
)

// Owner veto key chain (design §13.1, §14.1-§14.3; OQ-44 = A, OQ-46 = A).
//
// The first veto key comes only from the network genesis (key epoch 0). OQ-46 = A:
// there is no install record, so a network whose genesis carries no
// owner_veto_key has no veto key and D degrades to B (quorum only). Every later
// key is a rotation signed by the current key under domain knirv.oracle, purpose
// promotion-veto-key-rotate (OQ-44 = A: the label is registered in the SDK
// reserved table at its next update; the core does not gate on the table).
const (
	// VetoKeyRotationSchema is the rotation payload schema (§13.1).
	VetoKeyRotationSchema = "knirv.oracle.promotion-veto-key.v1"
	// PurposeVetoKeyRotate is the SDK purpose of a rotation (OQ-44 = A).
	PurposeVetoKeyRotate = "promotion-veto-key-rotate"
	// MaxVetoKeyRotations bounds the chain a caller may hand in.
	MaxVetoKeyRotations = 1024
	// compressedKeyHexLen is a compressed secp256k1 public key in hex.
	compressedKeyHexLen = 66
)

var (
	// ErrNoVetoKey: the genesis carries no owner_veto_key, so no veto exists
	// (OQ-46 = A; D degrades to B).
	ErrNoVetoKey = errors.New("promotion: no owner veto key (genesis carries none)")
	// ErrVetoKeyChain: a rotation does not chain from the genesis key.
	ErrVetoKeyChain = errors.New("promotion: veto key chain broken")
	// ErrVetoKeyIsRoot: the Oracle root key can never be the veto key (§16.1).
	ErrVetoKeyIsRoot = errors.New("promotion: the root key cannot be the veto key")
	// ErrVetoKeyRollback: a chain ends below the veto-key high-water, or at the
	// same key epoch with a different key (§14.1).
	ErrVetoKeyRollback = errors.New("promotion: veto key rollback or fork")
)

// VetoKey is a chained veto key: a compressed secp256k1 public key in lowercase
// hex and its key epoch (0 = the genesis key). The zero value means "none".
type VetoKey struct {
	KeyEpoch uint64 `json:"key_epoch"`
	Key      string `json:"key"`
}

// IsZero reports whether no veto key is held.
func (k VetoKey) IsZero() bool { return k.Key == "" }

// VetoKeyRotation is the signed rotation payload (§13.1).
type VetoKeyRotation struct {
	Schema        string `json:"schema"`
	NetworkID     string `json:"network_id"`
	OracleChainID string `json:"oracle_chain_id"`
	OldKey        string `json:"old_key"`
	NewKey        string `json:"new_key"`
	KeyEpoch      uint64 `json:"key_epoch"`
	Nonce         string `json:"nonce"`
}

// Payload is the canonical bytes a rotation signs: the struct in field order.
func (r VetoKeyRotation) Payload() ([]byte, error) { return json.Marshal(r) }

// SignVetoKeyRotation signs r with the current veto key's private key through
// SDK canonical signing. Owner tooling and tests use it; the Oracle never holds
// a veto private key.
func SignVetoKeyRotation(currentKeyPriv []byte, r VetoKeyRotation, nonce string, issuedAt, expiresAt time.Time) (signing.SignedMessage, error) {
	payload, err := r.Payload()
	if err != nil {
		return signing.SignedMessage{}, err
	}
	return signing.SignMessage(currentKeyPriv, signing.MessageEnvelope{
		SchemaVersion: signing.MessageSchemaVersion,
		Domain:        signing.OracleDomain,
		Purpose:       PurposeVetoKeyRotate,
		ChainID:       r.OracleChainID,
		Nonce:         nonce,
		IssuedAtUnix:  issuedAt.Unix(),
		ExpiresAtUnix: expiresAt.Unix(),
		Payload:       payload,
	})
}

// ChainVetoKey walks the rotations from the genesis key and returns the current
// veto key. genesisKey is the owner_veto_key read from the verified genesis
// record ("" = none); rootKey is the Oracle root public key (compressed hex),
// which no key in the chain may equal. Each rotation must be signed by the key
// it replaces, name this network and chain, and raise key_epoch by exactly one.
// A signature is checked at its own issued-at time: a rotation stays valid as
// chain history after its envelope window.
func ChainVetoKey(networkID, chainID, genesisKey, rootKey string, rotations []signing.SignedMessage) (VetoKey, error) {
	if err := checkID("network_id", networkID); err != nil {
		return VetoKey{}, err
	}
	if err := checkID("oracle_chain_id", chainID); err != nil {
		return VetoKey{}, err
	}
	if err := checkVetoKey("root key", rootKey); err != nil {
		return VetoKey{}, err
	}
	if genesisKey == "" {
		if len(rotations) > 0 {
			return VetoKey{}, fmt.Errorf("%w: rotations without a genesis key", ErrVetoKeyChain)
		}
		return VetoKey{}, ErrNoVetoKey
	}
	if len(rotations) > MaxVetoKeyRotations {
		return VetoKey{}, fmt.Errorf("%w: %d rotations, limit %d", ErrVetoKeyChain, len(rotations), MaxVetoKeyRotations)
	}
	if err := checkVetoKey("genesis veto key", genesisKey); err != nil {
		return VetoKey{}, err
	}
	cur := VetoKey{KeyEpoch: 0, Key: genesisKey}
	if cur.Key == rootKey {
		return VetoKey{}, ErrVetoKeyIsRoot
	}
	for i, msg := range rotations {
		next, err := verifyRotation(networkID, chainID, rootKey, cur, msg)
		if err != nil {
			return VetoKey{}, fmt.Errorf("rotation %d: %w", i, err)
		}
		cur = next
	}
	return cur, nil
}

func verifyRotation(networkID, chainID, rootKey string, cur VetoKey, msg signing.SignedMessage) (VetoKey, error) {
	if hex.EncodeToString(msg.PublicKey) != cur.Key {
		return VetoKey{}, fmt.Errorf("%w: not signed by the current veto key", ErrVetoKeyChain)
	}
	env, err := signing.ParseMessageEnvelope(msg.Envelope)
	if err != nil {
		return VetoKey{}, fmt.Errorf("%w: envelope: %v", ErrVetoKeyChain, err)
	}
	dec := json.NewDecoder(bytes.NewReader(env.Payload))
	dec.DisallowUnknownFields()
	var r VetoKeyRotation
	if err := dec.Decode(&r); err != nil {
		return VetoKey{}, fmt.Errorf("%w: payload: %v", ErrVetoKeyChain, err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return VetoKey{}, fmt.Errorf("%w: trailing data in payload", ErrVetoKeyChain)
	}
	canon, err := r.Payload()
	if err != nil || !bytes.Equal(canon, env.Payload) {
		return VetoKey{}, fmt.Errorf("%w: payload is not canonical", ErrVetoKeyChain)
	}
	switch {
	case r.Schema != VetoKeyRotationSchema:
		return VetoKey{}, fmt.Errorf("%w: schema %q", ErrVetoKeyChain, r.Schema)
	case r.NetworkID != networkID || r.OracleChainID != chainID:
		return VetoKey{}, fmt.Errorf("%w: rotation for another network or chain", ErrVetoKeyChain)
	case r.OldKey != cur.Key:
		return VetoKey{}, fmt.Errorf("%w: old_key is not the current veto key", ErrVetoKeyChain)
	case r.KeyEpoch != cur.KeyEpoch+1:
		return VetoKey{}, fmt.Errorf("%w: key_epoch %d after %d", ErrVetoKeyChain, r.KeyEpoch, cur.KeyEpoch)
	}
	if err := checkID("nonce", r.Nonce); err != nil {
		return VetoKey{}, fmt.Errorf("%w: %v", ErrVetoKeyChain, err)
	}
	if err := checkVetoKey("new_key", r.NewKey); err != nil {
		return VetoKey{}, fmt.Errorf("%w: %v", ErrVetoKeyChain, err)
	}
	if r.NewKey == cur.Key {
		return VetoKey{}, fmt.Errorf("%w: new_key equals old_key", ErrVetoKeyChain)
	}
	if r.NewKey == rootKey {
		return VetoKey{}, ErrVetoKeyIsRoot
	}
	if err := signing.VerifyMessagePayload(msg, signing.OracleDomain, PurposeVetoKeyRotate, chainID, env.Payload, time.Unix(env.IssuedAtUnix, 0)); err != nil {
		return VetoKey{}, fmt.Errorf("%w: signature: %v", ErrVetoKeyChain, err)
	}
	return VetoKey{KeyEpoch: r.KeyEpoch, Key: r.NewKey}, nil
}

// checkVetoKey requires a compressed secp256k1 public key in lowercase hex.
func checkVetoKey(field, v string) error {
	if len(v) != compressedKeyHexLen || (v[:2] != "02" && v[:2] != "03") {
		return invalid("%s must be a compressed public key (%d lowercase hex characters)", field, compressedKeyHexLen)
	}
	raw, err := hex.DecodeString(v)
	if err != nil || hex.EncodeToString(raw) != v {
		return invalid("%s must be lowercase hex", field)
	}
	return nil
}
