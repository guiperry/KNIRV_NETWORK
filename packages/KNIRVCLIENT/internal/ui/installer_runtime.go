package ui

import cm "knirv-installer/internal/clientmode"

// Runtime is the surface the GUI uses from the installer's main
// package and its sibling files. main.go supplies the implementation
// (mainInstallerRuntime); gui.go and services_menu.go receive it as a value
// and never reference these package symbols directly. Keep it minimal: add a
// method only when the moved GUI code calls it.
type Runtime interface {
	ContainerRunning() bool
	DockerSilent(args ...string) error
	Ok(format string, a ...any)
	Warn(format string, a ...any)
	FlagPort() string
	FlagQuiet() bool
	ContainerName() string
	Version() string
	StopModelBridgeRuntime() bool
	CLIStateText() string
	ServerFrontendURL(m cm.UserMode) string
	HealthPath() string
}
