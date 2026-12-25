package tunnel

// Gateway resource ticket gate configuration (Q509 Unit A). The Oracle root PUBLIC
// keys and the chain id come from this configuration, never from a request or a
// ticket. A key that is not configured is not trusted: a ticket signed by it is
// refused by the gate (signing.ErrTicketWrongSigner). Owner rule: nothing needs a
// value from the owner to start, except the root keys themselves: with none
// configured there is no gate (fail closed), which is the only possible safe default.
//
// DORMANT: nothing loads this file in production yet (the plumbing in server.go is
// held, Q454).
//
// Example (JSON):
//
//	{"chain_id": "knirv-testnet-1",
//	 "trusted_root_keys": ["02<64 hex>", "03<64 hex>"],
//	 "min_root_epoch": 0,
//	 "relay_resource": "knirv://gateway/tunnel/relay", "relay_action": "open", "relay_audience": "gateway"}

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

var (
	// ErrGateConfigChainID is returned when neither the configuration nor the
	// default names a chain id (a ticket cannot be bound to a chain).
	ErrGateConfigChainID = errors.New("resource ticket gate config has no chain id (fail closed)")
	// ErrGateConfigRootKey is returned for a trusted root key that is not a hex
	// compressed secp256k1 public key (33 bytes, prefix 02 or 03).
	ErrGateConfigRootKey = errors.New("resource ticket gate config: trusted root key is not a compressed secp256k1 key")
	// ErrGateConfigSyntax is returned for a configuration that is not one strict JSON object.
	ErrGateConfigSyntax = errors.New("resource ticket gate config is not valid strict JSON")
)

const maxGateConfigBytes = 64 << 10

// GateConfig is the gateway's resource ticket gate configuration.
type GateConfig struct {
	// ChainID defaults to the gateway's configured chain id (Build's argument).
	ChainID string `json:"chain_id,omitempty"`
	// TrustedRootKeys are hex compressed secp256k1 public keys: the Oracle root
	// key and any promoted-bootnode keys. At least one is required.
	TrustedRootKeys []string `json:"trusted_root_keys"`
	// MinRootEpoch is the accepted root epoch floor. The default 0 asserts nothing
	// (Q459b: no epoch assertions until an owner-confirmed source exists).
	MinRootEpoch uint64 `json:"min_root_epoch,omitempty"`
	// HeadNetworkID is the replication network id a head must name before its
	// epoch can raise the floor (owner OQ-40 = A: the verified signed replication
	// head is the epoch source). Empty: the gateway learns no epoch from heads.
	HeadNetworkID string `json:"head_network_id,omitempty"`
	// OracleHeadURLs are extra replication-head sources (T-222 v3-b): base URLs of
	// a promoted active or replica, from config only, never discovered from a push.
	// Empty means the local Oracle socket and the upstream gateway only.
	OracleHeadURLs []string `json:"oracle_head_urls,omitempty"`
	// RelayResource, RelayAction and RelayAudience override the built-in relay scope.
	RelayResource string `json:"relay_resource,omitempty"`
	RelayAction   string `json:"relay_action,omitempty"`
	RelayAudience string `json:"relay_audience,omitempty"`
}

// LoadGateConfig parses one strict JSON gate configuration (unknown fields and
// trailing data are refused; at most 64 KiB).
func LoadGateConfig(data []byte) (*GateConfig, error) {
	if len(data) == 0 || len(data) > maxGateConfigBytes {
		return nil, ErrGateConfigSyntax
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var c GateConfig
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrGateConfigSyntax, err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, ErrGateConfigSyntax
	}
	return &c, nil
}

// Build constructs the gate and the relay scope. defaultChainID is the gateway's
// configured chain id, used when the configuration names none. It fails closed: no
// chain id, no root keys, or a malformed root key gives no gate.
func (c *GateConfig) Build(defaultChainID string) (*ResourceTicketGate, RelayAdmission, error) {
	if c == nil {
		return nil, RelayAdmission{}, ErrResourceTicketNoRoots
	}
	chain := c.ChainID
	if chain == "" {
		chain = defaultChainID
	}
	if chain == "" {
		return nil, RelayAdmission{}, ErrGateConfigChainID
	}
	if len(c.TrustedRootKeys) == 0 {
		return nil, RelayAdmission{}, ErrResourceTicketNoRoots
	}
	roots := make([][]byte, 0, len(c.TrustedRootKeys))
	seen := map[string]bool{}
	for _, h := range c.TrustedRootKeys {
		raw, err := hex.DecodeString(h)
		if err != nil || len(raw) != 33 || (raw[0] != 0x02 && raw[0] != 0x03) {
			return nil, RelayAdmission{}, ErrGateConfigRootKey
		}
		if seen[string(raw)] {
			continue
		}
		seen[string(raw)] = true
		roots = append(roots, raw)
	}
	adm, err := RelayAdmission{Resource: c.RelayResource, Action: c.RelayAction, Audience: c.RelayAudience}.withDefaults()
	if err != nil {
		return nil, RelayAdmission{}, err
	}
	g, err := NewResourceTicketGate(chain, roots, c.MinRootEpoch)
	if err != nil {
		return nil, RelayAdmission{}, err
	}
	return g, adm, nil
}
