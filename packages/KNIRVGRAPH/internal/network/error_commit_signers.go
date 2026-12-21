package network

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
	"go.uber.org/zap"
)

// ErrorCommitSignersSchema tags the signer trust-store file.
const ErrorCommitSignersSchema = "knirv.error-commit-signers.v1"

// ErrorCommitVerifyFunc checks an error commit's signature. RPCServer calls it
// for every POST /graph/errors/commit. Nil refuses every error commit.
type ErrorCommitVerifyFunc func(signerID string, payload []byte, signature string) error

// ErrorCommitSignersFile is the signer trust-store file format:
//
//	{
//	  "schema_version": "knirv.error-commit-signers.v1",
//	  "chain_id": "knirv-1",
//	  "signers": [
//	    {"signer_id": "knirv-cli", "address": "knirv1..."}
//	  ]
//	}
//
// signer_id is the name an error commit carries. address is the canonical
// lowercase bech32 SDK address (prefix "knirv") that must sign for it. chain_id
// is the chain the signed messages must name. Unknown fields are refused.
type ErrorCommitSignersFile struct {
	SchemaVersion string                   `json:"schema_version"`
	ChainID       string                   `json:"chain_id"`
	Signers       []ErrorCommitSignerEntry `json:"signers"`
}

// ErrorCommitSignerEntry binds one signer_id to the address allowed to sign for it.
type ErrorCommitSignerEntry struct {
	SignerID string `json:"signer_id"`
	Address  string `json:"address"`
}

// signerAddressMap is the resolver built from a validated trust-store file.
type signerAddressMap map[string]string

// ResolveErrorCommitSigner returns the address registered for signerID.
func (m signerAddressMap) ResolveErrorCommitSigner(signerID string) (string, bool) {
	address, ok := m[signerID]
	return address, ok
}

// ParseErrorCommitSigners validates trust-store bytes and returns the verifier
// they describe. Every malformed input is refused and nothing is partly loaded:
// bad JSON, unknown or trailing fields, a wrong schema, a missing chain_id, an
// empty signer list, an empty or padded signer_id, a duplicate signer_id, an
// address that is not a canonical knirv address, or an address bound to two
// signers.
func ParseErrorCommitSigners(data []byte) (*ErrorCommitVerifier, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var file ErrorCommitSignersFile
	if err := dec.Decode(&file); err != nil {
		return nil, fmt.Errorf("error commit signer file is not valid JSON: %w", err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return nil, errors.New("error commit signer file has data after the JSON object")
	}
	if file.SchemaVersion != ErrorCommitSignersSchema {
		return nil, fmt.Errorf("error commit signer file schema %q, want %q", file.SchemaVersion, ErrorCommitSignersSchema)
	}
	if file.ChainID == "" || strings.TrimSpace(file.ChainID) != file.ChainID {
		return nil, errors.New("error commit signer file chain_id must be non-empty with no surrounding space")
	}
	if len(file.Signers) == 0 {
		return nil, errors.New("error commit signer file lists no signers")
	}
	resolver := make(signerAddressMap, len(file.Signers))
	ownerOf := make(map[string]string, len(file.Signers))
	for i, entry := range file.Signers {
		if entry.SignerID == "" || strings.TrimSpace(entry.SignerID) != entry.SignerID {
			return nil, fmt.Errorf("signers[%d]: signer_id must be non-empty with no surrounding space", i)
		}
		if _, dup := resolver[entry.SignerID]; dup {
			return nil, fmt.Errorf("signers[%d]: duplicate signer_id %q", i, entry.SignerID)
		}
		if err := checkCanonicalAddress(entry.Address); err != nil {
			return nil, fmt.Errorf("signers[%d] (%q): %w", i, entry.SignerID, err)
		}
		if other, dup := ownerOf[entry.Address]; dup {
			return nil, fmt.Errorf("signers[%d]: address already bound to signer %q", i, other)
		}
		resolver[entry.SignerID] = entry.Address
		ownerOf[entry.Address] = entry.SignerID
	}
	return NewErrorCommitVerifier(resolver, file.ChainID), nil
}

// checkCanonicalAddress accepts only the canonical lowercase bech32 form of a
// knirv SDK address: a valid 20-byte payload that re-encodes to the same string.
func checkCanonicalAddress(address string) error {
	if address == "" {
		return errors.New("address is empty")
	}
	raw, err := knirvsigning.DecodeAddress(address, knirvsigning.DefaultAddressPrefix)
	if err != nil {
		return fmt.Errorf("address is not a valid knirv bech32 address: %w", err)
	}
	canonical, err := knirvsigning.EncodeAddress(raw, knirvsigning.DefaultAddressPrefix)
	if err != nil || canonical != address {
		return errors.New("address is not in canonical lowercase bech32 form")
	}
	return nil
}

// LoadErrorCommitVerifier reads and validates the trust-store file at path.
func LoadErrorCommitVerifier(path string) (*ErrorCommitVerifier, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("error commit signer file path is empty")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read error commit signer file: %w", err)
	}
	v, err := ParseErrorCommitSigners(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return v, nil
}

// SetErrorCommitVerifier installs the error-commit signature check. Nil refuses
// every error commit.
func (rpc *RPCServer) SetErrorCommitVerifier(v ErrorCommitVerifyFunc) {
	rpc.commitVerify = v
}

// LoadErrorCommitTrustStore installs the signer trust store from the configured
// path. An empty path installs nothing, so every error commit is refused (fail
// closed). A configured path that does not load is returned as an error; the
// startup caller decides, see LoadErrorCommitTrustStoreOrDegrade.
func (rpc *RPCServer) LoadErrorCommitTrustStore(path string) error {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	v, err := LoadErrorCommitVerifier(path)
	if err != nil {
		return err
	}
	rpc.SetErrorCommitVerifier(v.VerifyCommit)
	return nil
}

// loadErrorCommitTrustStoreWithCortex loads the static file and, when configured,
// installs the Cortex signer source behind it (T-241 U0b).
func (rpc *RPCServer) loadErrorCommitTrustStoreWithCortex(path string, getenv func(string) string, logger *zap.Logger) error {
	src, err := cortexSignerSourceFromEnv(getenv)
	if err != nil {
		return fmt.Errorf("cortex signer source: %w", err)
	}
	if src == nil {
		return rpc.LoadErrorCommitTrustStore(path)
	}
	if strings.TrimSpace(path) == "" {
		return errors.New("cortex signer source is configured but no signer trust-store file gives the chain_id")
	}
	v, err := LoadErrorCommitVerifier(path)
	if err != nil {
		return err
	}
	static, ok := v.resolver.(signerAddressMap)
	if !ok {
		return errors.New("signer trust-store file did not give a static signer map")
	}
	return rpc.installCortexSignerSource(v, static, src, logger)
}

// LoadErrorCommitTrustStoreOrDegrade is the startup loader. It never stops the
// node. A configured file that is missing, empty or bad is logged at error level
// and recorded: every error commit is then refused with a reason, and health
// reports the verifier as degraded. Q461 covers error commits only.
func (rpc *RPCServer) LoadErrorCommitTrustStoreOrDegrade(path string, logger *zap.Logger) {
	rpc.loadErrorCommitTrustStoreOrDegrade(path, os.Getenv, logger)
}

// loadErrorCommitTrustStoreOrDegrade is LoadErrorCommitTrustStoreOrDegrade with
// the env reader injected. T-241 U0b: when KNIRV_CORTEX_SIGNERS_URL is set the
// backend Cortex signer source is added behind the static file (which still
// gives the chain id and the service signers). A source that cannot be built,
// a URL with no static file, or a signer_id in both sources degrades the store:
// every error commit is refused with a reason.
func (rpc *RPCServer) loadErrorCommitTrustStoreOrDegrade(path string, getenv func(string) string, logger *zap.Logger) {
	err := rpc.loadErrorCommitTrustStoreWithCortex(path, getenv, logger)
	if err != nil {
		logger.Error("ERROR COMMIT SIGNER TRUST STORE NOT LOADED: every error commit will be refused",
			zap.String("path", path), zap.Error(err))
		rpc.commitVerify = nil
		rpc.commitVerifyErr = err
		return
	}
	if rpc.commitVerify == nil {
		logger.Warn("no error commit signer trust store configured: every error commit will be refused")
	}
}
