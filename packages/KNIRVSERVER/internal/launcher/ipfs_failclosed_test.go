package launcher

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// ipfsFCStub writes a synthetic ipfs stub that appends each argv to a log. When failOn is
// non-empty, a call whose argv contains it exits 1. Nothing real is started.
func ipfsFCStub(t *testing.T, failOn string) (ipfsPath, logPath, bin string) {
	t.Helper()
	dir := t.TempDir()
	logPath = filepath.Join(dir, "ipfs-calls.log")
	bin = filepath.Join(dir, "fake-ipfs")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '" + logPath + "'\n"
	if failOn != "" {
		script += "case \"$*\" in *" + failOn + "*) exit 1;; esac\n"
	}
	script += "exit 0\n"
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KNIRV_APP_DATA_DIR", filepath.Join(dir, "appdata"))
	t.Setenv("IPFS_BINARY_PATH", bin)
	ipfsPath = filepath.Join(dir, "ipfs")
	t.Setenv("IPFS_PATH", ipfsPath)
	return ipfsPath, logPath, bin
}

func ipfsFCCalls(t *testing.T, logPath string) []string {
	t.Helper()
	raw, err := os.ReadFile(logPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(raw)), "\n")
}

// TestIPFSStartFailsClosedOnSwarmConfigError: when the swarm loopback config write fails,
// startIPFS must return an error and must not start the daemon (fail closed, mutants m4/m5).
func TestIPFSStartFailsClosedOnSwarmConfigError(t *testing.T) {
	_, logPath, _ := ipfsFCStub(t, "Addresses.Swarm")
	app := &ServerApp{}
	err := app.startIPFS(context.Background())
	if err == nil {
		t.Fatal("startIPFS returned nil after the swarm config write failed; want an error")
	}
	if !strings.Contains(err.Error(), "Addresses.Swarm") {
		t.Errorf("error %q does not name the failed Addresses.Swarm call", err)
	}
	for _, c := range ipfsFCCalls(t, logPath) {
		if strings.HasPrefix(c, "daemon") {
			t.Fatalf("daemon was started after a failed config write; calls: %v", ipfsFCCalls(t, logPath))
		}
	}
	if app.ipfsCmd != nil {
		t.Error("app.ipfsCmd set although the daemon was never started")
	}
}

// TestIPFSStartRefusesWhenRepoLocked: a repo.lock held by another process (a daemon that
// survived an earlier boot) makes startIPFS refuse without running any ipfs command.
func TestIPFSStartRefusesWhenRepoLocked(t *testing.T) {
	ipfsPath, logPath, _ := ipfsFCStub(t, "")
	if err := os.MkdirAll(ipfsPath, 0o700); err != nil {
		t.Fatal(err)
	}
	lock, err := os.OpenFile(filepath.Join(ipfsPath, "repo.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("test could not take repo.lock: %v", err)
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)

	app := &ServerApp{}
	err = app.startIPFS(context.Background())
	if err == nil || !strings.Contains(err.Error(), "locked by a running ipfs daemon") {
		t.Fatalf("startIPFS error = %v; want refusal because repo is locked", err)
	}
	if calls := ipfsFCCalls(t, logPath); calls != nil {
		t.Errorf("ipfs was invoked despite the locked repo: %v", calls)
	}
	if app.ipfsCmd != nil {
		t.Error("app.ipfsCmd set although startIPFS refused")
	}
}

// TestIPFSRepoLockProbe: the probe reports a held lock as held, and an unheld or absent
// lock as free, and leaves a free lock free for the next taker.
func TestIPFSRepoLockProbe(t *testing.T) {
	dir := t.TempDir()
	if held, err := ipfsRepoLockHeld(dir); err != nil || held {
		t.Fatalf("absent repo.lock: held=%v err=%v; want false, nil", held, err)
	}
	lockPath := filepath.Join(dir, "repo.lock")
	if err := os.WriteFile(lockPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if held, err := ipfsRepoLockHeld(dir); err != nil || held {
		t.Fatalf("unheld repo.lock: held=%v err=%v; want false, nil", held, err)
	}
	f, err := os.OpenFile(lockPath, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	if held, err := ipfsRepoLockHeld(dir); err != nil || !held {
		t.Fatalf("held repo.lock: held=%v err=%v; want true, nil", held, err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	if held, err := ipfsRepoLockHeld(dir); err != nil || held {
		t.Fatalf("released repo.lock: held=%v err=%v; want false, nil", held, err)
	}
}

// TestIPFSConfigResetsAnnounceAndRelayService: an existing repo with a hand-set public
// announce list or an enabled relay service is reset on every start (N2).
func TestIPFSConfigResetsAnnounceAndRelayService(t *testing.T) {
	_, logPath, _ := ipfsFCStub(t, "")
	app := &ServerApp{}
	if err := app.startIPFS(context.Background()); err != nil {
		t.Fatalf("startIPFS: %v", err)
	}
	t.Cleanup(func() {
		if app.ipfsCmd != nil && app.ipfsCmd.Process != nil {
			_ = app.ipfsCmd.Process.Kill()
		}
	})
	want := []string{
		"config --json Addresses.Announce []",
		"config --json Addresses.AppendAnnounce []",
		"config --bool Swarm.RelayService.Enabled false",
	}
	calls := ipfsFCCalls(t, logPath)
	for _, w := range want {
		found := false
		for _, c := range calls {
			if c == w {
				found = true
			}
		}
		if !found {
			t.Errorf("missing config call %q in calls: %v", w, calls)
		}
	}
}
