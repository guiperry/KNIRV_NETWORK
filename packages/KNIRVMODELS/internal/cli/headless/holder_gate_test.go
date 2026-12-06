package headless

import (
	"testing"

	handspkg "knirvmodels/pkg/hands"
	"knirvmodels/pkg/hashing/transformer"
	"knirvmodels/pkg/models"
)

// TestHandsHolderGateHandsDisabledIsNil: with KNIRV_HEART_BACKEND=hands and HANDS
// disabled, the holder is nil and never builds, so HEART's config gets no injected
// engine and HEART builds its own path (the no-alias behaviour).
func TestHandsHolderGateHandsDisabledIsNil(t *testing.T) {
	t.Setenv("KNIRV_HEART_BACKEND", models.HeartBackendHands)
	t.Setenv(models.HandsEnabledEnv, "0")
	builds := 0
	shared := newSharedHandsForDaemon(func() (*handspkg.Engine, error) {
		builds++
		return handspkg.NewEngine(tinyHandsConfig(), ""), nil
	})
	if shared != nil {
		t.Fatal("HANDS disabled: holder must be nil")
	}
	heartCfg := &transformer.HEARTConfig{}
	if err := applyHeartHandsShare(heartCfg, shared); err != nil {
		t.Fatalf("apply with nil holder: %v", err)
	}
	if heartCfg.GorgoniteEngine != nil {
		t.Fatal("HANDS disabled: a HANDS engine was injected into HEART")
	}
	if builds != 0 {
		t.Fatalf("HANDS disabled: shared engine built %d times, want 0", builds)
	}
	// First-caller HEART still builds on its own: the service constructs with no
	// injected engine, exactly as the daemon's HEART factory does without a holder.
	heartOwn := &transformer.HEARTConfig{Gorgonite: *tinyHandsConfig()}
	svc, err := transformer.NewHEARTServiceWithConfig(heartOwn)
	if err != nil || svc == nil {
		t.Fatalf("HEART own build with no holder: svc=%v err=%v", svc, err)
	}
}

// TestHandsHolderGateHandsEnabledIsShared: with backend=hands and HANDS enabled the
// holder exists and builds the engine once for every caller.
func TestHandsHolderGateHandsEnabledIsShared(t *testing.T) {
	t.Setenv("KNIRV_HEART_BACKEND", models.HeartBackendHands)
	t.Setenv(models.HandsEnabledEnv, "1")
	builds := 0
	shared := newSharedHandsForDaemon(func() (*handspkg.Engine, error) {
		builds++
		return handspkg.NewEngine(tinyHandsConfig(), ""), nil
	})
	if shared == nil {
		t.Fatal("backend hands + HANDS enabled: holder must exist")
	}
	first, err := shared.get()
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	second, err := shared.get()
	if err != nil || second != first {
		t.Fatalf("second get: err=%v same=%v", err, second == first)
	}
	if builds != 1 {
		t.Fatalf("engine built %d times, want 1", builds)
	}
}

// TestHandsHolderGateQwenBackendIsNil: the default qwen backend never gets a holder,
// even with HANDS enabled, so HEART is unaffected.
func TestHandsHolderGateQwenBackendIsNil(t *testing.T) {
	t.Setenv("KNIRV_HEART_BACKEND", models.HeartBackendQwen)
	t.Setenv(models.HandsEnabledEnv, "1")
	if shared := newSharedHandsForDaemon(func() (*handspkg.Engine, error) {
		t.Fatal("qwen backend: build must not be called")
		return nil, nil
	}); shared != nil {
		t.Fatal("qwen backend: holder must be nil")
	}
}
