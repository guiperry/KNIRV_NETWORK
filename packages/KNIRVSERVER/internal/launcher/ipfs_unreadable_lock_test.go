package launcher

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestIPFSUnreadableRepoLockFailsClosed: when <repo>/repo.lock exists but cannot be
// opened, the lock state is unknown. startIPFS must refuse, name the lock check in the
// error, and never invoke ipfs (fail closed). Mode 0000 blocks the open for the
// non-root test user.
func TestIPFSUnreadableRepoLockFailsClosed(t *testing.T) {
	ipfsPath, logPath, _ := ipfsFCStub(t, "")
	if err := os.MkdirAll(ipfsPath, 0o700); err != nil {
		t.Fatal(err)
	}
	lp := filepath.Join(ipfsPath, "repo.lock")
	if err := os.WriteFile(lp, nil, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(lp, 0o600) })

	app := &ServerApp{}
	err := app.startIPFS(context.Background())
	if err == nil || !strings.Contains(err.Error(), "check IPFS repo lock") {
		t.Fatalf("startIPFS error = %v; want refusal naming the lock check", err)
	}
	if calls := ipfsFCCalls(t, logPath); calls != nil {
		t.Errorf("ipfs was invoked despite an unreadable repo.lock: %v", calls)
	}
	if app.ipfsCmd != nil {
		t.Error("app.ipfsCmd set although startIPFS refused")
	}
}
