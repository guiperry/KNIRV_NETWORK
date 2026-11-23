package inferencer

import (
	"context"
	"testing"
)

// cacheGuardModel is a fake HarnessModel whose Generate answer can be marked degraded.
type cacheGuardModel struct{ degraded bool }

func (m cacheGuardModel) Name() string                        { return "cacheguard" }
func (m cacheGuardModel) Info() ModelInfo                     { return ModelInfo{} }
func (m cacheGuardModel) Ready(ctx context.Context) Readiness { return Readiness{Ready: true} }
func (m cacheGuardModel) Do(ctx context.Context, t Task) (Result, error) {
	return Result{Text: "answer", Model: "cacheguard", Degraded: m.degraded}, nil
}

// generateWithCacheGuard runs one default (no model, no instruction) generation through a
// harness whose only Generate hop is the fake, and returns the service so the test can
// inspect what was cached.
func generateWithCacheGuard(t *testing.T, degraded bool, prompt string) *InferenceService {
	t.Helper()
	h := NewHarness(
		[]HarnessModel{cacheGuardModel{degraded: degraded}},
		WithRoutes(map[Kind][]string{KindGenerate: {"cacheguard"}}),
	)
	s := &InferenceService{isRunning: true, harness: h}
	text, err := s.GenerateTextWithContext(context.Background(), "", prompt, "")
	if err != nil {
		t.Fatalf("GenerateTextWithContext: %v", err)
	}
	if text != "answer" {
		t.Fatalf("answer = %q, want %q", text, "answer")
	}
	return s
}

// A degraded Generate result must be returned to the caller but never cached, so a later
// identical request does not replay it.
func TestGenerateDoesNotCacheDegradedHarnessResult(t *testing.T) {
	s := generateWithCacheGuard(t, true, "guard degraded prompt")
	if n := len(s.responseCache); n != 0 {
		t.Fatalf("degraded result was cached: %d entries", n)
	}
}

// Control: a clean Generate result is cached as before.
func TestGenerateCachesCleanHarnessResult(t *testing.T) {
	s := generateWithCacheGuard(t, false, "guard clean prompt")
	if n := len(s.responseCache); n != 1 {
		t.Fatalf("clean result cache entries = %d, want 1", n)
	}
}
