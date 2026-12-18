// Package hostallowlist is the Executor's default-deny allow-list for
// computer-use actions requested of the Client host (pivot M7, spec 5 and
// 6.1). A request reaches local approval only if its (app, action) pair is
// listed here; the list never replaces approval ("the Client decides").
package hostallowlist

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
)

// ErrNotAllowed is returned for every refused (app, action) pair.
var ErrNotAllowed = errors.New("action is not allow-listed")

// Policy is an immutable set of permitted (app, action) pairs. The zero value
// and a nil *Policy deny everything.
type Policy struct {
	rules map[string]map[string]struct{}
}

type fileRule struct {
	App     string   `json:"app"`
	Actions []string `json:"actions"`
}

type fileFormat struct {
	Version int        `json:"version"`
	Rules   []fileRule `json:"rules"`
}

// Deny returns a policy that permits nothing.
func Deny() *Policy { return &Policy{} }

// Parse decodes a policy. Empty (or whitespace-only) input is a deny-all
// policy. Anything malformed returns an error and a deny-all policy: callers
// can never receive a permissive policy from bad input. Names are matched
// exactly; empty names, surrounding whitespace and wildcards are rejected.
func Parse(data []byte) (*Policy, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return Deny(), nil
	}
	var f fileFormat
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return Deny(), errors.New("host allow-list is not valid JSON of the expected shape")
	}
	if dec.More() {
		return Deny(), errors.New("host allow-list has trailing data")
	}
	if f.Version != 1 {
		return Deny(), fmt.Errorf("host allow-list version %d is not supported", f.Version)
	}
	rules := make(map[string]map[string]struct{}, len(f.Rules))
	for _, r := range f.Rules {
		if !validName(r.App) {
			return Deny(), errors.New("host allow-list has an invalid app name")
		}
		set := rules[r.App]
		if set == nil {
			set = make(map[string]struct{}, len(r.Actions))
			rules[r.App] = set
		}
		for _, a := range r.Actions {
			if !validName(a) {
				return Deny(), errors.New("host allow-list has an invalid action name")
			}
			set[a] = struct{}{}
		}
	}
	return &Policy{rules: rules}, nil
}

// Load reads the policy file at path. A missing file is deny-all with no
// error; an unreadable or malformed file is deny-all with an error. The
// returned policy is never nil and never more permissive than the file.
func Load(path string) (*Policy, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Deny(), nil
		}
		return Deny(), errors.New("host allow-list could not be read")
	}
	return Parse(data)
}

// Permit returns nil only when the exact (app, action) pair is listed.
// Errors name the refused pair, never the file contents.
func (p *Policy) Permit(app, action string) error {
	if p != nil {
		if set, ok := p.rules[app]; ok {
			if _, ok := set[action]; ok {
				return nil
			}
		}
	}
	return fmt.Errorf("%w: app %q action %q", ErrNotAllowed, app, action)
}

func validName(s string) bool {
	return s != "" && s == strings.TrimSpace(s) && !strings.ContainsAny(s, "*?")
}
