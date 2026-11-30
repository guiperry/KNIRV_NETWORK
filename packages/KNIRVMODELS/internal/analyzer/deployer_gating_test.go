package analyzer

import (
	"strings"
	"testing"
)

// fakeRemote records every remote command and upload instead of dialing SSH.
type fakeRemote struct {
	cmds    []string
	uploads []string
}

func (f *fakeRemote) transport() *remoteTransport {
	return &remoteTransport{
		run: func(cmd string) (string, error) {
			f.cmds = append(f.cmds, cmd)
			switch {
			case strings.HasPrefix(cmd, "pgrep cgminer"):
				return "RUNNING", nil
			case strings.Contains(cmd, "nc 127.0.0.1 4028"):
				return `{"STATUS":[{"STATUS":"S"}]}`, nil
			}
			return "", nil
		},
		upload: func(remotePath string, content []byte) error {
			f.uploads = append(f.uploads, remotePath)
			return nil
		},
	}
}

func (f *fakeRemote) anyCmdContains(sub string) bool {
	for _, c := range f.cmds {
		if strings.Contains(c, sub) {
			return true
		}
	}
	return false
}

func newFakeDeployer(deviceIP string, f *fakeRemote) *Deployer {
	return &Deployer{
		config:       DeployerConfig{RemoteDir: "/tmp/knirv-test"},
		activeDevice: &DeviceInfo{IPAddress: deviceIP},
		transport:    f.transport(),
	}
}

// A refused -bind address must skip the start command and the verification block.
func TestRunProvisionWithBinary_RefusedBindSkipsStartAndVerification(t *testing.T) {
	f := &fakeRemote{}
	d := newFakeDeployer("8.8.8.8", f) // public address: hasherBindArg refuses it

	res, _ := d.RunProvisionWithBinary([]byte("binary"))
	if res == nil {
		t.Fatal("RunProvisionWithBinary returned nil result")
	}
	if !strings.Contains(res.Output, "hasher-server not started") {
		t.Fatalf("output missing refusal line:\n%s", res.Output)
	}
	if !strings.Contains(res.Output, "verification skipped") {
		t.Fatalf("output missing verification-skipped line:\n%s", res.Output)
	}
	if f.anyCmdContains("--port=8888") {
		t.Fatalf("start command issued despite refused bind: %q", f.cmds)
	}
	if f.anyCmdContains("netstat") {
		t.Fatalf("port verification ran despite refused bind: %q", f.cmds)
	}
	if f.anyCmdContains("hasher-server | grep") {
		t.Fatalf("process verification ran despite refused bind: %q", f.cmds)
	}
}

// Control: with a valid private bind address the start command IS issued, so the
// refusal test above observes the gating rather than a fake that never starts.
func TestRunProvisionWithBinary_PrivateBindStartsAndVerifies(t *testing.T) {
	f := &fakeRemote{}
	d := newFakeDeployer("10.0.0.7", f)

	res, _ := d.RunProvisionWithBinary([]byte("binary"))
	if res == nil {
		t.Fatal("RunProvisionWithBinary returned nil result")
	}
	if !f.anyCmdContains("--port=8888") || !f.anyCmdContains(" -bind 10.0.0.7") {
		t.Fatalf("expected start command with -bind 10.0.0.7, got %q", f.cmds)
	}
	if !f.anyCmdContains("netstat") {
		t.Fatalf("expected port verification after a valid start, got %q", f.cmds)
	}
}
