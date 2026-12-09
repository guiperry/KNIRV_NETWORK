package decision

import (
	"bytes"
	"context"
	"testing"
)

// TestMergedCacheHitEqualsFreshMerge pins the PREP U1 acceptance line: a
// merged-cache hit equals a fresh merge. The service's first request under an
// adapter hash merges the adapter into the live runner. The second request with
// the same hash is served from that merged cache without a reload. A standalone
// runner loaded with the same adapter merges it from scratch. The cache-hit
// output must be byte-identical to the fresh merge, and both must differ from the
// base model, so the equality cannot pass trivially.
func TestMergedCacheHitEqualsFreshMerge(t *testing.T) {
	const v = "v1-cac4e5f0"
	ctx := context.Background()
	dir := publish(t, v)
	svc := NewService(dir)
	defer svc.Close(ctx)

	tokens := []uint32{3, 1, 4, 1, 5, 9, 2, 6}
	ad := testAdapter(t, goldenBaseSHA(t), 1.0,
		"self_attn.q_proj", "self_attn.k_proj", "self_attn.v_proj", "self_attn.o_proj")
	if err := svc.SetAdapter(ad); err != nil {
		t.Fatal(err)
	}

	// 1) Service merge: the first request under this adapter hash loads and merges.
	merged, err := svc.Reason(ctx, tokens)
	if err != nil {
		t.Fatalf("service merge: %v", err)
	}
	svc.mu.Lock()
	loadsAfterMerge := svc.loads
	svc.mu.Unlock()

	// 2) Cache hit: same adapter hash. It must not reload the model.
	cached, err := svc.Reason(ctx, tokens)
	if err != nil {
		t.Fatalf("cache hit: %v", err)
	}
	svc.mu.Lock()
	loadsAfterHit := svc.loads
	svc.mu.Unlock()
	if loadsAfterHit != loadsAfterMerge {
		t.Fatalf("cache hit reloaded the model: loads %d -> %d", loadsAfterMerge, loadsAfterHit)
	}

	// 3) Fresh merge: a standalone runner merges the same adapter from scratch.
	fresh, err := NewRunner(ctx, dir)
	if err != nil {
		t.Fatalf("fresh runner: %v", err)
	}
	defer fresh.Close(ctx)
	if _, err := fresh.LoadCtx(ctx, "head_config.json", "model-"+v+".safetensors", ad); err != nil {
		t.Fatalf("fresh merge load: %v", err)
	}
	freshOut, err := fresh.ReasonCtx(ctx, tokens)
	if err != nil {
		t.Fatalf("fresh merge reason: %v", err)
	}

	// 4) Base model with no adapter, to prove the merge changes the output.
	plain, err := NewRunner(ctx, dir)
	if err != nil {
		t.Fatalf("plain runner: %v", err)
	}
	defer plain.Close(ctx)
	if _, err := plain.LoadCtx(ctx, "head_config.json", "model-"+v+".safetensors"); err != nil {
		t.Fatalf("plain load: %v", err)
	}
	baseOut, err := plain.ReasonCtx(ctx, tokens)
	if err != nil {
		t.Fatalf("plain reason: %v", err)
	}

	if !bytes.Equal(cached, freshOut) {
		t.Fatalf("merged-cache hit != fresh merge\ncached: %s\nfresh:  %s", cached, freshOut)
	}
	if !bytes.Equal(merged, cached) {
		t.Fatalf("cache hit differs from the service's own first merge\nmerged: %s\ncached: %s", merged, cached)
	}
	if bytes.Equal(baseOut, freshOut) {
		t.Fatal("the adapter did not change the output; the equality above proves nothing")
	}
}
