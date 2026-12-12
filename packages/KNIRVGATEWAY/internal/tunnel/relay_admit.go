package tunnel

// Resource ticket admission on the public relay path (Q509 Unit A, W1-W2). This
// file is DORMANT: nothing in production installs a gate (server.go is held, Q454),
// so until a later unit calls SetResourceTicketGate the relay behaves exactly as
// before and RelayMessage.ResourceAuth is ignored.
//
// Hard lines:
//   - The gate, its trusted roots and the chain id come from gateway configuration
//     (gate_config.go), never from a request or from a ticket.
//   - The resource, action and audience the ticket must cover are the gateway's own
//     (RelayAdmission), never taken from the request.
//   - A request names the connection the ticket is presented on; the gate accepts it
//     only if it equals the connection id inside the SIGNED ticket (so the request
//     can select a connection but never assert one the root did not sign). A ticket
//     that names a holder key additionally needs a holder proof over (ticket,
//     connection, nonce).
//   - A connection open is not a charge: Admit is AdmitSpend with cost 0. It still
//     counts one use. A relay that fails AFTER admission (no such dev, dev gone)
//     has consumed that use: documented, pinned by a test.
//   - The gate counters are in memory per gateway process: a restart resets them.
//     The durable limit on spending is the Oracle capture, not this gate; a pass
//     through this gate is not proof of payment.

import (
	"errors"
	"time"

	"github.com/guiperry/knirv-sdk-go/signing"
)

var (
	// ErrResourceTicketGateNil is returned by SetResourceTicketGate for a nil gate.
	// A nil gate is refused, never "allow when unset" and never a way to clear one.
	ErrResourceTicketGateNil = errors.New("resource ticket gate is nil (refused)")
	// ErrRelayAdmissionConfig is returned for an unusable RelayAdmission.
	ErrRelayAdmissionConfig = errors.New("relay admission scope is not usable (fail closed)")
	// ErrRelayResourceMissing is returned when a gate is installed and the relay
	// message carries no resource ticket.
	ErrRelayResourceMissing = errors.New("relay request carries no resource ticket (a gate is installed)")
)

const (
	// DefaultRelayResource, DefaultRelayAction and DefaultRelayAudience are the
	// built-in scope a relay resource ticket must cover when the configuration does
	// not set one (owner rule: a default plus a config key). The labels are new and
	// need owner confirmation; the config keys relay_resource, relay_action and
	// relay_audience override them.
	DefaultRelayResource = "knirv://gateway/tunnel/relay"
	DefaultRelayAction   = "open"
	DefaultRelayAudience = "gateway"

	maxRelayScopeLen = 512
)

// RelayAdmission is the scope a relay resource ticket must cover. It is gateway
// configuration. Empty fields take the built-in defaults.
type RelayAdmission struct {
	Resource string
	Action   string
	Audience string
}

func (a RelayAdmission) withDefaults() (RelayAdmission, error) {
	if a.Resource == "" {
		a.Resource = DefaultRelayResource
	}
	if a.Action == "" {
		a.Action = DefaultRelayAction
	}
	if a.Audience == "" {
		a.Audience = DefaultRelayAudience
	}
	for _, s := range []string{a.Resource, a.Action, a.Audience} {
		if len(s) > maxRelayScopeLen {
			return RelayAdmission{}, ErrRelayAdmissionConfig
		}
	}
	return a, nil
}

// RelayHolderProof is the wire form of HolderProof.
type RelayHolderProof struct {
	Nonce  string                `json:"nonce"`
	Signed signing.SignedMessage `json:"signed"`
}

// RelayResourceAuth is the resource ticket part of a relay message.
type RelayResourceAuth struct {
	// Ticket is the root-signed resource ticket record.
	Ticket signing.ResourceTicketRecord `json:"ticket"`
	// ConnectionID names the connection the ticket is presented on. It must equal
	// the signed ticket's connection_id (the gate refuses any other value).
	ConnectionID string `json:"connectionId"`
	// HolderProof answers the ticket's holder key, when the ticket names one.
	HolderProof *RelayHolderProof `json:"holderProof,omitempty"`
}

type resourceGateState struct {
	gate *ResourceTicketGate
	adm  RelayAdmission
}

// SetResourceTicketGate installs the resource ticket gate for the public relay.
// A nil gate is refused with ErrResourceTicketGateNil and changes nothing. adm is
// the scope the relay tickets must cover (empty fields take the defaults). From
// then on every relay request needs a valid resource ticket in addition to the
// legacy gateway challenge ticket.
func (tm *TunnelManager) SetResourceTicketGate(g *ResourceTicketGate, adm RelayAdmission) error {
	if g == nil {
		return ErrResourceTicketGateNil
	}
	full, err := adm.withDefaults()
	if err != nil {
		return err
	}
	tm.mu.Lock()
	tm.resourceGate = &resourceGateState{gate: g, adm: full}
	tm.mu.Unlock()
	return nil
}

func (tm *TunnelManager) getResourceGate() *resourceGateState {
	tm.mu.RLock()
	defer tm.mu.RUnlock()
	return tm.resourceGate
}

// AdmitRelayResource decides whether the relay message may proceed. With no gate
// installed it returns nil (today's behaviour). With a gate it returns nil only
// when the message carries a resource ticket the gate admits at cost 0; any other
// outcome is an error and the caller must refuse and close the connection. A
// refusal records nothing in the gate.
func (tm *TunnelManager) AdmitRelayResource(msg *RelayMessage, now time.Time) error {
	st := tm.getResourceGate()
	if st == nil {
		return nil
	}
	if msg == nil || msg.ResourceAuth == nil {
		return ErrRelayResourceMissing
	}
	a := msg.ResourceAuth
	var proof *HolderProof
	if a.HolderProof != nil {
		proof = &HolderProof{Nonce: a.HolderProof.Nonce, Signed: a.HolderProof.Signed}
	}
	return st.gate.Admit(a.Ticket, st.adm.Resource, st.adm.Action, st.adm.Audience, a.ConnectionID, now, proof)
}

// relayTicketIDForLog returns the request's ticket id for a log line, capped. The
// id is an identifier, not a secret; it is request supplied, so it is bounded.
func relayTicketIDForLog(msg *RelayMessage) string {
	if msg == nil || msg.ResourceAuth == nil {
		return ""
	}
	id := msg.ResourceAuth.Ticket.Ticket.TicketID
	if len(id) > 64 {
		id = id[:64]
	}
	return id
}

// resourceRefusalClass maps an admission error to a short class name for logs.
// It never includes the error text (which could echo request data).
func resourceRefusalClass(err error) string {
	switch {
	case errors.Is(err, ErrRelayResourceMissing):
		return "missing"
	case errors.Is(err, ErrResourceTicketScope):
		return "scope"
	case errors.Is(err, ErrResourceTicketConnection):
		return "connection"
	case errors.Is(err, ErrResourceTicketUses):
		return "uses"
	case errors.Is(err, ErrResourceTicketBudget):
		return "budget"
	case errors.Is(err, ErrResourceTicketReused):
		return "reused"
	case errors.Is(err, ErrResourceTicketOverspend):
		return "overspend"
	case errors.Is(err, ErrResourceTicketHolderKey),
		errors.Is(err, ErrResourceTicketHolderProof),
		errors.Is(err, ErrResourceTicketHolderKeyMismatch):
		return "holder"
	case errors.Is(err, ErrResourceTicketNoRoots):
		return "no_roots"
	default:
		return "invalid"
	}
}
