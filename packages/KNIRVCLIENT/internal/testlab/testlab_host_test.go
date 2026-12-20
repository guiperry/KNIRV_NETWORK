package testlab

import (
	"runtime"
	"strings"
	"testing"
)

// TestRequireSandboxFailsClosedWithoutBubblewrap pins the Testlab sandbox gate:
// with no bwrap on PATH (or on a non-Linux OS) Testlab must not start.
func TestRequireSandboxFailsClosedWithoutBubblewrap(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if err := requireSandbox(); err == nil {
		t.Fatal("requireSandbox must refuse to start Testlab without bubblewrap")
	}
}

func TestRequireSandboxRejectsNonLinux(t *testing.T) {
	if runtime.GOOS == "linux" {
		t.Skip("covered by the PATH test on Linux")
	}
	if err := requireSandbox(); err == nil {
		t.Fatal("requireSandbox must refuse on non-Linux")
	}
}

func TestTestlabLinkTarget(t *testing.T) {
	got, err := testlabLinkTarget("http://127.0.0.1:9000", "testlab://error-node/err%2F1%20a")
	if err != nil {
		t.Fatalf("testlabLinkTarget: %v", err)
	}
	if got != "http://127.0.0.1:9000/dashboard?errorNode=err%2F1+a" {
		t.Fatalf("got %q", got)
	}
	alias, err := testlabLinkTarget("http://127.0.0.1:9000", "knirvengine://error-node/err-1")
	if err != nil || !strings.HasSuffix(alias, "errorNode=err-1") {
		t.Fatalf("alias link: %q, %v", alias, err)
	}
	if _, err := testlabLinkTarget("http://127.0.0.1:9000", "https://example.com/error-node/x"); err == nil {
		t.Fatal("non-Testlab scheme must be rejected")
	}
	if _, err := testlabLinkTarget("http://127.0.0.1:9000", "testlab://other/x"); err == nil {
		t.Fatal("unsupported route must be rejected")
	}
}
