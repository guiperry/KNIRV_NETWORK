package main

import (
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
)

// chainBindEnv selects the HTTP bind host (T-660). Default is loopback.
// A non-loopback host needs chainAllowNonLoopbackEnv=1 as an explicit operator override.
const (
	chainBindEnv             = "KNIRV_CHAIN_BIND"
	chainAllowNonLoopbackEnv = "KNIRV_CHAIN_ALLOW_NONLOOPBACK"
)

// resolveChainBindAddr returns host:port for the chain HTTP server.
// The port is range-checked here, on the uint64 value, before any conversion (fail closed).
// config does not validate cfg.Port upstream (config/config_integration.go:129 uses viper GetInt).
func resolveChainBindAddr(port uint64) (string, error) {
	if port < 1 || port > 65535 {
		return "", fmt.Errorf("chain port %d out of range 1-65535", port)
	}
	host := strings.TrimSpace(os.Getenv(chainBindEnv))
	if host == "" {
		host = "127.0.0.1"
	}
	if !isLoopbackHost(host) && os.Getenv(chainAllowNonLoopbackEnv) != "1" {
		return "", fmt.Errorf("%s=%q is not loopback; set %s=1 to allow a non-loopback bind", chainBindEnv, host, chainAllowNonLoopbackEnv)
	}
	return net.JoinHostPort(host, strconv.FormatUint(port, 10)), nil
}

func isLoopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
