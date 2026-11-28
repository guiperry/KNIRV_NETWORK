package launcher

import (
	"strings"
	"testing"
)

// gatewayRefusesTunnelToken duplicates the value rules of readTunnelTokenFile in KNIRVGATEWAY
// (packages/KNIRVGATEWAY/internal/cloudflare/tunnel_token_file.go). The modules cannot import each
// other, so the predicate is copied here. Keep it in step with the gateway source: the file bytes
// are checked against maxTunnelTokenFileBytes (4 << 10), one trailing LF and then one trailing CR
// are trimmed, and the result is refused when it is blank or holds CR, LF or NUL.
func gatewayRefusesTunnelToken(data string) bool {
	const gatewayFileCap = 4 << 10
	if len(data) > gatewayFileCap {
		return true
	}
	tok := strings.TrimSuffix(data, "\n")
	tok = strings.TrimSuffix(tok, "\r")
	if strings.TrimSpace(tok) == "" {
		return true
	}
	return strings.ContainsAny(tok, "\r\n\x00")
}

// relationCases is the shared input set: every single byte, every byte inside a token, every byte
// at a token edge, named edge cases, and length boundaries.
func relationCases() []string {
	var cases []string
	for b := 0; b < 256; b++ {
		c := string([]byte{byte(b)})
		cases = append(cases, c, "tok"+c+"tok", "tok"+c, c+"tok")
	}
	cases = append(cases,
		"", " ", "\t", "\r\n", "\n\n", "tok\n\n", "tok\r", "tok\r\n",
		"\u00a0tok", "tok\u00a0", "\u0085tok", "tok\u3000", "tok\u200b", "\ufefftok",
		"tok en", "tok\u00a0en", "tok\x7fen", "tok\x1ben",
		strings.Repeat("a", 4095), strings.Repeat("a", 4096), strings.Repeat("a", 4097),
		strings.Repeat("a", 4095)+"\n", strings.Repeat("a", 4096)+"\n",
		strings.Repeat("é", 2048), strings.Repeat("é", 2049),
	)
	return cases
}

// TestLauncherRefusesSupersetOfGateway pins the relation between the launcher's value check and
// the gateway's: for every input, if the gateway refuses it the launcher must refuse it too. A
// launcher that accepts a value the gateway refuses writes a token the gateway then rejects, which
// silently loses the tunnel. The reverse (launcher refuses, gateway accepts) is the accepted
// fail-closed over-refusal; it is counted and logged, not failed.
func TestLauncherRefusesSupersetOfGateway(t *testing.T) {
	var onlyLauncher, both, neither, silentLoss int
	for _, in := range relationCases() {
		gw := gatewayRefusesTunnelToken(in)
		ln := validateTunnelTokenValue(in) != nil
		switch {
		case gw && !ln:
			silentLoss++
			t.Errorf("launcher ACCEPTS a value the gateway refuses (silent tunnel loss): input %q", in)
		case gw && ln:
			both++
		case !gw && ln:
			onlyLauncher++
		default:
			neither++
		}
	}
	t.Logf("relation over %d inputs: both refuse=%d, launcher-only refuse (over-refusal)=%d, both accept=%d, silent loss=%d",
		len(relationCases()), both, onlyLauncher, neither, silentLoss)
	if silentLoss != 0 {
		t.Fatalf("%d silent tunnel-loss inputs", silentLoss)
	}
}

// TestLauncherOverRefusalClassesAreDocumented: the launcher-only refusals are the documented
// classes (control characters other than CR, LF and NUL; DEL; blank edges). Each named example
// must be refused by the launcher and accepted by the gateway predicate, so the documented
// difference is real and stays what the package doc says.
func TestLauncherOverRefusalClassesAreDocumented(t *testing.T) {
	documented := map[string]string{
		"tab inside":        "tok\ten",
		"ESC inside":        "tok\x1ben",
		"DEL inside":        "tok\x7fen",
		"NBSP at leading":   "\u00a0tok",
		"NBSP at trailing":  "tok\u00a0",
		"ideographic space": "tok\u3000",
		"trailing tab":      "tok\t",
	}
	for name, in := range documented {
		if gatewayRefusesTunnelToken(in) {
			t.Errorf("%s: gateway predicate refuses %q; the documented over-refusal class is wrong", name, in)
		}
		if validateTunnelTokenValue(in) == nil {
			t.Errorf("%s: launcher accepts %q; the documented over-refusal class is wrong", name, in)
		}
	}
	// The edge cases the gateway itself refuses must stay refused by the launcher.
	for _, in := range []string{"tok\x00en", "tok\nen", "   ", "tok\n\n", "\n"} {
		if !gatewayRefusesTunnelToken(in) {
			t.Errorf("gateway predicate accepts %q; predicate copy is out of step with the gateway", in)
		}
		if validateTunnelTokenValue(in) == nil {
			t.Errorf("launcher accepts %q, which the gateway refuses", in)
		}
	}
}
