package main

import (
	"fmt"
	"net"
	"strconv"

	"knirvmodels/internal/driver/device"
)

// listenAddrFor returns the host:port the gRPC listener binds to. The host is
// the resolved LAN address, validated by device.ParseLANBindAddr, so a wildcard
// (0.0.0.0, ::), an empty value, a hostname or a public address is refused and
// the listener is never opened on every interface.
func listenAddrFor(lanBind string, port int) (string, error) {
	if port < 1 || port > 65535 {
		return "", fmt.Errorf("listen port %d out of range", port)
	}
	ip, err := device.ParseLANBindAddr(lanBind)
	if err != nil {
		return "", err
	}
	return net.JoinHostPort(ip.String(), strconv.Itoa(port)), nil
}
