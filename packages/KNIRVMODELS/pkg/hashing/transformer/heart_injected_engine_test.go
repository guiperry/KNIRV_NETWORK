package transformer

import (
	"testing"

	hands "knirvmodels/pkg/hands"
	gpt "knirvmodels/pkg/hands/gpt"
)

func tinyInjectedGorgonite() gpt.Config {
	return gpt.Config{
		VocabSize: 16, EmbedDim: 8, NumHeads: 2, NumLayers: 1,
		ContextLen: 16, FFNHiddenDim: 16, DecayAlpha: 1.0,
	}
}

// TestHEARTUsesInjectedGorgoniteEngine: a HANDS engine injected through the config is
// the engine HEART reasons with (no second engine is built from a checkpoint).
func TestHEARTUsesInjectedGorgoniteEngine(t *testing.T) {
	gcfg := tinyInjectedGorgonite()
	eng := hands.NewEngine(&gcfg, "")
	cfg := &HEARTConfig{Gorgonite: gcfg, GorgoniteEngine: eng}
	svc, err := NewHEARTServiceWithConfig(cfg)
	if err != nil {
		t.Fatalf("NewHEARTServiceWithConfig: %v", err)
	}
	if svc.engine != eng {
		t.Fatalf("HEART engine %p is not the injected HANDS engine %p", svc.engine, eng)
	}
}

// TestHEARTBuildsWithoutInjectedEngine: with no injection and no checkpoint, HEART
// still builds and holds no GPT engine of its own (the pre-existing behaviour).
func TestHEARTBuildsWithoutInjectedEngine(t *testing.T) {
	gcfg := tinyInjectedGorgonite()
	svc, err := NewHEARTServiceWithConfig(&HEARTConfig{Gorgonite: gcfg})
	if err != nil {
		t.Fatalf("NewHEARTServiceWithConfig without injection: %v", err)
	}
	if svc == nil || svc.engine != nil {
		t.Fatalf("expected a HEART service with no injected or checkpoint engine")
	}
}
