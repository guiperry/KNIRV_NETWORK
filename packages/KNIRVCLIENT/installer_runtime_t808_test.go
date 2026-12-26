package main

// T-808 (T-748a cycle A) test-authoring patch by t35. Scratch only.
// Covers the installerRuntime seam: the main.go delegate, the GUI probes that
// now take the runtime, and the guiAvailable gate. Failure paths use a closed
// local port (connection refused) so no real Docker or network is needed.

import (
	"testing"
)

// t808FakeRuntime is a fully controllable installerRuntime for GUI-side tests.
type t808FakeRuntime struct {
	running     bool
	port        string
	quiet       bool
	containerNm string
	version     string
}

var _ installerRuntime = t808FakeRuntime{}
var _ installerRuntime = mainInstallerRuntime{}

func (f t808FakeRuntime) ContainerRunning() bool              { return f.running }
func (f t808FakeRuntime) DockerSilent(args ...string) error   { return nil }
func (f t808FakeRuntime) Ok(format string, a ...any)          {}
func (f t808FakeRuntime) Warn(format string, a ...any)        {}
func (f t808FakeRuntime) FlagPort() string                    { return f.port }
func (f t808FakeRuntime) FlagQuiet() bool                     { return f.quiet }
func (f t808FakeRuntime) ContainerName() string               { return f.containerNm }
func (f t808FakeRuntime) Version() string                     { return f.version }
func (f t808FakeRuntime) StopModelBridgeRuntime() bool        { return false }
func (f t808FakeRuntime) CLIStateText() string                { return "cli-fake" }
func (f t808FakeRuntime) ServerFrontendURL(m userMode) string { return "" }
func (f t808FakeRuntime) HealthPath() string                  { return "/health" }

// AC: guiAvailable is driven by the runtime's FlagQuiet, not the package global.
func TestT808GuiAvailableFollowsRuntimeQuiet(t *testing.T) {
	origQuiet := flagQuiet
	t.Cleanup(func() { flagQuiet = origQuiet })

	// Package global says quiet, runtime says not quiet: runtime wins.
	flagQuiet = true
	if !guiAvailable(t808FakeRuntime{quiet: false}) {
		t.Fatal("guiAvailable(quiet=false) = false, want true (runtime must decide, not global)")
	}
	// Package global says not quiet, runtime says quiet: runtime wins.
	flagQuiet = false
	if guiAvailable(t808FakeRuntime{quiet: true}) {
		t.Fatal("guiAvailable(quiet=true) = true, want false")
	}
}

// AC: the delegate reads the live package globals at call time (no cached copy).
func TestT808MainDelegateReadsLiveGlobals(t *testing.T) {
	origQuiet, origPort, origVersion := flagQuiet, flagPort, Version
	t.Cleanup(func() {
		flagQuiet, flagPort, Version = origQuiet, origPort, origVersion
	})

	flagQuiet = true
	flagPort = "18765"
	Version = "t808-ver"

	rt := mainInstallerRuntime{}
	if !rt.FlagQuiet() {
		t.Error("FlagQuiet() = false, want true from flagQuiet")
	}
	if got := rt.FlagPort(); got != "18765" {
		t.Errorf("FlagPort() = %q, want %q", got, "18765")
	}
	if got := rt.ContainerName(); got != containerName {
		t.Errorf("ContainerName() = %q, want %q", got, containerName)
	}
	if got := rt.Version(); got != "t808-ver" {
		t.Errorf("Version() = %q, want %q", got, "t808-ver")
	}

	// Change the globals again: the delegate must follow, proving it is not a snapshot.
	flagPort = "18766"
	if got := rt.FlagPort(); got != "18766" {
		t.Errorf("FlagPort() after global change = %q, want %q", got, "18766")
	}
}

// AC: ServerFrontendURL and CLIStateText delegate to the package functions exactly.
func TestT808MainDelegateMatchesPackageFunctions(t *testing.T) {
	rt := mainInstallerRuntime{}
	for _, m := range []userMode{userModeUnknown, userModeDeveloper, userModeEnterprise} {
		if got, want := rt.ServerFrontendURL(m), serverFrontendURL(m); got != want {
			t.Errorf("ServerFrontendURL(%q) = %q, want %q", m, got, want)
		}
	}
	if got, want := rt.CLIStateText(), cliStateText(); got != want {
		t.Errorf("CLIStateText() = %q, want %q", got, want)
	}
}

// AC: Ok/Warn are safe to call through the seam (no panic, no nil deref).
func TestT808MainDelegateOkWarnDoNotPanic(t *testing.T) {
	rt := mainInstallerRuntime{}
	rt.Ok("t808 ok %d", 1)
	rt.Warn("t808 warn %s", "x")
}

// Failure path: GUI health probe reports stopped without touching HTTP when the
// runtime says the container is not running.
func TestT808ProbeServerHealthStoppedWhenContainerDown(t *testing.T) {
	status, detail := probeServerHealth(t808FakeRuntime{running: false, port: "1"})
	if status != healthStopped {
		t.Fatalf("status = %v, want healthStopped", status)
	}
	if detail != healthStopped.detail() {
		t.Errorf("detail = %q, want %q", detail, healthStopped.detail())
	}
}

// Failure path: running container but port refused -> starting (not stopped, not panic).
// Proves the probe uses the runtime's FlagPort (port 1 is never open locally).
func TestT808ProbeServerHealthUsesRuntimePortRefused(t *testing.T) {
	status, _ := probeServerHealth(t808FakeRuntime{running: true, port: "1"})
	if status != healthStarting {
		t.Fatalf("status = %v, want healthStarting on refused port", status)
	}
}

// AC: failover probe reports n/a when the runtime says the container is not running.
func TestT808ProbeFailoverNAWhenContainerDown(t *testing.T) {
	if got := probeFailoverStatus(t808FakeRuntime{running: false, port: "1"}); got != "n/a" {
		t.Fatalf("probeFailoverStatus = %q, want %q", got, "n/a")
	}
}

// Failure path: container up but failover endpoint refused -> "unreachable".
func TestT808ProbeFailoverUnreachableOnRefusedPort(t *testing.T) {
	if got := probeFailoverStatus(t808FakeRuntime{running: true, port: "1"}); got != "unreachable" {
		t.Fatalf("probeFailoverStatus = %q, want %q", got, "unreachable")
	}
}
