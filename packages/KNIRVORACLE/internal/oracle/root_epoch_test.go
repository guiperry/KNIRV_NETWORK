package oracle

import (
	"errors"
	"testing"
)

func TestRootEpochActiveReturnsReplicationEpoch(t *testing.T) {
	signer := newRootSignerForTest(t)
	o := &Oracle{config: &OracleConfig{Mode: ModeActive}, replication: &ReplicationSource{signer: signer, epoch: 7}}
	got, err := o.RootEpoch()
	if err != nil {
		t.Fatalf("active node: RootEpoch() error %v, want nil", err)
	}
	if got != 7 {
		t.Fatalf("active node: RootEpoch() = %d, want the replication epoch 7", got)
	}
}

func TestRootEpochFailsClosedWhenUnset(t *testing.T) {
	signer := newRootSignerForTest(t)
	var nilOracle *Oracle
	cases := map[string]*Oracle{
		"nil oracle":     nilOracle,
		"standby":        {config: &OracleConfig{Mode: ModeStandby}, replication: &ReplicationSource{signer: signer, epoch: 7}},
		"no replication": {config: &OracleConfig{Mode: ModeActive}},
		"no signer":      {config: &OracleConfig{Mode: ModeActive}, replication: &ReplicationSource{epoch: 7}},
		"zero epoch":     {config: &OracleConfig{Mode: ModeActive}, replication: &ReplicationSource{signer: signer}},
	}
	for name, o := range cases {
		got, err := o.RootEpoch()
		if !errors.Is(err, ErrRootEpochUnset) {
			t.Errorf("%s: RootEpoch() error %v, want ErrRootEpochUnset", name, err)
		}
		if got != 0 {
			t.Errorf("%s: RootEpoch() = %d, want 0 on failure", name, got)
		}
	}
}
