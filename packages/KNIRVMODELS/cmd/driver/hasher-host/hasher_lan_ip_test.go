package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestHasherLANIPArg_AcceptsCanonicalPrivateAndLoopback(t *testing.T) {
	cases := map[string]string{
		"192.168.1.50":    "192.168.1.50",
		"10.0.0.7":        "10.0.0.7",
		"172.16.4.9":      "172.16.4.9",
		"127.0.0.1":       "127.0.0.1",
		"fd00:0::1":       "fd00::1",
		"::ffff:10.0.0.7": "10.0.0.7",
	}
	for in, want := range cases {
		got, err := hasherLANIPArg(in)
		if err != nil {
			t.Fatalf("hasherLANIPArg(%q) unexpected error: %v", in, err)
		}
		if got != want {
			t.Fatalf("hasherLANIPArg(%q) = %q, want %q", in, got, want)
		}
	}
}

// Hostile device-address values: anything that could reach the sh -c string
// (metacharacters, quotes, whitespace, newlines, hostnames) or that is not a
// private/loopback literal must be refused.
func TestHasherLANIPArg_RefusesHostileAndNonLiteral(t *testing.T) {
	bad := []string{
		"",
		"   ",
		"10.0.0.1;id",
		"10.0.0.1; rm -rf /",
		"10.0.0.1 -bind 0.0.0.0",
		"10.0.0.1'$(id)'",
		"10.0.0.1`id`",
		"10.0.0.1|id",
		"10.0.0.1&&id",
		"10.0.0.1\n",
		" 10.1.2.3 ",
		"10.0.0.1\"",
		"$(id)",
		"0.0.0.0",
		"::",
		"8.8.8.8",
		"203.0.113.9",
		"169.254.1.1",
		"224.0.0.1",
		"device.local",
		"10.0.0.1%eth0",
	}
	for _, in := range bad {
		got, err := hasherLANIPArg(in)
		if err == nil {
			t.Fatalf("hasherLANIPArg(%q) = %q, want refusal", in, got)
		}
		if got != "" {
			t.Fatalf("hasherLANIPArg(%q) returned %q alongside error", in, got)
		}
	}
}

// restartServer must refuse a hostile address before any command runs. A fake
// sshpass on PATH records any invocation, so the test never reaches a device.
func TestRestartServer_RefusesHostileAddressBeforeSSH(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "sshpass-called")
	fake := "#!/bin/sh\ntouch " + marker + "\necho STARTED\n"
	if err := os.WriteFile(filepath.Join(dir, "sshpass"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	for _, addr := range []string{"10.0.0.1;touch " + marker, "device.local", "8.8.8.8", "$(touch " + marker + ")"} {
		o := &Orchestrator{serverDeviceIPAddr: addr}
		if err := o.restartServer(); err == nil {
			t.Fatalf("restartServer(%q) must refuse", addr)
		}
		if _, statErr := os.Stat(marker); statErr == nil {
			t.Fatalf("restartServer(%q) ran a command before refusing", addr)
		}
	}
}
