package oracle

import (
	"encoding/hex"
	"testing"

	signing "github.com/guiperry/knirv-sdk-go/signing"
	"github.com/knirvcorp/knirvoracle/internal/oracle/crypto"
)

// newRootSignerForTest builds a local signer without ever logging key material.
func newRootSignerForTest(t *testing.T) signing.RemoteSigner {
	t.Helper()
	key, err := crypto.GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := hex.DecodeString(key.PrivateKeyHex())
	if err != nil {
		t.Fatal(err)
	}
	signer, err := signing.NewLocalSigner(raw)
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

func TestRootSignerActiveReturnsSigner(t *testing.T) {
	signer := newRootSignerForTest(t)
	o := &Oracle{config: &OracleConfig{Mode: ModeActive}, replication: &ReplicationSource{signer: signer}}
	got := o.RootSigner()
	if got == nil {
		t.Fatal("active node: RootSigner() returned nil, want the replication signer")
	}
	if got.Address() != signer.Address() {
		t.Fatal("active node: RootSigner() returned a different signer")
	}
}

func TestRootSignerStandbyReturnsNil(t *testing.T) {
	signer := newRootSignerForTest(t)
	o := &Oracle{config: &OracleConfig{Mode: ModeStandby}, replication: &ReplicationSource{signer: signer}}
	if got := o.RootSigner(); got != nil {
		t.Fatal("standby node: RootSigner() must return nil (active mode only)")
	}
}

func TestRootSignerNilReplicationOrOracleReturnsNil(t *testing.T) {
	var nilOracle *Oracle
	if nilOracle.RootSigner() != nil {
		t.Fatal("nil oracle: RootSigner() must return nil")
	}
	o := &Oracle{config: &OracleConfig{Mode: ModeActive}}
	if o.RootSigner() != nil {
		t.Fatal("active node without replication: RootSigner() must return nil")
	}
}
