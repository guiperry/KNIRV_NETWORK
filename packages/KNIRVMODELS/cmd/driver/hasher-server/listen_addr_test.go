package main

import (
	"strings"
	"testing"
)

func TestListenAddrFor_UsesResolvedLANAddress(t *testing.T) {
	cases := map[string]string{
		"192.168.1.50":    "192.168.1.50:8888",
		"10.0.0.7":        "10.0.0.7:8888",
		"127.0.0.1":       "127.0.0.1:8888",
		"fd00::1":         "[fd00::1]:8888",
		"::ffff:10.0.0.9": "10.0.0.9:8888",
	}
	for in, want := range cases {
		got, err := listenAddrFor(in, 8888)
		if err != nil {
			t.Fatalf("listenAddrFor(%q) unexpected error: %v", in, err)
		}
		if got != want {
			t.Fatalf("listenAddrFor(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestListenAddrFor_NeverYieldsWildcardOrPublic(t *testing.T) {
	bad := []string{"", "   ", "0.0.0.0", "::", "::ffff:0.0.0.0", "8.8.8.8", "203.0.113.9", "miner.lan", "10.0.0.1%eth0"}
	for _, in := range bad {
		got, err := listenAddrFor(in, 8888)
		if err == nil {
			t.Fatalf("listenAddrFor(%q) = %q, want refusal", in, got)
		}
		if got != "" {
			t.Fatalf("listenAddrFor(%q) returned %q alongside error", in, got)
		}
	}
}

func TestListenAddrFor_RefusesBadPort(t *testing.T) {
	for _, p := range []int{0, -1, 65536} {
		if _, err := listenAddrFor("10.0.0.7", p); err == nil {
			t.Fatalf("listenAddrFor port %d must be refused", p)
		}
	}
}

func TestListenAddrFor_NoWildcardHostInAnySuccess(t *testing.T) {
	for _, in := range []string{"192.168.1.50", "fd00::1", "127.0.0.1"} {
		got, err := listenAddrFor(in, 8888)
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(got, "0.0.0.0:") || strings.HasPrefix(got, "[::]:") || strings.HasPrefix(got, ":") {
			t.Fatalf("listen address %q binds every interface", got)
		}
	}
}
