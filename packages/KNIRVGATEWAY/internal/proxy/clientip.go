package proxy

import (
	"net"
	"net/http"
	"strings"
)

// ClientIPHeader carries the verified client address to backend_server.
// The gateway always sets it and overwrites any inbound copy. backend_server
// trusts it only when the gateway's peer address is inside the connector CIDR
// (OQ-942 A2).
const ClientIPHeader = "X-Knirv-Client-IP"

// cfConnectingIP is set by cloudflared on requests that arrive via the tunnel.
const cfConnectingIP = "CF-Connecting-IP"

// clientIP returns the client address for r.
//
// CF-Connecting-IP is read only when the TCP peer is a loopback address (the
// cloudflared connector on this host). Any other peer is taken as-is, and an
// inbound CF-Connecting-IP from a non-loopback peer is ignored. A malformed
// CF-Connecting-IP falls back to the peer address.
func clientIP(r *http.Request) string {
	peer := peerHost(r.RemoteAddr)
	if ip := net.ParseIP(peer); ip != nil && ip.IsLoopback() {
		if v := strings.TrimSpace(r.Header.Get(cfConnectingIP)); v != "" {
			if p := net.ParseIP(v); p != nil {
				return p.String()
			}
		}
	}
	return peer
}

// peerHost strips the port from a RemoteAddr ("host:port").
func peerHost(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return remoteAddr
	}
	return host
}
