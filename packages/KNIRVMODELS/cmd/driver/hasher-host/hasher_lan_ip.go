package main

import (
	"fmt"
	"net"
)

// hasherLANIPArg validates the device address that restartServer interpolates
// into an sh -c command (both the ssh target and hasher-server -bind). It uses
// the same rules as the deployer's hasherBindArg: a literal IP that is loopback
// or private (RFC 1918 IPv4, IPv6 ULA). Hostnames, wildcard and public
// addresses, and any shell metacharacters are refused. The result is the
// canonical rendering of the parsed IP.
func hasherLANIPArg(deviceIP string) (string, error) {
	if deviceIP == "" {
		return "", fmt.Errorf("device LAN address is empty")
	}
	// No trimming: any whitespace makes the value non-literal and is refused.
	ip := net.ParseIP(deviceIP)
	if ip == nil {
		return "", fmt.Errorf("device address %q is not a literal IP address", deviceIP)
	}
	if ip.IsUnspecified() {
		return "", fmt.Errorf("device address %s is a wildcard address", deviceIP)
	}
	if !ip.IsLoopback() && !ip.IsPrivate() {
		return "", fmt.Errorf("device address %s is not a private address", deviceIP)
	}
	return ip.String(), nil
}
