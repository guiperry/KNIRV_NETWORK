package ui

import (
	"testing"

	cm "knirv-installer/internal/clientmode"
)

// t808FakeRuntime is a fully controllable Runtime for GUI-side tests.
type t808FakeRuntime struct {
	running     bool
	port        string
	quiet       bool
	containerNm string
	version     string
}

var _ Runtime = t808FakeRuntime{}

func (f t808FakeRuntime) ContainerRunning() bool                 { return f.running }
func (f t808FakeRuntime) DockerSilent(args ...string) error      { return nil }
func (f t808FakeRuntime) Ok(format string, a ...any)             {}
func (f t808FakeRuntime) Warn(format string, a ...any)           {}
func (f t808FakeRuntime) FlagPort() string                       { return f.port }
func (f t808FakeRuntime) FlagQuiet() bool                        { return f.quiet }
func (f t808FakeRuntime) ContainerName() string                  { return f.containerNm }
func (f t808FakeRuntime) Version() string                        { return f.version }
func (f t808FakeRuntime) StopModelBridgeRuntime() bool           { return false }
func (f t808FakeRuntime) CLIStateText() string                   { return "cli-fake" }
func (f t808FakeRuntime) ServerFrontendURL(m cm.UserMode) string { return "" }
func (f t808FakeRuntime) HealthPath() string                     { return "/health" }

// AC: guiAvailable is driven by the runtime's FlagQuiet.

func TestT808GuiAvailableFollowsRuntimeQuiet(t *testing.T) {
	// Runtime decides: quiet=false is available, quiet=true is not.
	if !Available(t808FakeRuntime{quiet: false}) {
		t.Fatal("Available(quiet=false) = false, want true (runtime must decide)")
	}
	if Available(t808FakeRuntime{quiet: true}) {
		t.Fatal("Available(quiet=true) = true, want false")
	}
}

func TestT808ProbeServerHealthStoppedWhenContainerDown(t *testing.T) {
	status, detail := probeServerHealth(t808FakeRuntime{running: false, port: "1"})
	if status != healthStopped {
		t.Fatalf("status = %v, want healthStopped", status)
	}
	if detail != healthStopped.detail() {
		t.Errorf("detail = %q, want %q", detail, healthStopped.detail())
	}
}

func TestT808ProbeServerHealthUsesRuntimePortRefused(t *testing.T) {
	status, _ := probeServerHealth(t808FakeRuntime{running: true, port: "1"})
	if status != healthStarting {
		t.Fatalf("status = %v, want healthStarting on refused port", status)
	}
}

func TestT808ProbeFailoverNAWhenContainerDown(t *testing.T) {
	if got := probeFailoverStatus(t808FakeRuntime{running: false, port: "1"}); got != "n/a" {
		t.Fatalf("probeFailoverStatus = %q, want %q", got, "n/a")
	}
}

func TestT808ProbeFailoverUnreachableOnRefusedPort(t *testing.T) {
	if got := probeFailoverStatus(t808FakeRuntime{running: true, port: "1"}); got != "unreachable" {
		t.Fatalf("probeFailoverStatus = %q, want %q", got, "unreachable")
	}
}
