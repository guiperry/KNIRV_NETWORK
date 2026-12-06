package headless

import (
	"errors"
	"testing"

	handspkg "knirvmodels/pkg/hands"
	"knirvmodels/pkg/hashing/transformer"
)

// TestHeartSharesHandsEngineWhenAliasSet: with the alias, HEART's config and HANDS
// resolve to the same *hands.Engine pointer, and the engine is built only once.
func TestHeartSharesHandsEngineWhenAliasSet(t *testing.T) {
	builds := 0
	shared := newHandsShared(func() (*handspkg.Engine, error) {
		builds++
		return handspkg.NewEngine(tinyHandsConfig(), ""), nil
	})
	handsEng, err := shared.get()
	if err != nil {
		t.Fatalf("HANDS get: %v", err)
	}
	heartCfg := &transformer.HEARTConfig{}
	if err := applyHeartHandsShare(heartCfg, shared); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if heartCfg.GorgoniteEngine == nil || heartCfg.GorgoniteEngine != handsEng {
		t.Fatalf("HEART engine %p is not the HANDS engine %p", heartCfg.GorgoniteEngine, handsEng)
	}
	again, err := shared.get()
	if err != nil || again != handsEng {
		t.Fatalf("second get: err=%v same=%v", err, again == handsEng)
	}
	if builds != 1 {
		t.Fatalf("engine built %d times, want 1", builds)
	}
}

// TestHeartBuildsWhenAliasUnset: with no holder (alias unset), HEART's config is
// untouched and no HANDS engine is injected, so HEART keeps its own path.
func TestHeartBuildsWhenAliasUnset(t *testing.T) {
	heartCfg := &transformer.HEARTConfig{}
	if err := applyHeartHandsShare(heartCfg, nil); err != nil {
		t.Fatalf("apply with nil holder: %v", err)
	}
	if heartCfg.GorgoniteEngine != nil {
		t.Fatalf("alias unset: a HANDS engine was injected into HEART")
	}
}

// TestSharedHandsEngineRetriesAfterFailure: a failed build is not cached, so a later
// caller (HEART or HANDS) gets a fresh attempt.
func TestSharedHandsEngineRetriesAfterFailure(t *testing.T) {
	calls := 0
	shared := newHandsShared(func() (*handspkg.Engine, error) {
		calls++
		if calls == 1 {
			return nil, errors.New("checkpoint corrupt")
		}
		return handspkg.NewEngine(tinyHandsConfig(), ""), nil
	})
	if _, err := shared.get(); err == nil {
		t.Fatal("first get: want the build error")
	}
	eng, err := shared.get()
	if err != nil || eng == nil {
		t.Fatalf("retry get: err=%v eng=%v", err, eng)
	}
	if calls != 2 {
		t.Fatalf("build calls = %d, want 2", calls)
	}
}

// TestHeartKeepsOwnPathWhenSharedBuildFails: when the shared HANDS engine cannot
// be built, applyHeartHandsShare reports the error and leaves HEART's config
// without an injected engine, so the daemon's HEART factory logs and keeps its
// own path (models.go).
func TestHeartKeepsOwnPathWhenSharedBuildFails(t *testing.T) {
	shared := newHandsShared(func() (*handspkg.Engine, error) {
		return nil, errors.New("checkpoint corrupt")
	})
	heartCfg := &transformer.HEARTConfig{}
	if err := applyHeartHandsShare(heartCfg, shared); err == nil {
		t.Fatal("want the shared build error")
	}
	if heartCfg.GorgoniteEngine != nil {
		t.Fatal("failed shared build must not inject an engine into HEART")
	}
}
