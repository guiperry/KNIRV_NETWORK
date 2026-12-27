package main

import "knirv-installer/internal/modelbridge"

// cliStateText is the one-line CLI state shown in the desktop status panel.
func cliStateText() string {
	if path, ok := modelbridge.InstalledCLI(); ok {
		return "CLI ready: " + path
	}
	return "CLI not installed"
}
