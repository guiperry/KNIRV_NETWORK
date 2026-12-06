package inferencer

import (
	"errors"
	"testing"
)

type fakeEndpointIssuer struct {
	endpoints map[string]string
	asked     []string
}

func (f *fakeEndpointIssuer) PublisherEndpoint(publisher string) (string, bool) {
	f.asked = append(f.asked, publisher)
	e, ok := f.endpoints[publisher]
	return e, ok
}

func TestResolveCapabilityPointer_ValidResolvesToIssuedEndpoint(t *testing.T) {
	iss := &fakeEndpointIssuer{endpoints: map[string]string{
		"acme": "tunnel://gw/pub/acme-7f3",
	}}
	got, err := ResolveCapabilityPointer("knirv://acme/search.web", iss)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "tunnel://gw/pub/acme-7f3" {
		t.Fatalf("endpoint = %q", got)
	}
	if len(iss.asked) != 1 || iss.asked[0] != "acme" {
		t.Fatalf("issuer asked for %v, want [acme]", iss.asked)
	}
}

func TestParseCapabilityPointer_Fields(t *testing.T) {
	p, err := ParseCapabilityPointer("knirv://Pub-1.x/cap_v2")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if p.Publisher != "Pub-1.x" || p.Capability != "cap_v2" {
		t.Fatalf("parsed = %+v", p)
	}
}

func TestParseCapabilityPointer_MalformedRejected(t *testing.T) {
	bad := []string{
		"",
		"knirv:",
		"knirv://",
		"knirv://acme",
		"knirv://acme/",
		"knirv:///cap",
		"knirv://acme/cap/extra",
		"knirv://acme/cap?x=1",
		"knirv://acme/cap#frag",
		"knirv://acme/..",
		"knirv://../cap",
		"knirv://ac me/cap",
		"knirv://acme/ca\np",
		"https://acme/cap",
		"KNIRV://acme/cap",
		"//acme/cap",
		"knirv://acme%2Fx/cap",
	}
	for _, s := range bad {
		if _, err := ParseCapabilityPointer(s); !errors.Is(err, ErrInvalidCapabilityPointer) {
			t.Errorf("ParseCapabilityPointer(%q) err = %v, want ErrInvalidCapabilityPointer", s, err)
		}
	}
}

func TestResolveCapabilityPointer_MalformedRejectedBeforeIssuer(t *testing.T) {
	iss := &fakeEndpointIssuer{endpoints: map[string]string{"acme": "tunnel://x"}}
	got, err := ResolveCapabilityPointer("https://acme/cap", iss)
	if !errors.Is(err, ErrInvalidCapabilityPointer) {
		t.Fatalf("err = %v, want ErrInvalidCapabilityPointer", err)
	}
	if got != "" {
		t.Fatalf("endpoint = %q, want empty", got)
	}
	if len(iss.asked) != 0 {
		t.Fatalf("issuer consulted for malformed pointer: %v", iss.asked)
	}
}

func TestResolveCapabilityPointer_UnknownPublisherFailsClosed(t *testing.T) {
	iss := &fakeEndpointIssuer{endpoints: map[string]string{"acme": "tunnel://x"}}
	got, err := ResolveCapabilityPointer("knirv://stranger/cap", iss)
	if !errors.Is(err, ErrNoPublisherEndpoint) {
		t.Fatalf("err = %v, want ErrNoPublisherEndpoint", err)
	}
	if got != "" {
		t.Fatalf("endpoint = %q, want empty (no fallback)", got)
	}
}

func TestResolveCapabilityPointer_EmptyIssuedEndpointFailsClosed(t *testing.T) {
	iss := &fakeEndpointIssuer{endpoints: map[string]string{"acme": ""}}
	got, err := ResolveCapabilityPointer("knirv://acme/cap", iss)
	if !errors.Is(err, ErrNoPublisherEndpoint) {
		t.Fatalf("err = %v, want ErrNoPublisherEndpoint", err)
	}
	if got != "" {
		t.Fatalf("endpoint = %q, want empty", got)
	}
}

func TestResolveCapabilityPointer_NilIssuerFailsClosed(t *testing.T) {
	got, err := ResolveCapabilityPointer("knirv://acme/cap", nil)
	if !errors.Is(err, ErrNilEndpointIssuer) {
		t.Fatalf("err = %v, want ErrNilEndpointIssuer", err)
	}
	if got != "" {
		t.Fatalf("endpoint = %q, want empty", got)
	}
}
