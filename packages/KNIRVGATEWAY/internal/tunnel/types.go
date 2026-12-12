package tunnel

import (
	"crypto/ed25519"
	"net"
	"strconv"
	"sync"
	"time"
)

// NodeInfo represents information about a registered node
type NodeInfo struct {
	DevID           string    `json:"devId"`
	ChainID         string    `json:"chainId,omitempty"`
	InternalIP      string    `json:"internalIp,omitempty"`
	InternalP2PPort int       `json:"internalP2pPort,omitempty"`
	PublicIP        string    `json:"publicIp,omitempty"`
	PublicP2PPort   int       `json:"publicP2pPort,omitempty"`
	Type            string    `json:"type"`
	LastSeen        time.Time `json:"lastSeen"`
	ControlSocketID string    `json:"controlSocketId,omitempty"`
	IsTunneled      bool      `json:"isTunneled"`
	IsBootnode      bool      `json:"isBootnode,omitempty"`
	PublicRelayURL  string    `json:"publicRelayUrl,omitempty"`
}

// ConnectionInfo represents information about an active connection
type ConnectionInfo struct {
	ID         string    `json:"id"`
	Type       string    `json:"type"`
	SourceIP   string    `json:"sourceIp"`
	SourcePort int       `json:"sourcePort"`
	LastSeen   time.Time `json:"lastSeen"`
	Socket     net.Conn  `json:"-"`
}

// URIGenerateRequest represents a request to generate a URI
type URIGenerateRequest struct {
	DevID        string `json:"devId"`
	ResourceType string `json:"resourceType,omitempty"`
	SubPath      string `json:"subPath,omitempty"`
}

// URIGenerateResponse represents the response from URI generation
type URIGenerateResponse struct {
	URI          string                `json:"uri"`
	ResourceID   string                `json:"resourceId"`
	ResourceType string                `json:"resourceType"`
	SubPath      string                `json:"subPath"`
	DirectInfo   *DirectConnectionInfo `json:"directInfo,omitempty"`
}

// DirectConnectionInfo represents direct connection information
type DirectConnectionInfo struct {
	IP   string `json:"ip"`
	Port int    `json:"port"`
}

// URIResolveRequest represents a request to resolve a URI
type URIResolveRequest struct {
	URI string `json:"uri"`
}

// URIResolveResponse represents the response from URI resolution
type URIResolveResponse struct {
	OriginalURI        string `json:"originalUri"`
	ResolvedIdentifier string `json:"resolvedIdentifier"`
	ResourceType       string `json:"resourceType"`
	SubPathWithQuery   string `json:"subPathWithQuery"`
	Authority          string `json:"authority"`
	ConnectionType     string `json:"connectionType,omitempty"`
	TargetPeerID       string `json:"targetPeerId,omitempty"`
	Multiaddress       string `json:"multiaddress,omitempty"`
	TunnelServerHost   string `json:"tunnelServerHost,omitempty"`
	TunnelServerPort   int    `json:"tunnelServerPort,omitempty"`
	RelayProtocolInfo  string `json:"relayProtocolInfo,omitempty"`
}

// ControlMessage represents messages sent over the control channel
type ControlMessage struct {
	Action          string `json:"action"`
	DevID           string `json:"devId,omitempty"`
	ChainID         string `json:"chainId,omitempty"`
	InternalIP      string `json:"internalIp,omitempty"`
	InternalP2PPort int    `json:"internalP2pPort,omitempty"`
	Type            string `json:"type,omitempty"`
	Timestamp       int64  `json:"timestamp,omitempty"`
	Status          string `json:"status,omitempty"`
	Message         string `json:"message,omitempty"`
	Token           string `json:"token,omitempty"`
	// RelaySessionToken is set on a RELAY_REQUEST message pushed to a dev's
	// control channel. It is a one-time token the dev must present (via
	// RelayBindMessage) on a *second*, dedicated TCP connection to the public
	// relay port. The control connection itself is never used to carry relay
	// bytes — see RelayBindMessage and TunnelManager.RequestRelayDataConn.
	RelaySessionToken string `json:"relaySessionToken,omitempty"`
}

// RelayMessage represents messages for relay setup from an external caller:
// the first line an external client sends to the public relay port to reach
// an internal dev by its devId. The caller must also present a signed,
// single-use GatewayChallengeTicket (Q382/Q384); the legacy bare-peer-ID
// fallback has been removed in favour of this fail-closed handshake.
type RelayMessage struct {
	TargetPeerID           string                 `json:"targetPeerId"`
	GatewayChallengeTicket GatewayChallengeTicket `json:"gatewayChallengeTicket"`
	// ResourceAuth is the optional signed resource ticket (Q509 Unit A, W2). It is
	// REQUIRED only while a ResourceTicketGate is installed on the manager
	// (SetResourceTicketGate); with no gate the field is ignored and the relay
	// behaves exactly as before. The legacy GatewayChallengeTicket stays required.
	ResourceAuth *RelayResourceAuth `json:"resourceAuth,omitempty"`
}

// GatewayChallengeTicket is a single-use, signature-checked admission ticket an
// external client must present on the public relay port (Q382/Q384). The relay
// accepts a relay request only if the ticket (a) is present, (b) carries a
// signature that verifies against the root key or a promoted-bootnode key,
// (c) is unexpired and not from the far future, and (d) has not been seen
// before (single-use).
//
// Signing covers every field except Signature, in a fixed order, so a verifier
// that only trusts the root/promoted-bootnode public keys cannot be fooled by a
// client tampering with the nonce, target, or validity window.
type GatewayChallengeTicket struct {
	Nonce        string `json:"nonce"`
	TargetPeerID string `json:"targetPeerId"`
	Issuer       string `json:"issuer"` // "root" or "bootnode" — informational; signature is the real check
	IssuedAt     int64  `json:"issuedAt"`
	ExpiresAt    int64  `json:"expiresAt"`
	Signature    []byte `json:"signature"`
}

// signedPayload returns the canonical bytes that must be signed/verified:
// every field except Signature, in a fixed field order, NUL-separated.
func (t *GatewayChallengeTicket) signedPayload() []byte {
	return []byte(t.Nonce + "\x00" +
		t.TargetPeerID + "\x00" +
		t.Issuer + "\x00" +
		strconv.FormatInt(t.IssuedAt, 10) + "\x00" +
		strconv.FormatInt(t.ExpiresAt, 10))
}

// Sign produces Signature for this ticket using priv. It leaves Issuer set by
// the caller (so the ticket records who issued it), and signs the canonical
// payload of every other field.
func (t *GatewayChallengeTicket) Sign(priv ed25519.PrivateKey) {
	t.Signature = ed25519.Sign(priv, t.signedPayload())
}

// VerifySignature reports whether Signature is valid for any of the given
// trusted public keys (the root key, or any promoted-bootnode key).
func (t *GatewayChallengeTicket) VerifySignature(trusted []ed25519.PublicKey) bool {
	if len(t.Signature) != ed25519.SignatureSize {
		return false
	}
	for _, k := range trusted {
		if ed25519.Verify(k, t.signedPayload(), t.Signature) {
			return true
		}
	}
	return false
}

// TicketVerifier authenticates a gateway challenge ticket's signature and
// freshness. Single-use replay protection is enforced by TunnelManager, which
// holds the used-nonce set. The production verifier trusts the root and
// promoted-bootnode public keys (Q384).
type TicketVerifier interface {
	// TrustedKeys returns the public keys against which a ticket signature is
	// checked (root, and any promoted bootnode keys).
	TrustedKeys() []ed25519.PublicKey
	// MaxTicketAge bounds how old a ticket may be and how far in the future its
	// IssuedAt may be while still accepted.
	MaxTicketAge() time.Duration
}

// StaticKeyVerifier is the production TicketVerifier: it trusts a fixed set of
// public keys (the root key and any promoted-bootnode keys) and accepts tickets
// up to MaxAge old or in the near future. The owner wires this with the real key
// material loaded from the gateway's key store (see Q384 / owner notes).
type StaticKeyVerifier struct {
	Keys   []ed25519.PublicKey
	MaxAge time.Duration
}

func (s StaticKeyVerifier) TrustedKeys() []ed25519.PublicKey { return s.Keys }

func (s StaticKeyVerifier) MaxTicketAge() time.Duration {
	if s.MaxAge == 0 {
		return 5 * time.Minute
	}
	return s.MaxAge
}

// RelayBindMessage is the first line a dev's second, dedicated connection to
// the public relay port sends in response to a RELAY_REQUEST, binding that
// connection to the pending relay session instead of opening a new one.
type RelayBindMessage struct {
	RelaySessionToken string `json:"relaySessionToken"`
}

// StatusResponse represents the status endpoint response
type StatusResponse struct {
	Status                string                 `json:"status"`
	Version               string                 `json:"version"`
	Uptime                string                 `json:"uptime"`
	UptimeMs              int64                  `json:"uptimeMs"`
	RegisteredConnections int                    `json:"registeredConnections"`
	ActiveConnections     int                    `json:"activeConnections"`
	MemoryUsage           MemoryUsage            `json:"memoryUsage"`
	HTTPAPIPort           int                    `json:"httpApiPort"`
	ControlListenerPort   int                    `json:"controlListenerPort"`
	PublicRelayPort       int                    `json:"publicRelayPort"`
	Timestamp             string                 `json:"timestamp"`
	Connections           map[string]interface{} `json:"connections,omitempty"`
}

// MemoryUsage represents memory usage information
type MemoryUsage struct {
	RSS       uint64 `json:"rss"`
	HeapTotal uint64 `json:"heapTotal"`
	HeapUsed  uint64 `json:"heapUsed"`
}

// Global connection registry (similar to Node.js global)
var (
	connectionRegistry   = make(map[string]*ConnectionInfo)
	connectionRegistryMu sync.RWMutex
)
