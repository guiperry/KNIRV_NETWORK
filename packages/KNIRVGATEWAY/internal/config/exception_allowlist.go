package config

// PortException is one entry in the gateway allow-list of non-socket public
// listeners. The authoritative prose lives in PORT_EXCEPTIONS.md; this table is
// the machine-checked copy used by exception_allowlist_test.go.
//
// Rule: nothing in KNIRV is exposed publicly except through an internal Unix
// socket behind KNIRVGATEWAY. An entry here is the only permitted exception.
type PortException struct {
	// Name is a short human label, unique across the table.
	Name string
	// Kind is one of KindIngress, KindException, KindPending.
	Kind string
	// Proto is "tcp", "udp" or "tcp+udp".
	Proto string
	// Bind is the bind rule as written in source (e.g. "0.0.0.0", ":port").
	Bind string
	// EnvVar is the setting that selects the port, or "" when none.
	EnvVar string
	// DefaultPort is the Load() default for EnvVar. 0 means auto-select.
	DefaultPort int
	// Source is the module-relative file that owns the listener call site.
	// Every public-bind literal in non-test code must live in one of these files.
	Source string
	// Reason says why a non-socket listener is needed.
	Reason string
	// Decision cites the owner decision that allows it.
	Decision string
}

// Kind values for PortException.Kind.
const (
	// KindIngress is the sanctioned public HTTP ingress (not an exception).
	KindIngress = "ingress"
	// KindException is a recorded protocol-inherent exception.
	KindException = "exception"
	// KindPending is a listener that is not yet decided by the owner. It is
	// listed so the test can see it, and it must not grow.
	KindPending = "pending-owner-decision"
)

// PortExceptionAllowList is the single allow-list table for KNIRVGATEWAY.
// Keep it in sync with PORT_EXCEPTIONS.md section A.
var PortExceptionAllowList = []PortException{
	{
		Name:        "gateway HTTP ingress",
		Kind:        KindIngress,
		Proto:       "tcp",
		Bind:        ":PORT (default 8080)",
		EnvVar:      "PORT",
		DefaultPort: 8080,
		Source:      "internal/server/server.go",
		Reason:      "the sanctioned public HTTP ingress; every API route is served here",
		Decision:    "architecture (not an exception)",
	},
	{
		Name:        "TURN UDP relay",
		Kind:        KindException,
		Proto:       "udp",
		Bind:        "0.0.0.0",
		EnvVar:      "TURN_SERVER_UDP_PORT",
		DefaultPort: 3478,
		Source:      "internal/turnserver/server.go",
		Reason:      "TURN relay cannot run over a Unix socket (not HTTP)",
		Decision:    "owner Q357 (audit Q356)",
	},
	{
		Name:        "TURN TCP relay",
		Kind:        KindException,
		Proto:       "tcp",
		Bind:        "0.0.0.0",
		EnvVar:      "TURN_SERVER_TCP_PORT",
		DefaultPort: 3479,
		Source:      "internal/turnserver/server.go",
		Reason:      "TURN relay cannot run over a Unix socket (not HTTP)",
		Decision:    "owner Q357 (audit Q356)",
	},
	{
		Name:        "tunnel STUN",
		Kind:        KindException,
		Proto:       "udp",
		Bind:        ":PORT (all interfaces)",
		EnvVar:      "TUNNEL_REGISTRY_STUN_PORT",
		DefaultPort: 13005,
		Source:      "internal/tunnel/stun.go",
		Reason:      "STUN is a binary UDP protocol (launcher uses 13005)",
		Decision:    "owner Q357 (audit Q356)",
	},
	{
		Name:        "tunnel control",
		Kind:        KindException,
		Proto:       "tcp",
		Bind:        ":PORT (all interfaces)",
		EnvVar:      "TUNNEL_REGISTRY_CONTROL_PORT",
		DefaultPort: 13003,
		Source:      "internal/tunnel/control.go",
		Reason:      "raw control channel for tunnel clients; carries no HTTP (launcher uses 13003)",
		Decision:    "owner Q357 (audit Q356); stays enabled",
	},
	{
		Name:        "tunnel public relay",
		Kind:        KindException,
		Proto:       "tcp",
		Bind:        ":PORT (all interfaces)",
		EnvVar:      "TUNNEL_REGISTRY_PUBLIC_RELAY_PORT",
		DefaultPort: 13004,
		Source:      "internal/tunnel/relay.go",
		Reason:      "raw relay for tunnelled peers; carries no HTTP (launcher uses 13004)",
		Decision:    "owner Q357 (audit Q356); stays enabled",
	},
	{
		Name:        "DHT libp2p",
		Kind:        KindException,
		Proto:       "tcp",
		Bind:        "/ip4/0.0.0.0, /ip6/::",
		EnvVar:      "DHT_PORT",
		DefaultPort: 0,
		Source:      "internal/dht/options_prod.go",
		Reason:      "libp2p peer traffic, not HTTP",
		Decision:    "owner Q357 (audit Q356); pinning DHT_PORT is open",
	},
	{
		Name:        "DHT port probe",
		Kind:        KindException,
		Proto:       "tcp",
		Bind:        ":PORT (closed immediately)",
		EnvVar:      "",
		DefaultPort: 0,
		Source:      "internal/dht/manager.go",
		Reason:      "auto-select probe for a free DHT port; never serves traffic",
		Decision:    "owner Q357 (audit Q356)",
	},
	{
		Name:        "STUN NAT probe (client)",
		Kind:        KindException,
		Proto:       "udp",
		Bind:        ":localPort (ephemeral, closed after probe)",
		EnvVar:      "",
		DefaultPort: 0,
		Source:      "internal/installer/stun_client.go",
		Reason:      "outbound client-side NAT discovery; binds a local UDP port to learn the mapping, closed after the probe, serves no traffic",
		Decision:    "accepted as client-side exception (owner pattern: accept; DIRECT_GwxBindGuard2)",
	},
}
