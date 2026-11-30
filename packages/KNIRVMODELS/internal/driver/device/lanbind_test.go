package device

import (
	"net"
	"strings"
	"testing"
)

// lanBindIfaceAddrs builds an injected interface list from literal IPs.
func lanBindIfaceAddrs(ips ...string) func() ([]net.Addr, error) {
	return func() ([]net.Addr, error) {
		var out []net.Addr
		for _, s := range ips {
			ip := net.ParseIP(s)
			if ip == nil {
				continue
			}
			out = append(out, &net.IPNet{IP: ip, Mask: net.CIDRMask(24, 32)})
		}
		return out, nil
	}
}

func lanBindEnv(vals map[string]string) func(string) string {
	return func(k string) string { return vals[k] }
}

func TestParseLANBindAddr_Accepts(t *testing.T) {
	for _, s := range []string{"192.168.12.151", "10.0.0.7", "172.16.4.2", "127.0.0.1", "fd00::5"} {
		if _, err := ParseLANBindAddr(s); err != nil {
			t.Errorf("ParseLANBindAddr(%q) refused: %v", s, err)
		}
	}
}

func TestParseLANBindAddr_Refuses(t *testing.T) {
	cases := map[string]string{
		"empty":         "",
		"spaces":        "   ",
		"ipv4 wildcard": "0.0.0.0",
		"ipv6 wildcard": "::",
		"hostname":      "miner.local",
		"public v4":     "8.8.8.8",
		"public v6":     "2001:4860:4860::8888",
		"multicast":     "224.0.0.1",
		"broadcast":     "255.255.255.255",
		"link-local":    "169.254.10.10",
	}
	for name, s := range cases {
		if _, err := ParseLANBindAddr(s); err == nil {
			t.Errorf("%s: ParseLANBindAddr(%q) accepted, want refusal", name, s)
		}
	}
}

func TestResolveLANBind_FlagWinsOverEnv(t *testing.T) {
	got, err := resolveLANBind("192.168.1.20", lanBindEnv(map[string]string{LANBindEnv: "192.168.1.30"}), lanBindIfaceAddrs())
	if err != nil || got != "192.168.1.20" {
		t.Fatalf("got %q, %v; want flag value 192.168.1.20", got, err)
	}
}

func TestResolveLANBind_EnvUsedWhenFlagUnset(t *testing.T) {
	got, err := resolveLANBind("", lanBindEnv(map[string]string{LANBindEnv: "10.1.2.3"}), lanBindIfaceAddrs("192.168.1.9", "10.9.9.9"))
	if err != nil || got != "10.1.2.3" {
		t.Fatalf("got %q, %v; want env value 10.1.2.3", got, err)
	}
}

func TestResolveLANBind_ExplicitWildcardRefused(t *testing.T) {
	_, err := resolveLANBind("0.0.0.0", lanBindEnv(nil), lanBindIfaceAddrs("192.168.1.9"))
	if err == nil || !strings.Contains(err.Error(), "-bind") {
		t.Fatalf("explicit wildcard flag: err=%v, want refusal naming -bind", err)
	}
	_, err = resolveLANBind("", lanBindEnv(map[string]string{LANBindEnv: "0.0.0.0"}), lanBindIfaceAddrs("192.168.1.9"))
	if err == nil || !strings.Contains(err.Error(), LANBindEnv) {
		t.Fatalf("env wildcard: err=%v, want refusal naming %s", err, LANBindEnv)
	}
}

func TestResolveLANBind_AutoPicksSingleprivate(t *testing.T) {
	// Public, loopback and link-local addresses are not candidates.
	got, err := resolveLANBind("", lanBindEnv(nil), lanBindIfaceAddrs("8.8.4.4", "127.0.0.1", "169.254.3.3", "192.168.12.151"))
	if err != nil || got != "192.168.12.151" {
		t.Fatalf("got %q, %v; want 192.168.12.151", got, err)
	}
}

func TestResolveLANBind_AutoRefusesNone(t *testing.T) {
	_, err := resolveLANBind("", lanBindEnv(nil), lanBindIfaceAddrs("8.8.4.4", "127.0.0.1"))
	if err == nil || !strings.Contains(err.Error(), LANBindEnv) {
		t.Fatalf("no private candidate: err=%v, want refusal naming %s", err, LANBindEnv)
	}
}

func TestResolveLANBind_AutoRefusesMultiple(t *testing.T) {
	_, err := resolveLANBind("", lanBindEnv(nil), lanBindIfaceAddrs("192.168.1.9", "10.0.0.4"))
	if err == nil || !strings.Contains(err.Error(), LANBindEnv) || !strings.Contains(err.Error(), "2 private") {
		t.Fatalf("two private candidates: err=%v, want refusal naming %s and the count", err, LANBindEnv)
	}
}

func TestResolveLANBind_AutoDedupesSameAddress(t *testing.T) {
	got, err := resolveLANBind("", lanBindEnv(nil), lanBindIfaceAddrs("192.168.1.9", "192.168.1.9"))
	if err != nil || got != "192.168.1.9" {
		t.Fatalf("duplicate address: got %q, %v", got, err)
	}
}

func TestNewStratumServer_RefusesWildcardWithoutListening(t *testing.T) {
	for _, host := range []string{"0.0.0.0", "", "::", "8.8.8.8"} {
		srv, err := NewStratumServer(host, 0, "u", "p")
		if err == nil {
			srv.Close()
			t.Fatalf("NewStratumServer(%q) succeeded; want refusal", host)
		}
	}
}

func TestNewStratumServer_LoopbackStillWorks(t *testing.T) {
	srv, err := NewStratumServer("127.0.0.1", 0, "u", "p")
	if err != nil {
		t.Fatalf("loopback refused: %v", err)
	}
	srv.Close()
}

func TestSetLANBindAddr_ValidatesAndClears(t *testing.T) {
	if err := SetLANBindAddr("0.0.0.0"); err == nil {
		t.Fatal("wildcard accepted by SetLANBindAddr")
	}
	if err := SetLANBindAddr("192.168.5.5"); err != nil {
		t.Fatalf("private refused: %v", err)
	}
	if got := lanBindAddrOverride(); got != "192.168.5.5" {
		t.Fatalf("override = %q", got)
	}
	if err := SetLANBindAddr(""); err != nil || lanBindAddrOverride() != "" {
		t.Fatalf("clear failed: %v", err)
	}
}
