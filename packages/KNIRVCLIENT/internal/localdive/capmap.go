package localdive

import "fmt"

// exposed maps relay computer-use actions (the T-670 action vocabulary) to
// localdive MCP tool names. Anything absent is refused.
var exposed = map[string]string{
	"status":     "status",
	"screenshot": "screenshot",
	"locate":     "locate",
	"click":      "click",
	"type_text":  "type_text",
	"press_keys": "press_keys",
	"scroll":     "scroll",
	"open":       "open",
}

// refused lists localdive tools the client never exposes. Named explicitly so
// the refusal message is clear. listen and say are voice (out of scope,
// spec §5); run_task is an autonomous multi-step loop with no relay mapping.
var refused = map[string]bool{
	"listen":   true,
	"say":      true,
	"run_task": true,
}

// allowedArgs is the per-action argument whitelist. Unknown keys are rejected
// so a relay request cannot smuggle extra tool arguments through.
// NOTE: key names are not yet checked against localdive api.py signatures.
var allowedArgs = map[string]map[string]bool{
	"status":     {},
	"screenshot": {"monitor": true},
	"locate":     {"target": true},
	"click":      {"x": true, "y": true, "target": true, "button": true},
	"type_text":  {"text": true, "target": true},
	"press_keys": {"keys": true},
	"scroll":     {"direction": true, "amount": true, "target": true},
	"open":       {"target": true},
}

// ToolFor returns the localdive tool name for a relay action.
func ToolFor(action string) (string, error) {
	if refused[action] {
		return "", fmt.Errorf("localdive: action %q is not exposed", action)
	}
	tool, ok := exposed[action]
	if !ok {
		return "", fmt.Errorf("localdive: unknown action %q", action)
	}
	return tool, nil
}

// Args validates args for action and returns a copy holding only whitelisted keys.
func Args(action string, args map[string]any) (map[string]any, error) {
	allowed, ok := allowedArgs[action]
	if !ok {
		return nil, fmt.Errorf("localdive: unknown action %q", action)
	}
	out := make(map[string]any, len(args))
	for k, v := range args {
		if !allowed[k] {
			return nil, fmt.Errorf("localdive: argument %q not allowed for %q", k, action)
		}
		out[k] = v
	}
	return out, nil
}
