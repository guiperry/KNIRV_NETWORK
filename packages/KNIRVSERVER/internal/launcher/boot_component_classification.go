package launcher

import (
	"fmt"
	"log"
	"os"
	"os/exec"
	"strings"
)

type bootComponentState string

const (
	bootComponentStateAvailable           bootComponentState = "available"
	bootComponentStateDisabled            bootComponentState = "disabled"
	bootComponentStateNotConfigured       bootComponentState = "not configured"
	bootComponentStateRequiredUnavailable bootComponentState = "required-but-unavailable"
	bootComponentStateStartFailed         bootComponentState = "start-failed"
)

// bootComponent is one row of the boot dependency classification table:
// component, whether it is required in testnet, whether it is also required in
// production (a separate column: production does not promote every row), its
// enablement setting, and the binaries checked when no explicit path is set.
type bootComponent struct {
	Name               string
	Required           bool
	ProductionRequired bool
	EnvVar             string
	BinaryNames        []string
	Enablement         string
}

var bootComponents = []bootComponent{
	{
		Name:               "IPFS",
		Required:           false,
		ProductionRequired: false,
		EnvVar:             "IPFS_BINARY_PATH",
		BinaryNames:        []string{"ipfs"},
		Enablement:         "IPFS_BINARY_PATH or ipfs on PATH",
	},
	{
		Name:               "Xion",
		Required:           false,
		ProductionRequired: false,
		EnvVar:             "XION_BINARY_PATH",
		BinaryNames:        []string{"xiond"},
		Enablement:         "XION_BINARY_PATH or xiond on PATH",
	},
}

// retiredBootComponents are names KNIRVSERVER no longer starts. A start failure
// for one of them is logged as DEGRADED and never fails boot. text-embedder is
// retired: embeddings run in-process through github.com/guiperry/text-embedder/pkg/embed,
// so no sidecar binary is launched or required.
var retiredBootComponents = map[string]string{
	"text-embedder": "not launched by KNIRVSERVER; embeddings are in-process",
}

type bootComponentStatus struct {
	Component string             `json:"component"`
	State     bootComponentState `json:"state"`
	Required  bool               `json:"required"`
	Message   string             `json:"message"`
}

func bootComponentForName(name string) (bootComponent, bool) {
	for _, component := range bootComponents {
		if component.Name == name {
			return component, true
		}
	}
	return bootComponent{}, false
}

func isBootComponentDisabled(configured string) bool {
	switch strings.ToLower(strings.TrimSpace(configured)) {
	case "disabled", "off", "none", "-":
		return true
	}
	return false
}

func bootComponentAvailability(component bootComponent) (string, bool) {
	configured := strings.TrimSpace(os.Getenv(component.EnvVar))
	if isBootComponentDisabled(configured) {
		return configured, false
	}
	if configured != "" {
		if resolved, err := exec.LookPath(configured); err == nil {
			return resolved, true
		}
		return configured, false
	}
	for _, name := range component.BinaryNames {
		if resolved, err := exec.LookPath(name); err == nil {
			return resolved, true
		}
	}
	return "", false
}

func bootComponentStatusFor(component bootComponent, state bootComponentState, required bool) bootComponentStatus {
	return bootComponentStatus{
		Component: component.Name,
		State:     state,
		Required:  required,
		Message:   fmt.Sprintf("%s: %s; enable with %s", component.Name, state, component.Enablement),
	}
}

// classifyBootComponent states a component's boot condition. A component is
// required in production only when its ProductionRequired column says so.
func classifyBootComponent(component bootComponent, configured string, found bool, production bool) bootComponentStatus {
	required := component.Required || (production && component.ProductionRequired)
	state := bootComponentStateAvailable
	switch {
	case required && !found:
		state = bootComponentStateRequiredUnavailable
	case isBootComponentDisabled(configured) && !required:
		state = bootComponentStateDisabled
	case !found:
		state = bootComponentStateNotConfigured
	}

	return bootComponentStatusFor(component, state, required)
}

func handleBootStartFailure(name string, startErr error, production bool) error {
	component, ok := bootComponentForName(name)
	if !ok {
		if reason, retired := retiredBootComponents[name]; retired {
			log.Printf("ERROR [DEGRADED] %s: %s (retired): %v", name, reason, startErr)
			return nil
		}
		return fmt.Errorf("boot component %s has no classification row: %w", name, startErr)
	}
	return handleBootComponentStartFailure(component, startErr, production)
}

// handleBootComponentStartFailure classifies a failed start of one table row. It
// is fatal only when the row is required for this boot mode.
func handleBootComponentStartFailure(component bootComponent, startErr error, production bool) error {
	configured, found := bootComponentAvailability(component)
	status := classifyBootComponent(component, configured, found, production)
	if found {
		// The binary was located, so reporting "available" would hide that its
		// start failed. The fatal/non-fatal decision above is unchanged.
		status = bootComponentStatusFor(component, bootComponentStateStartFailed, status.Required)
	}
	if status.Required {
		return fmt.Errorf("%s (%s): %w", status.Message, status.State, startErr)
	}
	log.Printf("ERROR [DEGRADED] %s (%s): %v", status.Message, status.State, startErr)
	return nil
}
