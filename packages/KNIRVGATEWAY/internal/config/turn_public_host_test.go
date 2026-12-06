package config

import "testing"

func TestValidateTurnPublicHost(t *testing.T) {
	ok := []string{"", "turn.knirv.example", "203.0.113.9", "gw-1.example.test"}
	for _, h := range ok {
		if err := validateTurnPublicHost(h); err != nil {
			t.Errorf("host %q: want accepted, got %v", h, err)
		}
	}
	bad := []string{
		"https://turn.example", "turn.example:3478", "turn.example/path",
		"user@turn.example", "[::1]", "::1", "turn.example?x", "turn example",
		"turn.example,evil", "turn.example\tx", "turn_example.test", "türn.example",
		"turn.example\x00", "turn.example;x", "turn.example'",
	}
	for _, h := range bad {
		if err := validateTurnPublicHost(h); err == nil {
			t.Errorf("host %q: want refused, got nil", h)
		}
	}
}
