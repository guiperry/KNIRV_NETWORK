package tunnel

import (
	"testing"

	"go.uber.org/zap"
)

// T-232 W0: the accessors return the managers the service actually runs with,
// so wiring done through them reaches the relay and the registry.

func newAccessorTestService(t *testing.T) *Service {
	t.Helper()
	// Ports are never bound: NewService only builds the listeners; Start binds.
	return NewService(&Config{}, zap.NewNop())
}

func TestServiceTunnelManagerIsTheRelayManager(t *testing.T) {
	s := newAccessorTestService(t)
	tm := s.TunnelManager()
	if tm == nil {
		t.Fatal("TunnelManager() = nil")
	}
	if tm != s.tunnelManager || tm != s.handler.tunnelManager ||
		tm != s.controlListener.tunnelManager || tm != s.publicRelayListener.tunnelManager {
		t.Fatal("TunnelManager() is not the instance the handler, control and relay listeners use")
	}
	if s.TunnelManager() != tm {
		t.Fatal("TunnelManager() is not stable across calls")
	}
}

func TestServiceRegistryManagerIsTheServiceRegistry(t *testing.T) {
	s := newAccessorTestService(t)
	rm := s.RegistryManager()
	if rm == nil {
		t.Fatal("RegistryManager() = nil")
	}
	if rm != s.registryManager || rm != s.handler.registryManager || rm != s.controlListener.registryManager {
		t.Fatal("RegistryManager() is not the instance the handler and control listener use")
	}
	if s.RegistryManager() != rm {
		t.Fatal("RegistryManager() is not stable across calls")
	}
}

// Two services never share managers: an accessor must not return a package-level
// or freshly built instance.
func TestServiceAccessorsArePerService(t *testing.T) {
	a, b := newAccessorTestService(t), newAccessorTestService(t)
	if a.TunnelManager() == b.TunnelManager() {
		t.Fatal("two services share a TunnelManager")
	}
	if a.RegistryManager() == b.RegistryManager() {
		t.Fatal("two services share a RegistryManager")
	}
}
