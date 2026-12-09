package transformer

import (
	"os"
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

// tinyUnifiedEngine is a small injected unified engine. Without an injected one,
// NewHEARTServiceWithConfig builds the default 100277x768 seed store (estimated
// ~3.7 GB and ~1.1e8 crypto/rand reads when no mined ledger exists), which made
// these tests the main peak-RSS and runtime cost of the package.
func tinyUnifiedEngine() *UnifiedHasherEngine {
	ucfg := &UnifiedConfig{
		VocabSize: 16, EmbedDim: 8, NumHeads: 2, NumLayers: 1, ContextLen: 16,
		Hidden1: 8, Hidden2: 8, OutputSize: 4, FFNHiddenDim: 16, Activation: "hash", Passes: 1,
	}
	return NewUnifiedHasherEngineWithConfig(ucfg, BuildDefaultSeedStore(ucfg), nil, ModeTransformer)
}

// TestHEARTUsesInjectedGorgoniteEngine: a HANDS engine injected through the config is
// the engine HEART reasons with (no second engine is built from a checkpoint).
func TestHEARTUsesInjectedGorgoniteEngine(t *testing.T) {
	gcfg := tinyInjectedGorgonite()
	eng := hands.NewEngine(&gcfg, "")
	cfg := &HEARTConfig{Gorgonite: gcfg, GorgoniteEngine: eng, Engine: tinyUnifiedEngine()}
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
// The unified engine is injected so this runs by default at small size; the
// nil-config default path is covered by TestHEARTDefaultUnifiedEngineBig.
func TestHEARTBuildsWithoutInjectedEngine(t *testing.T) {
	gcfg := tinyInjectedGorgonite()
	svc, err := NewHEARTServiceWithConfig(&HEARTConfig{Gorgonite: gcfg, Engine: tinyUnifiedEngine()})
	if err != nil {
		t.Fatalf("NewHEARTServiceWithConfig without injection: %v", err)
	}
	if svc == nil || svc.engine != nil {
		t.Fatalf("expected a HEART service with no injected or checkpoint engine")
	}
}

// TestHEARTDefaultUnifiedEngineBig: with no injected unified engine, HEART builds the
// default 100277x768 seed store (estimated ~3.7 GB). Gated: run with KNIRV_BIG_TESTS=1.
func TestHEARTDefaultUnifiedEngineBig(t *testing.T) {
	if testing.Short() || os.Getenv("KNIRV_BIG_TESTS") != "1" {
		t.Skip("builds the default unified seed store (estimated ~3.7 GB); set KNIRV_BIG_TESTS=1 to run")
	}
	gcfg := tinyInjectedGorgonite()
	svc, err := NewHEARTServiceWithConfig(&HEARTConfig{Gorgonite: gcfg})
	if err != nil {
		t.Fatalf("NewHEARTServiceWithConfig with default unified engine: %v", err)
	}
	if svc == nil || svc.engine != nil {
		t.Fatalf("expected a HEART service with no injected or checkpoint engine")
	}
}
