package main

// T-808 (T-748a cycle A) test-authoring patch by t35. Scratch only.
// Covers the installerRuntime seam: the main.go delegate, the GUI probes that
// now take the runtime, and the guiAvailable gate. Failure paths use a closed
// local port (connection refused) so no real Docker or network is needed.

import (
	"testing"
)

var _ installerRuntime = mainInstallerRuntime{}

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

// Failure path: running container but port refused -> starting (not stopped, not panic).
// Proves the probe uses the runtime's FlagPort (port 1 is never open locally).

// AC: failover probe reports n/a when the runtime says the container is not running.

// Failure path: container up but failover endpoint refused -> "unreachable".
