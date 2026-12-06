package inferencer

// Broker capability pointer resolution.
//
// Source: artificial_identity_pivot.md §6.1 (the Broker resolves the knirv://
// pointer) and §15.5 steps 1-2 (publisher tunnel endpoints are issued by the
// gateway, not supplied by the publisher).
//
// Scope of this file: parsing a pointer and resolving its publisher to a
// gateway-issued endpoint. It does NOT request a grant, present a ticket or
// make the call. The grant and ticket wire formats are not defined in the
// spec yet (§6.1 gives ticket fields only, §6 "Ticket fields"), so no
// call-with-ticket is implemented here.

import (
	"errors"
	"fmt"
	"strings"
)

const capabilityPointerScheme = "knirv://"

var (
	// ErrInvalidCapabilityPointer is returned for anything that is not
	// knirv://<publisher>/<capability>.
	ErrInvalidCapabilityPointer = errors.New("broker: invalid knirv capability pointer")
	// ErrNoPublisherEndpoint is returned when the gateway has not issued an
	// endpoint for the publisher. Resolution fails closed: there is no
	// fallback to a free-form or publisher-supplied URL.
	ErrNoPublisherEndpoint = errors.New("broker: no gateway-issued endpoint for publisher")
	// ErrNilEndpointIssuer is returned when no issuer is supplied.
	ErrNilEndpointIssuer = errors.New("broker: no endpoint issuer configured")
)

// CapabilityPointer is a parsed knirv://<publisher>/<capability> reference.
type CapabilityPointer struct {
	Publisher  string
	Capability string
}

// EndpointIssuer supplies the gateway-issued tunnel endpoint for a publisher.
// The gateway implements it; this package does not.
type EndpointIssuer interface {
	// PublisherEndpoint returns the endpoint issued for publisher. ok is false
	// when the gateway has issued none.
	PublisherEndpoint(publisher string) (endpoint string, ok bool)
}

// ParseCapabilityPointer parses knirv://<publisher>/<capability>.
//
// The spec does not define the segment grammar. This parser accepts segments
// of ASCII letters, digits, '.', '_' and '-', excluding "." and "..", and
// rejects everything else, including extra path segments, query strings,
// fragments, whitespace and other schemes.
func ParseCapabilityPointer(pointer string) (CapabilityPointer, error) {
	if !strings.HasPrefix(pointer, capabilityPointerScheme) {
		return CapabilityPointer{}, fmt.Errorf("%w: missing %s scheme", ErrInvalidCapabilityPointer, capabilityPointerScheme)
	}
	rest := strings.TrimPrefix(pointer, capabilityPointerScheme)
	parts := strings.Split(rest, "/")
	if len(parts) != 2 {
		return CapabilityPointer{}, fmt.Errorf("%w: want knirv://<publisher>/<capability>", ErrInvalidCapabilityPointer)
	}
	if !validPointerSegment(parts[0]) {
		return CapabilityPointer{}, fmt.Errorf("%w: bad publisher segment", ErrInvalidCapabilityPointer)
	}
	if !validPointerSegment(parts[1]) {
		return CapabilityPointer{}, fmt.Errorf("%w: bad capability segment", ErrInvalidCapabilityPointer)
	}
	return CapabilityPointer{Publisher: parts[0], Capability: parts[1]}, nil
}

func validPointerSegment(s string) bool {
	if s == "" || s == "." || s == ".." {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '.', c == '_', c == '-':
		default:
			return false
		}
	}
	return true
}

// ResolveCapabilityPointer parses pointer and returns the gateway-issued
// endpoint for its publisher. It fails closed: a nil issuer, an unknown
// publisher, or an empty endpoint returns an error and no endpoint.
func ResolveCapabilityPointer(pointer string, issuer EndpointIssuer) (string, error) {
	p, err := ParseCapabilityPointer(pointer)
	if err != nil {
		return "", err
	}
	if issuer == nil {
		return "", ErrNilEndpointIssuer
	}
	endpoint, ok := issuer.PublisherEndpoint(p.Publisher)
	if !ok || endpoint == "" {
		return "", fmt.Errorf("%w: %s", ErrNoPublisherEndpoint, p.Publisher)
	}
	return endpoint, nil
}
