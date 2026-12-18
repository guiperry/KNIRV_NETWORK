package hostallowlist

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const goodPolicy = `{"version":1,"rules":[{"app":"host-shell","actions":["supervisor.session.input"]}]}`

func TestHostAllowListFailClosed(t *testing.T) {
	p, err := Parse([]byte(goodPolicy))
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Permit("host-shell", "supervisor.session.input"); err != nil {
		t.Fatalf("listed pair refused: %v", err)
	}
	for _, c := range [][2]string{
		{"host-shell", "supervisor.session.signal"}, // unlisted action
		{"other-app", "supervisor.session.input"},   // unlisted app
		{"", ""}, {"HOST-SHELL", "supervisor.session.input"}, {"host-shell", "supervisor.session.input "},
	} {
		if err := p.Permit(c[0], c[1]); !errors.Is(err, ErrNotAllowed) {
			t.Fatalf("Permit(%q,%q) = %v, want ErrNotAllowed", c[0], c[1], err)
		}
	}
	var nilPolicy *Policy
	if err := nilPolicy.Permit("host-shell", "supervisor.session.input"); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("nil policy must deny, got %v", err)
	}
	if err := Deny().Permit("host-shell", "supervisor.session.input"); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("Deny() must deny, got %v", err)
	}
}

func TestHostAllowListEmptyConfigDeniesAll(t *testing.T) {
	dir := t.TempDir()
	missing, err := Load(filepath.Join(dir, "absent.json"))
	if err != nil || missing.Permit("host-shell", "supervisor.session.input") == nil {
		t.Fatalf("missing file must be deny-all without error, got %v", err)
	}
	empty := filepath.Join(dir, "empty.json")
	if err := os.WriteFile(empty, []byte("  \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := Load(empty)
	if err != nil || p.Permit("host-shell", "supervisor.session.input") == nil {
		t.Fatalf("empty file must be deny-all without error, got %v", err)
	}
	noRules, err := Parse([]byte(`{"version":1,"rules":[]}`))
	if err != nil || noRules.Permit("host-shell", "supervisor.session.input") == nil {
		t.Fatalf("no rules must be deny-all, got %v", err)
	}
}

func TestHostAllowListMalformedConfigDenies(t *testing.T) {
	bad := []string{
		`{`, `not json`, `[]`, `null`,
		`{"version":2,"rules":[]}`,
		`{"version":1,"rules":[{"app":"","actions":["a"]}]}`,
		`{"version":1,"rules":[{"app":"host-shell","actions":[""]}]}`,
		`{"version":1,"rules":[{"app":"*","actions":["a"]}]}`,
		`{"version":1,"rules":[{"app":"host-shell","actions":["*"]}]}`,
		`{"version":1,"rules":[{"app":" host-shell","actions":["a"]}]}`,
		`{"version":1,"rules":[],"extra":true}`,
		goodPolicy + `{}`,
		`{"version":1,"rules":[{"app":"host-shell","actions":["supervisor.session.input"]}],"allow_all":true}`,
	}
	for _, in := range bad {
		p, err := Parse([]byte(in))
		if err == nil {
			t.Fatalf("Parse(%q) must fail", in)
		}
		if p == nil || p.Permit("host-shell", "supervisor.session.input") == nil {
			t.Fatalf("Parse(%q) returned a permissive policy", in)
		}
		if strings.Contains(err.Error(), "supervisor.session") {
			t.Fatalf("error leaks config content: %v", err)
		}
	}
	dir := t.TempDir()
	// A directory where the file should be is unreadable: deny-all plus an error.
	p, err := Load(dir)
	if err == nil || p.Permit("host-shell", "supervisor.session.input") == nil {
		t.Fatalf("unreadable path must deny with an error, got %v", err)
	}
}
