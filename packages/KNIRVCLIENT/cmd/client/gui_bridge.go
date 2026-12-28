package main

import "knirv-installer/internal/ui"

// The desktop GUI lives in internal/ui. main.go hands its runtime over through
// these wrappers; the installer's call sites stay unchanged.
type installerRuntime = ui.Runtime

func launchGUI(rt installerRuntime) { ui.Launch(rt) }

func guiAvailable(rt installerRuntime) bool { return ui.Available(rt) }

func cliStateText() string { return ui.CLIStateText() }
