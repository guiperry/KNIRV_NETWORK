package validationchain

import (
	"os"
	"path/filepath"
	"testing"
)

// A record the platform cannot safely check (a symbolic link here) is Refused. Start must
// fail closed: it stages no new child and leaves the record and its target alone.
func TestRefusedStaleRecordFailsClosedBeforeStart(t *testing.T) {
	dir := privateDir(t)
	f := &fakeChain{alive: true, argv0: fakeBinPath, start: fakeChildStart}
	useFakeExtract(t, f)
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(dir, validationChainRecord+".pid")
	if err := os.Symlink(target, record); err != nil {
		t.Fatal(err)
	}

	err := newTestChain(dir, f).Start(t.Context(), filepath.Join(dir, "vc.sock"), "key")
	if err == nil {
		t.Fatal("Start succeeded while the stale child record was Refused")
	}
	if len(f.events) != 0 || len(f.signals) != 0 {
		t.Fatalf("events = %v signals = %v, want nothing (no new child beside an unverified one)", f.events, f.signals)
	}
	if _, lerr := os.Lstat(record); lerr != nil {
		t.Fatalf("refused record removed: %v", lerr)
	}
	if b, rerr := os.ReadFile(target); rerr != nil || string(b) != "keep" {
		t.Fatalf("symlink target touched: %q %v", b, rerr)
	}
}
