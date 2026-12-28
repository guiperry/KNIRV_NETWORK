package ui

import "knirv-installer/internal/modelbridge"

// CLIStateText is the one-line CLI state shown in the desktop status panel.
func CLIStateText() string {
	if path, ok := modelbridge.InstalledCLI(); ok {
		return "CLI ready: " + path
	}
	return "CLI not installed"
}
