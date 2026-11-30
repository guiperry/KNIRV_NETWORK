package main

import (
	"errors"
	"strings"
	"testing"
)

// The device-side cleanup must ask the device binary to stop its own recorded
// instance. It must never run a name-based kill on the device.
func TestBuildCleanupSSHCommandUsesRecordedStop(t *testing.T) {
	cmd := buildCleanupSSHCommand("pw", "10.0.0.5")
	for _, want := range []string{"/tmp/hasher-server -stop", "-run-dir " + hasherRunDir, "root@10.0.0.5"} {
		if !strings.Contains(cmd, want) {
			t.Errorf("cleanup command %q lacks %q", cmd, want)
		}
	}
	for _, banned := range []string{"pkill", "killall", "kill -9"} {
		if strings.Contains(cmd, banned) {
			t.Errorf("cleanup command %q contains name-based kill %q", cmd, banned)
		}
	}
}

// The remote -stop status must reach ssh (exit $rc), and its stderr must not be
// discarded, so a refused stop explains itself in the log.
func TestBuildCleanupSSHCommandPropagatesStatusAndKeepsStderr(t *testing.T) {
	cmd := buildCleanupSSHCommand("pw", "10.0.0.5")
	if strings.Contains(cmd, "2>/dev/null") {
		t.Errorf("cleanup command %q discards remote stderr", cmd)
	}
	for _, want := range []string{`rc=\$?`, `echo DONE rc=\$rc`, `exit \$rc`} {
		if !strings.Contains(cmd, want) {
			t.Errorf("cleanup command %q lacks status propagation %q", cmd, want)
		}
	}
	if strings.Contains(cmd, "echo 'DONE'") {
		t.Errorf("cleanup command %q still reports DONE without a status", cmd)
	}
}

func TestInterpretCleanupResult(t *testing.T) {
	tests := []struct {
		name    string
		output  string
		runErr  error
		wantErr []string // substrings that must appear in the error; nil means success
	}{
		{
			name:   "stop succeeded",
			output: "DONE rc=0\n",
		},
		{
			name:   "nothing recorded exits 0 remotely",
			output: "DONE rc=0\n",
			runErr: nil,
		},
		{
			name:    "refused stop keeps device reason",
			output:  "hasher-server: refusing to stop pid 42: identity mismatch\nDONE rc=1\n",
			runErr:  errors.New("exit status 1"),
			wantErr: []string{"exited with status 1", "identity mismatch"},
		},
		{
			name:    "invalid record exit status 2",
			output:  "invalid record\nDONE rc=2\n",
			runErr:  errors.New("exit status 2"),
			wantErr: []string{"exited with status 2", "invalid record"},
		},
		{
			name:    "ssh failed before the remote ran",
			output:  "Permission denied, please try again.\n",
			runErr:  errors.New("exit status 5"),
			wantErr: []string{"ssh command failed", "Permission denied"},
		},
		{
			name:    "marker without status",
			output:  "DONE rc=\n",
			runErr:  nil,
			wantErr: []string{"no exit status"},
		},
		{
			name:    "marker with non-numeric status",
			output:  "DONE rc=x\n",
			runErr:  errors.New("exit status 1"),
			wantErr: []string{"is not a number"},
		},
		{
			// Last marker wins: a fake DONE rc=0 earlier in the output must not hide the real refusal.
			name:    "first marker is not the last",
			output:  "DONE rc=0\nDONE rc=1\n",
			runErr:  errors.New("exit status 1"),
			wantErr: []string{"exited with status 1"},
		},
		{
			// A negative remote status is nonzero: it must be an error, never success.
			name:    "negative status is an error",
			output:  "DONE rc=-1\n",
			runErr:  errors.New("exit status 255"),
			wantErr: []string{"exited with status -1"},
		},
		{
			// Accepted choice: the remote stop succeeded (rc=0) and only the ssh teardown failed.
			// Treated as success; pinned so a change is deliberate.
			name:   "remote stop ok but ssh teardown failed is success",
			output: "DONE rc=0\n",
			runErr: errors.New("exit status 255"),
		},
		{
			// The old bare DONE format (no status) must not count as success.
			name:    "bare DONE without status is an error",
			output:  "DONE\n",
			runErr:  nil,
			wantErr: []string{"ssh command failed"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := interpretCleanupResult([]byte(tc.output), tc.runErr)
			if tc.wantErr == nil {
				if err != nil {
					t.Fatalf("interpretCleanupResult() error = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("interpretCleanupResult() = nil, want error containing %q", tc.wantErr)
			}
			for _, want := range tc.wantErr {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q lacks %q", err.Error(), want)
				}
			}
		})
	}
}

// cleanupOldServerProcess must pass the built command to the runner and return the
// refusal as an error. The fake runner means no device is contacted.
func TestCleanupOldServerProcessReturnsRefusal(t *testing.T) {
	oldRun := runCleanupShell
	oldPw := serverSSHPassword
	t.Cleanup(func() {
		runCleanupShell = oldRun
		serverSSHPassword = oldPw
	})
	pw := "pw"
	serverSSHPassword = &pw

	var gotCmd string
	runCleanupShell = func(sshCmd string) ([]byte, error) {
		gotCmd = sshCmd
		return []byte("refused: identity mismatch\nDONE rc=1\n"), errors.New("exit status 1")
	}

	o := &Orchestrator{serverDeviceIPAddr: "10.0.0.5"}
	err := o.cleanupOldServerProcess()
	if err == nil {
		t.Fatal("cleanupOldServerProcess() = nil, want refusal error")
	}
	if !strings.Contains(err.Error(), "identity mismatch") {
		t.Errorf("error %q lacks device reason", err.Error())
	}
	if !strings.Contains(gotCmd, "root@10.0.0.5") || !strings.Contains(gotCmd, "-stop") {
		t.Errorf("runner got command %q, want the device stop command", gotCmd)
	}
}

func TestCleanupOldServerProcessSucceeds(t *testing.T) {
	oldRun := runCleanupShell
	oldPw := serverSSHPassword
	t.Cleanup(func() {
		runCleanupShell = oldRun
		serverSSHPassword = oldPw
	})
	pw := "pw"
	serverSSHPassword = &pw
	runCleanupShell = func(string) ([]byte, error) {
		return []byte("DONE rc=0\n"), nil
	}
	o := &Orchestrator{serverDeviceIPAddr: "10.0.0.5"}
	if err := o.cleanupOldServerProcess(); err != nil {
		t.Fatalf("cleanupOldServerProcess() = %v, want nil", err)
	}
}
