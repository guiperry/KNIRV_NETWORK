package main

import "testing"

func TestExtractIPFromAddress_HostPortAndIPv6(t *testing.T) {
	cases := map[string]string{
		"":                  "",
		"192.168.1.1":       "192.168.1.1",
		"192.168.1.1:8888":  "192.168.1.1",
		"10.0.0.7:22":       "10.0.0.7",
		"fd00::1":           "fd00::1",
		"fd00::22":          "fd00::22",      // bare IPv6: "fd00:" is not an address, so unambiguous
		"::1":               "::1",           // bare IPv6: ":" is not an address, so unambiguous
		"fd00::1:22":        "",              // ambiguous: fd00::1 port 22 or the address fd00::1:22; refused
		"fd00::1:2":         "",              // ambiguous, same rule
		"fd00::1:99999":     "fd00::1:99999", // port out of range: not a port reading, bare literal check decides
		"[fd00::1]:8888":    "fd00::1",
		"[::1]:8888":        "::1",
		"device.local:8888": "device.local",
		"[fd00::1":          "[fd00::1", // malformed: returned as-is, then refused downstream
	}
	for in, want := range cases {
		if got := extractIPFromAddress(in); got != want {
			t.Errorf("extractIPFromAddress(%q) = %q, want %q", in, got, want)
		}
	}
}

// End to end: an IPv6 device address with a port must reach hasherLANIPArg
// intact, and anything non-private must still be refused.
func TestExtractIPFromAddress_ThenLANIPGate(t *testing.T) {
	ok := map[string]string{
		"[fd00::1]:8888":   "fd00::1",
		"192.168.1.1:8888": "192.168.1.1",
	}
	for in, want := range ok {
		got, err := hasherLANIPArg(extractIPFromAddress(in))
		if err != nil || got != want {
			t.Errorf("hasherLANIPArg(extract(%q)) = %q, %v; want %q", in, got, err, want)
		}
	}
	refused := []string{"8.8.8.8:8888", "[2001:db8::1]:8888", "device.local:8888", "[fd00::1", "fd00::1:22"}
	for _, in := range refused {
		if got, err := hasherLANIPArg(extractIPFromAddress(in)); err == nil {
			t.Errorf("hasherLANIPArg(extract(%q)) = %q, want refusal", in, got)
		}
	}
}
