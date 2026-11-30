package analyzer

import "testing"

func TestHasherBindArg_AcceptsPrivateAndLoopbackLiterals(t *testing.T) {
	cases := map[string]string{
		"192.168.1.50": " -bind 192.168.1.50",
		"10.0.0.7":     " -bind 10.0.0.7",
		"172.16.4.9":   " -bind 172.16.4.9",
		"127.0.0.1":    " -bind 127.0.0.1",
		"fd00::1":      " -bind fd00::1",
	}
	for in, want := range cases {
		got, err := hasherBindArg(in)
		if err != nil {
			t.Fatalf("hasherBindArg(%q) unexpected error: %v", in, err)
		}
		if got != want {
			t.Fatalf("hasherBindArg(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestHasherBindArg_RefusesEmpty(t *testing.T) {
	for _, in := range []string{"", "   "} {
		if _, err := hasherBindArg(in); err == nil {
			t.Fatalf("hasherBindArg(%q) must refuse empty input", in)
		}
	}
}

func TestHasherBindArg_RefusesWildcardPublicAndNonLiteral(t *testing.T) {
	bad := []string{
		"0.0.0.0",
		"::",
		"8.8.8.8",
		"203.0.113.9",
		"169.254.1.1",
		"224.0.0.1",
		"device.local",
		"10.0.0.1; rm -rf /",
		"10.0.0.1 -bind 0.0.0.0",
		"10.0.0.1'$(id)'",
		"10.0.0.1\n",
		" 10.1.2.3 ",
	}
	for _, in := range bad {
		got, err := hasherBindArg(in)
		if err == nil {
			t.Fatalf("hasherBindArg(%q) = %q, want refusal", in, got)
		}
		if got != "" {
			t.Fatalf("hasherBindArg(%q) returned %q alongside error", in, got)
		}
	}
}

func TestHasherBindArg_Canonicalizes(t *testing.T) {
	cases := map[string]string{
		"fd00:0::1":       " -bind fd00::1",
		"::ffff:10.0.0.7": " -bind 10.0.0.7",
		"192.168.001.050": "",
	}
	for in, want := range cases {
		got, err := hasherBindArg(in)
		if want == "" {
			if err == nil {
				t.Fatalf("hasherBindArg(%q) = %q, want refusal (leading zeros are not a literal IP)", in, got)
			}
			continue
		}
		if err != nil {
			t.Fatalf("hasherBindArg(%q) unexpected error: %v", in, err)
		}
		if got != want {
			t.Fatalf("hasherBindArg(%q) = %q, want %q", in, got, want)
		}
	}
}
