package config

import "testing"

// T-232 W4: relay lease admission is a gateway Server config field, default
// false. Only an explicit true turns it on; any other value leaves it off.
func TestGatewayLeaseAdmissionDefaultOff(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("KNIRV_NETWORK_MODE", "testnet")
	for _, v := range []string{"", "false", "0", "no", "TRUE ", "on", "enable"} {
		t.Setenv("KNIRV_GATEWAY_LEASE_ADMISSION", v)
		cfg, err := Load()
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if cfg.GatewayLeaseAdmission {
			t.Fatalf("KNIRV_GATEWAY_LEASE_ADMISSION=%q: lease admission on, want off", v)
		}
	}
	t.Setenv("KNIRV_GATEWAY_LEASE_ADMISSION", "true")
	t.Setenv("KNIRV_GATEWAY_LEASE_CHECK_URL", "http://127.0.0.1:8090")
	t.Setenv("KNIRV_GATEWAY_LEASE_RESOURCE_PREFIX", "knirv://stem/")
	t.Setenv("KNIRV_GATEWAY_LEASE_ACTION", "use")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.GatewayLeaseAdmission || cfg.GatewayLeaseCheckURL != "http://127.0.0.1:8090" ||
		cfg.GatewayLeaseResourcePrefix != "knirv://stem/" || cfg.GatewayLeaseAction != "use" {
		t.Fatalf("explicit lease settings not loaded: %+v", []any{cfg.GatewayLeaseAdmission, cfg.GatewayLeaseCheckURL, cfg.GatewayLeaseResourcePrefix, cfg.GatewayLeaseAction})
	}
}
