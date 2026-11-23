package runtime

import (
	"strings"
	"testing"

	"ulora/internal/api"
)

// countingProvider records each connector lookup, so a test can tell a refusal
// that happened before the lookup from one that happened after it.
type countingProvider struct {
	calls int
}

func (p *countingProvider) ConnectorFor(api.BaseModelSpec, int) ([][]float32, [][]float32, error) {
	p.calls++
	pIn, pOut := identityConnector()
	return pIn, pOut, nil
}

// Bind must call Validate before it looks anything up. A target with an unset or
// non-positive param_count is refused, and the provider is never consulted.
func TestBindRefusesUnusableParamCountBeforeLookup(t *testing.T) {
	module := "self_attn.q_proj"
	bundle := writeCanonicalBundle(t, []string{module},
		map[string][][]float32{module + "/lora_A": canonicalA(), module + "/lora_B": canonicalB()})

	for _, pc := range []string{"", "0", "-3b"} {
		provider := &countingProvider{}
		binder, err := NewBinder(WithBundlePath(bundle), WithConnectorProvider(provider))
		if err != nil {
			t.Fatalf("open bundle: %v", err)
		}
		target := targetSpec()
		target.ParamCount = pc
		_, err = binder.Bind(target)
		if err == nil {
			t.Fatalf("bind with param_count %q must be refused", pc)
		}
		if !strings.Contains(err.Error(), "param_count") {
			t.Fatalf("param_count %q: error must name the field, got: %v", pc, err)
		}
		if provider.calls != 0 {
			t.Fatalf("param_count %q: provider consulted %d time(s) before refusal", pc, provider.calls)
		}
	}
}
