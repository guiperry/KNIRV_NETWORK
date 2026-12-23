package registry

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"mcp_engine/internal/paths"

	"github.com/guiperry/text-embedder/pkg/embed"
)

type serverVector struct {
	Name        string   `json:"name"`
	Description string  `json:"description"`
	Version     string  `json:"version"`
	RegistryURL string  `json:"registry_url"`
	// TextHash is the SHA-256 of the text that was embedded. A vector is reused
	// only while its text is unchanged (E19).
	TextHash string  `json:"text_hash,omitempty"`
	Vector   []int32 `json:"vector"`
}

// embeddingText is the exact text a server is embedded from.
func embeddingText(name, desc string) string {
	return "name: " + name + "\ndescription: " + desc
}

func textHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

type EmbeddingIndex struct {
	mu      sync.RWMutex
	entries []serverVector
	ready   bool
}

type persistedEmbeddings struct {
	Model     string         `json:"model"`
	Dims      int            `json:"dims"`
	UpdatedAt time.Time      `json:"updated_at"`
	Entries   []serverVector `json:"entries"`
}

type SemanticSearchResult struct {
	Name        string  `json:"name"`
	Description string  `json:"description"`
	Version     string  `json:"version"`
	RegistryURL string  `json:"registry_url"`
	Score       float64 `json:"score"`
}

func NewEmbeddingIndex() *EmbeddingIndex {
	return &EmbeddingIndex{}
}

func (idx *EmbeddingIndex) Build(cache []map[string]interface{}) {
	idx.mu.RLock()
	existing := make(map[string]serverVector, len(idx.entries))
	for _, e := range idx.entries {
		existing[e.Name] = e
	}
	idx.mu.RUnlock()

	newAdded := 0
	entries := make([]serverVector, 0, len(cache))
	for _, sv := range cache {
		name, _ := sv["name"].(string)
		desc, _ := sv["description"].(string)
		ver, _ := sv["version"].(string)
		url, _ := sv["registry_url"].(string)
		if name == "" {
			continue
		}
		// E19: key by name and text hash. A changed description is re-embedded
		// even though the name is the same.
		text := embeddingText(name, desc)
		hash := textHash(text)
		if cached, ok := existing[name]; ok && cached.TextHash == hash {
			cached.Version = ver
			cached.RegistryURL = url
			entries = append(entries, cached)
			continue
		}
		entries = append(entries, serverVector{
			Name:        name,
			Description: desc,
			Version:     ver,
			RegistryURL: url,
			TextHash:    hash,
			Vector:      embed.Embed(text),
		})
		newAdded++
	}

	idx.mu.Lock()
	idx.entries = entries
	idx.ready = true
	idx.mu.Unlock()

	log.Printf("[embeddings] index updated: %d total (%d newly embedded)", len(entries), newAdded)

	if newAdded > 0 {
		if err := idx.SaveToDisk(); err != nil {
			log.Printf("[embeddings] failed to persist: %v", err)
		}
	}
}

func (idx *EmbeddingIndex) Len() int {
	idx.mu.RLock()
	defer idx.mu.RUnlock()
	return len(idx.entries)
}

func (idx *EmbeddingIndex) Ready() bool {
	idx.mu.RLock()
	defer idx.mu.RUnlock()
	return idx.ready
}

func (idx *EmbeddingIndex) Search(query string, topK int) []SemanticSearchResult {
	idx.mu.RLock()
	entries := idx.entries
	idx.mu.RUnlock()

	if len(entries) == 0 || topK <= 0 {
		return nil
	}

	qVec := embed.Embed(strings.TrimSpace(query))

	type scored struct {
		entry serverVector
		score float64
	}

	scoredList := make([]scored, len(entries))
	for i, e := range entries {
		scoredList[i] = scored{entry: e, score: embed.CosineSimilarity(qVec, e.Vector)}
	}

	sort.Slice(scoredList, func(i, j int) bool {
		return scoredList[i].score > scoredList[j].score
	})

	if topK > len(scoredList) {
		topK = len(scoredList)
	}

	results := make([]SemanticSearchResult, topK)
	for i := 0; i < topK; i++ {
		results[i] = SemanticSearchResult{
			Name:        scoredList[i].entry.Name,
			Description: scoredList[i].entry.Description,
			Version:     scoredList[i].entry.Version,
			RegistryURL: scoredList[i].entry.RegistryURL,
			Score:       scoredList[i].score,
		}
	}
	return results
}

func (idx *EmbeddingIndex) SaveToDisk() error {
	cachePath, err := paths.GetEmbeddingCachePath()
	if err != nil {
		return err
	}

	idx.mu.RLock()
	data := persistedEmbeddings{
		Model:     embed.ModelID,
		Dims:      embed.Dims,
		UpdatedAt: time.Now(),
		Entries:   idx.entries,
	}
	idx.mu.RUnlock()

	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}

	tmp := cachePath + ".tmp"
	if err := os.WriteFile(tmp, raw, 0644); err != nil {
		return err
	}
	return os.Rename(tmp, cachePath)
}

func (idx *EmbeddingIndex) LoadFromDisk() bool {
	cachePath, err := paths.GetEmbeddingCachePath()
	if err != nil {
		return false
	}

	raw, err := os.ReadFile(cachePath)
	if err != nil {
		return false
	}

	var data persistedEmbeddings
	if err := json.Unmarshal(raw, &data); err != nil {
		return false
	}

	if data.Model != embed.ModelID || data.Dims != embed.Dims {
		log.Printf("[embeddings] model mismatch (%s vs %s), discarding cache", data.Model, embed.ModelID)
		return false
	}

	idx.mu.Lock()
	idx.entries = data.Entries
	idx.ready = len(data.Entries) > 0
	idx.mu.Unlock()

	log.Printf("[embeddings] loaded %d vectors from disk", len(data.Entries))
	return true
}
