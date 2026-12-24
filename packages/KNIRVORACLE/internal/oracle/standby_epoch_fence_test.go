package oracle

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/knirvcorp/knirvoracle/internal/oracle/promotion"
)

// T-222 E2: initFollower installs the persisted epoch high-water on every
// standby follower, and a corrupt high-water refuses to start (fail closed).
func TestStandbyFollowerIsEpochFenced(t *testing.T) {
	dir := t.TempDir()
	hw, err := promotion.OpenHighWater(dir, "testnet", "oracle-test")
	if err != nil {
		t.Fatal(err)
	}
	if err := hw.Raise(3); err != nil {
		t.Fatal(err)
	}
	cfg := func(d string) *OracleConfig {
		return &OracleConfig{Mode: ModeStandby, DataDir: d, ReplicationTrustAnchor: "root", NetworkID: "testnet", ChainID: "oracle-test"}
	}
	o := &Oracle{config: cfg(dir)}
	if err := o.initFollower(); err != nil {
		t.Fatalf("initFollower: %v", err)
	}
	if o.follower == nil {
		t.Fatal("standby has no follower")
	}
	if got := o.follower.Status().EpochHighWater; got != 3 {
		t.Fatalf("standby follower epoch high-water = %d, want the persisted 3 (not fenced)", got)
	}

	bad := t.TempDir()
	if err := os.WriteFile(filepath.Join(bad, promotion.HighWaterFile), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	o2 := &Oracle{config: cfg(bad)}
	if err := o2.initFollower(); err == nil {
		t.Fatal("corrupt epoch high-water accepted: standby must refuse to start")
	}
	if o2.follower != nil {
		t.Fatal("follower installed despite a corrupt epoch high-water")
	}
}
