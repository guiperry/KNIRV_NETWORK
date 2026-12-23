package inference

import (
	"context"
	"os"
	"testing"
	"time"
)

func tempCache(ttl time.Duration) (*PlanCache, string) {
	tmpDir, _ := os.MkdirTemp("", "cache-test")
	cache := &PlanCache{
		cacheDir: tmpDir,
		ttl:      ttl,
	}
	return cache, tmpDir
}

func tempCacheDefault() (*PlanCache, string) {
	return tempCache(24 * time.Hour)
}

func TestPlanCache(t *testing.T) {
	cache, tmpDir := tempCacheDefault()
	defer os.RemoveAll(tmpDir)
	ctx := context.Background()

	plan := &InstallationPlan{
		RepoURL:    "https://github.com/test/test",
		ServerName: "test",
	}

	err := cache.Set(ctx, plan.RepoURL, plan)
	if err != nil {
		t.Fatalf("Set failed: %v", err)
	}

	cached, err := cache.Get(ctx, plan.RepoURL)
	if err != nil {
		t.Fatalf("Get failed: %v", err)
	}
	if cached.ServerName != "test" {
		t.Errorf("expected test, got %s", cached.ServerName)
	}
}

func TestPlanCache_Miss(t *testing.T) {
	cache, tmpDir := tempCacheDefault()
	defer os.RemoveAll(tmpDir)
	_, err := cache.Get(context.Background(), "https://github.com/nonexistent/repo")
	if err == nil {
		t.Fatal("expected error for cache miss")
	}
}

func TestPlanCache_Invalidate(t *testing.T) {
	cache, tmpDir := tempCacheDefault()
	defer os.RemoveAll(tmpDir)

	plan := &InstallationPlan{RepoURL: "https://github.com/test/test", ServerName: "test"}
	cache.Set(context.Background(), plan.RepoURL, plan)

	cache.Invalidate(plan.RepoURL)

	_, err := cache.Get(context.Background(), plan.RepoURL)
	if err == nil {
		t.Fatal("expected error after invalidation")
	}
}

func TestPlanCache_Clear(t *testing.T) {
	cache, tmpDir := tempCacheDefault()
	defer os.RemoveAll(tmpDir)

	cache.Set(context.Background(), "https://github.com/a/a", &InstallationPlan{RepoURL: "https://github.com/a/a", ServerName: "a"})
	cache.Set(context.Background(), "https://github.com/b/b", &InstallationPlan{RepoURL: "https://github.com/b/b", ServerName: "b"})

	cache.Clear()

	files, _ := os.ReadDir(tmpDir)
	if len(files) > 0 {
		t.Errorf("expected empty cache dir, got %d files", len(files))
	}
}

func TestPlanCache_TTL(t *testing.T) {
	cache, tmpDir := tempCache(1)
	defer os.RemoveAll(tmpDir)

	plan := &InstallationPlan{RepoURL: "https://github.com/test/test", ServerName: "test"}
	cache.Set(context.Background(), plan.RepoURL, plan)

	_, err := cache.Get(context.Background(), plan.RepoURL)
	if err == nil {
		t.Error("expected expiration error after TTL passed")
	}
}
