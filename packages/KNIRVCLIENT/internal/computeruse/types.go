// Package computeruse is the Client-side computer-use core for Controller-driven
// actions (spec C8.3). It has no Fyne dependency. Every remote action is
// refused unless it carries a Controller-signed grant (none is deny-all) and
// passes the replay, expiry and local-off checks. See core.go.
package computeruse

import (
	"encoding/json"
	"errors"
	"time"
)

// ErrRefused is wrapped by every refusal so callers can test for it.
var ErrRefused = errors.New("computeruse: request refused")

// Risk classes recorded on every audit event.
type Risk string

const (
	RiskRead  Risk = "read"  // status, screenshot, locate
	RiskInput Risk = "input" // click, scroll, type_text, press_keys, open
	RiskExec  Risk = "exec"  // shell, run_task; also the default for unknown actions
)

// Action is one requested step. It is decoded only from a request whose
// signature and pairing were verified by a Verifier.
type Action struct {
	App       string          `json:"app"`
	Action    string          `json:"action"`
	Args      json.RawMessage `json:"args,omitempty"`
	RequestID string          `json:"request_id"`
	SessionID string          `json:"session_id"`
	Requester string          `json:"requester"`
	Reason    string          `json:"reason,omitempty"`
	ExpiresAt time.Time       `json:"expires_at"`
}

// RiskOf returns the risk class of an action name. Unknown names are exec,
// the most restrictive class.
func RiskOf(action string) Risk {
	switch action {
	case "status", "screenshot", "locate":
		return RiskRead
	case "click", "scroll", "type_text", "press_keys", "open":
		return RiskInput
	default:
		return RiskExec
	}
}

// Result is what a driver returns for one performed action.
type Result struct {
	OK     bool            `json:"ok"`
	Output json.RawMessage `json:"output,omitempty"`
}
