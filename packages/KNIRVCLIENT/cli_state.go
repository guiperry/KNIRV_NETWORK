package main

import "os/exec"

// installedCLI reports the KNIRV CLI on PATH. Shared by desktop actions and
// model_proxy.go; it lives here so it is not tied to the GUI or desktop files.
func installedCLI() (string, bool) {
	path, err := exec.LookPath("knirv")
	return path, err == nil
}

// cliStateText is the one-line CLI state shown in the desktop status panel.
func cliStateText() string {
	if path, ok := installedCLI(); ok {
		return "CLI ready: " + path
	}
	return "CLI not installed"
}
