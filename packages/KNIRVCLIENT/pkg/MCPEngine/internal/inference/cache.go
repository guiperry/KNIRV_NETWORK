package inference

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"mcp_engine/internal/paths"
)

type cacheEntry struct {
	Plan      *InstallationPlan `json:"plan"`
	CachedAt  time.Time         `json:"cached_at"`
}

type PlanCache struct {
	cacheDir string
	mu       sync.RWMutex
	ttl      time.Duration
}

func NewPlanCache() *PlanCache {
	cacheDir, err := paths.GetPlanCacheDir()
	if err != nil {
		cacheDir = filepath.Join(".", ".plan-cache")
	}
	os.MkdirAll(cacheDir, 0755)

	return &PlanCache{
		cacheDir: cacheDir,
		ttl:      24 * time.Hour,
	}
}

func (c *PlanCache) Get(ctx context.Context, repoURL string) (*InstallationPlan, error) {
	slug := RepoSlugFromURL(repoURL)
	cachePath := filepath.Join(c.cacheDir, slug+".json")

	c.mu.RLock()
	defer c.mu.RUnlock()

	data, err := os.ReadFile(cachePath)
	if err != nil {
		return nil, fmt.Errorf("cache miss: %w", err)
	}

	var entry cacheEntry
	if err := json.Unmarshal(data, &entry); err != nil {
		return nil, fmt.Errorf("cache corrupt: %w", err)
	}

	if time.Since(entry.CachedAt) > c.ttl {
		os.Remove(cachePath)
		return nil, fmt.Errorf("cache expired")
	}

	return entry.Plan, nil
}

func (c *PlanCache) Set(ctx context.Context, repoURL string, plan *InstallationPlan) error {
	slug := RepoSlugFromURL(repoURL)
	cachePath := filepath.Join(c.cacheDir, slug+".json")

	c.mu.Lock()
	defer c.mu.Unlock()

	entry := cacheEntry{
		Plan:     plan,
		CachedAt: time.Now(),
	}

	data, err := json.MarshalIndent(entry, "", "  ")
	if err != nil {
		return err
	}

	tmpPath := cachePath + ".tmp"
	if err := os.WriteFile(tmpPath, data, 0644); err != nil {
		return err
	}

	return os.Rename(tmpPath, cachePath)
}

func (c *PlanCache) Invalidate(repoURL string) error {
	slug := RepoSlugFromURL(repoURL)
	cachePath := filepath.Join(c.cacheDir, slug+".json")
	return os.Remove(cachePath)
}

func (c *PlanCache) Clear() error {
	c.mu.Lock()
	defer c.mu.Unlock()

	entries, err := os.ReadDir(c.cacheDir)
	if err != nil {
		return err
	}

	for _, entry := range entries {
		if !entry.IsDir() && filepath.Ext(entry.Name()) == ".json" {
			os.Remove(filepath.Join(c.cacheDir, entry.Name()))
		}
	}

	return nil
}
