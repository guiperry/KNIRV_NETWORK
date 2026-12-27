package registry

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"mcp_engine/internal/paths"
)

type MCPServer struct {
	ID             string            `json:"id"`
	Name           string            `json:"name"`
	Description    string            `json:"description"`
	Type           string            `json:"type"`
	Category       string            `json:"category"`
	Repository     string            `json:"repository"`
	InstallCommand string            `json:"install_command"`
	RunCommand     string            `json:"run_command"`
	Status         string            `json:"status"`
	Version        string            `json:"version"`
	Dependencies   []string          `json:"dependencies"`
	Configuration  map[string]string `json:"configuration"`
	Tags           []string          `json:"tags"`
	Rating         float64           `json:"rating"`
	Downloads      int               `json:"downloads"`
	LastUpdated    time.Time         `json:"last_updated"`
	CreatedAt      time.Time         `json:"created_at"`
	UpdatedAt      time.Time         `json:"updated_at"`
}

type MCPServerFilter struct {
	Category string   `json:"category"`
	Type     string   `json:"type"`
	Status   string   `json:"status"`
	Search   string   `json:"search"`
	Tags     []string `json:"tags"`
}

type persistedRegistry struct {
	Servers   []map[string]interface{} `json:"servers"`
	Cursor    string                   `json:"cursor"`
	UpdatedAt time.Time                `json:"updated_at"`
	Complete  bool                     `json:"complete"`
}

type MCPRegistryService struct {
	servers      map[string]*MCPServer
	mutex        sync.RWMutex
	lastSync     time.Time
	syncInterval time.Duration
	httpClient   *http.Client

	registryCache      []map[string]interface{}
	registryCacheTime  time.Time
	registryCacheMutex sync.RWMutex

	registryFilePath  string
	persistedCursor   string
	persistedComplete bool
	fetchInProgress   bool
	fetchMutex        sync.Mutex

	embeddingIndex *EmbeddingIndex
}

type RegistryStatus struct {
	CuratedCount     int       `json:"curated_count"`
	RegistryCount    int       `json:"registry_count"`
	RegistryComplete bool      `json:"registry_complete"`
	LastUpdated      time.Time `json:"last_updated"`
	EmbeddingIndexed int       `json:"embedding_indexed"`
	FetchInProgress  bool      `json:"fetch_in_progress"`
}

func NewMCPRegistryService() *MCPRegistryService {
	filePath := ""
	cacheDir, err := paths.GetCacheDir()
	if err == nil {
		filePath = filepath.Join(cacheDir, "registry.json")
	}

	s := &MCPRegistryService{
		servers:      make(map[string]*MCPServer),
		syncInterval: 1 * time.Hour,
		httpClient: &http.Client{
			Timeout: 30 * time.Second,
		},
		registryFilePath: filePath,
		embeddingIndex:   NewEmbeddingIndex(),
	}

	if s.embeddingIndex.LoadFromDisk() {
		log.Printf("[registry] embedding index pre-loaded from disk (%d vectors)", s.embeddingIndex.Len())
	}

	if err := s.loadFromDisk(); err != nil {
		log.Printf("[registry] no persisted data to load: %v", err)
	}

	return s
}

func (s *MCPRegistryService) Start(ctx context.Context) error {
	if err := s.SyncWithGitHub(ctx); err != nil {
		log.Printf("[registry] initial sync warning: %v", err)
	}
	go s.EnrichRegistryCache()
	go s.periodicRegistryFetch(ctx)
	s.EnsureEmbeddingIndex()
	return nil
}

// EnsureEmbeddingIndex builds the semantic index when it is missing but the
// registry cache has servers to index (E18). A complete registry never runs a
// batch fetch, so the index build would otherwise never happen.
func (s *MCPRegistryService) EnsureEmbeddingIndex() {
	if s.embeddingIndex == nil || s.embeddingIndex.Ready() {
		return
	}
	s.registryCacheMutex.RLock()
	n := len(s.registryCache)
	s.registryCacheMutex.RUnlock()
	if n == 0 {
		return
	}
	s.buildEmbeddingIndexAsync()
}

func (s *MCPRegistryService) periodicRegistryFetch(ctx context.Context) {
	// First fetch immediately in background
	s.triggerBatchFetch(ctx)

	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.triggerBatchFetch(ctx)
		}
	}
}

func (s *MCPRegistryService) triggerBatchFetch(ctx context.Context) {
	s.fetchMutex.Lock()
	if s.fetchInProgress || s.persistedComplete {
		s.fetchMutex.Unlock()
		return
	}
	s.fetchInProgress = true
	s.fetchMutex.Unlock()

	fetchCtx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()

	servers, nextCursor, complete, err := s.fetchRegistryBatch(fetchCtx)
	if err != nil {
		log.Printf("[registry] batch fetch error: %v", err)
		s.fetchMutex.Lock()
		s.fetchInProgress = false
		s.fetchMutex.Unlock()
		return
	}

	s.registryCacheMutex.Lock()
	existing := s.registryCache
	seen := make(map[string]bool, len(existing))
	for _, sv := range existing {
		if name, ok := sv["name"].(string); ok {
			seen[name] = true
		}
	}
	for _, sv := range servers {
		if name, ok := sv["name"].(string); ok && !seen[name] {
			existing = append(existing, sv)
			seen[name] = true
		}
	}
	s.registryCache = existing
	s.registryCacheTime = time.Now()
	s.registryCacheMutex.Unlock()

	s.persistedCursor = nextCursor
	s.persistedComplete = complete

	if err := s.saveToDisk(); err != nil {
		log.Printf("[registry] failed to persist: %v", err)
	}

	log.Printf("[registry] fetched %d new servers (total: %d, cursor: %q, complete: %v)",
		len(servers), len(existing), nextCursor, complete)

	s.fetchMutex.Lock()
	s.fetchInProgress = false
	s.fetchMutex.Unlock()

	// Trigger enrichment and embedding index build after each batch
	go s.EnrichRegistryCache()
	s.buildEmbeddingIndexAsync()
}

func (s *MCPRegistryService) saveToDisk() error {
	if s.registryFilePath == "" {
		return nil
	}

	s.registryCacheMutex.RLock()
	data := persistedRegistry{
		Servers:   s.registryCache,
		Cursor:    s.persistedCursor,
		UpdatedAt: time.Now(),
		Complete:  s.persistedComplete,
	}
	s.registryCacheMutex.RUnlock()

	raw, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal: %w", err)
	}

	dir := filepath.Dir(s.registryFilePath)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("mkdir: %w", err)
	}

	if err := os.WriteFile(s.registryFilePath, raw, 0644); err != nil {
		return fmt.Errorf("write: %w", err)
	}

	return nil
}

func (s *MCPRegistryService) loadFromDisk() error {
	if s.registryFilePath == "" {
		return fmt.Errorf("no file path configured")
	}

	raw, err := os.ReadFile(s.registryFilePath)
	if err != nil {
		return fmt.Errorf("read: %w", err)
	}

	var data persistedRegistry
	if err := json.Unmarshal(raw, &data); err != nil {
		return fmt.Errorf("unmarshal: %w", err)
	}

	if data.Servers == nil {
		data.Servers = []map[string]interface{}{}
	}

	s.registryCacheMutex.Lock()
	s.registryCache = data.Servers
	s.registryCacheTime = data.UpdatedAt
	s.registryCacheMutex.Unlock()

	s.persistedCursor = data.Cursor
	s.persistedComplete = data.Complete
	s.loadSeededServers(data.Servers)

	log.Printf("[registry] loaded %d servers from disk (cursor: %q, complete: %v)",
		len(data.Servers), data.Cursor, data.Complete)

	return nil
}

// loadSeededServers copies persisted entries flagged "seed": true into the
// servers map, which search, detail and install read. Only the GitHub README
// sync fills that map otherwise, so a seeded server would stay invisible.
// Unflagged cache entries are not copied, so the upstream cache does not
// flood the map.
func (s *MCPRegistryService) loadSeededServers(entries []map[string]interface{}) {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	for _, e := range entries {
		if seed, _ := e["seed"].(bool); !seed {
			continue
		}
		raw, err := json.Marshal(e)
		if err != nil {
			continue
		}
		var sv MCPServer
		if err := json.Unmarshal(raw, &sv); err != nil || sv.ID == "" {
			continue
		}
		if sv.Status == "" {
			sv.Status = "available"
		}
		now := time.Now()
		if sv.CreatedAt.IsZero() {
			sv.CreatedAt = now
		}
		if sv.UpdatedAt.IsZero() {
			sv.UpdatedAt = now
		}
		s.servers[sv.ID] = &sv
	}
}

func (s *MCPRegistryService) SyncWithGitHub(ctx context.Context) error {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	readme, err := s.fetchGitHubReadme(ctx)
	if err != nil {
		return fmt.Errorf("failed to fetch README: %w", err)
	}

	servers, err := s.parseServersFromReadme(readme)
	if err != nil {
		return fmt.Errorf("failed to parse servers: %w", err)
	}

	for _, server := range servers {
		if existing, exists := s.servers[server.ID]; exists {
			server.Status = existing.Status
			server.CreatedAt = existing.CreatedAt
		} else {
			server.Status = "available"
			server.CreatedAt = time.Now()
		}
		server.UpdatedAt = time.Now()
		s.servers[server.ID] = server
	}

	s.lastSync = time.Now()
	return nil
}

func (s *MCPRegistryService) fetchGitHubReadme(ctx context.Context) (string, error) {
	url := "https://raw.githubusercontent.com/modelcontextprotocol/servers/main/README.md"
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return "", err
	}
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GitHub API returned status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	return string(body), nil
}

func (s *MCPRegistryService) parseServersFromReadme(readme string) ([]*MCPServer, error) {
	var servers []*MCPServer
	servers = append(servers, s.parseReferenceServers(readme)...)
	servers = append(servers, s.parseThirdPartyServers(readme)...)
	return servers, nil
}

func (s *MCPRegistryService) parseReferenceServers(readme string) []*MCPServer {
	var servers []*MCPServer
	refSection := s.extractSection(readme, "Reference Servers", "### Archived")
	if refSection == "" {
		refSection = s.extractSection(readme, "Reference Servers", "## ")
	}
	if refSection == "" {
		return servers
	}

	serverRegex := regexp.MustCompile(`\*\*\[([^\]]+)\]\([^)]+\)\*\* - (.+)`)
	matches := serverRegex.FindAllStringSubmatch(refSection, -1)
	for _, match := range matches {
		if len(match) >= 3 {
			name := match[1]
			description := match[2]
			server := &MCPServer{
				ID:          s.generateServerID(name),
				Name:        name,
				Description: description,
				Type:        s.detectServerType(name, description),
				Category:    s.categorizeServer(name, description),
				Repository:  "https://github.com/modelcontextprotocol/servers",
				Tags:        s.extractTags(description),
				Rating:      4.5,
				Downloads:   1000,
				LastUpdated: time.Now(),
			}
			s.setServerCommands(server)
			servers = append(servers, server)
		}
	}
	return servers
}

func (s *MCPRegistryService) parseThirdPartyServers(readme string) []*MCPServer {
	var servers []*MCPServer
	thirdPartySection := s.extractSection(readme, "Third-Party Servers", "Frameworks")
	if thirdPartySection == "" {
		thirdPartySection = s.extractSection(readme, "Third-Party Servers", "## ")
	}
	if thirdPartySection == "" {
		return servers
	}

	serverRegex := regexp.MustCompile(`\*\*\[([^\]]+)\]\(([^)]+)\)\*\* - (.+)`)
	matches := serverRegex.FindAllStringSubmatch(thirdPartySection, -1)
	for _, match := range matches {
		if len(match) >= 4 {
			name := match[1]
			repository := match[2]
			description := match[3]
			server := &MCPServer{
				ID:          s.generateServerID(name),
				Name:        name,
				Description: description,
				Type:        s.detectServerType(name, description),
				Category:    s.categorizeServer(name, description),
				Repository:  repository,
				Tags:        s.extractTags(description),
				Rating:      4.0,
				Downloads:   500,
				LastUpdated: time.Now(),
			}
			s.setThirdPartyCommands(server)
			servers = append(servers, server)
		}
	}
	return servers
}

func (s *MCPRegistryService) extractSection(readme, startHeader, endHeader string) string {
	lower := strings.ToLower(readme)
	startIdx := strings.Index(lower, strings.ToLower(startHeader))
	if startIdx == -1 {
		return ""
	}
	endIdx := strings.Index(lower[startIdx:], strings.ToLower(endHeader))
	if endIdx == -1 {
		return readme[startIdx:]
	}
	return readme[startIdx : startIdx+endIdx]
}

func (s *MCPRegistryService) generateServerID(name string) string {
	id := strings.ToLower(strings.ReplaceAll(name, " ", "-"))
	id = regexp.MustCompile(`[^a-z0-9-]`).ReplaceAllString(id, "")
	return id
}

func (s *MCPRegistryService) detectServerType(name, description string) string {
	lowerDesc := strings.ToLower(description)
	lowerName := strings.ToLower(name)
	if strings.Contains(lowerDesc, "python") || strings.Contains(lowerName, "python") {
		return "python"
	}
	if strings.Contains(lowerDesc, "typescript") || strings.Contains(lowerName, "typescript") {
		return "typescript"
	}
	return "typescript"
}

func (s *MCPRegistryService) categorizeServer(name, description string) string {
	lowerDesc := strings.ToLower(description)
	lowerName := strings.ToLower(name)
	categories := map[string][]string{
		"web":      {"web", "browser", "fetch", "http", "api"},
		"file":     {"file", "filesystem", "git", "directory"},
		"data":     {"database", "sql", "postgres", "redis", "data"},
		"ai":       {"vision", "image", "nlp", "openai", "anthropic"},
		"system":   {"system", "terminal", "command", "process"},
		"security": {"security", "auth", "token", "encryption"},
		"cloud":    {"aws", "azure", "gcp", "cloud", "s3"},
		"social":   {"slack", "discord", "twitter", "social"},
	}
	for category, keywords := range categories {
		for _, keyword := range keywords {
			if strings.Contains(lowerDesc, keyword) || strings.Contains(lowerName, keyword) {
				return category
			}
		}
	}
	return "general"
}

func (s *MCPRegistryService) extractTags(description string) []string {
	var tags []string
	tagPatterns := []string{
		"web", "api", "database", "file", "git", "vision", "ai", "security",
		"cloud", "social", "automation", "monitoring", "analytics",
	}
	lowerDesc := strings.ToLower(description)
	for _, pattern := range tagPatterns {
		if strings.Contains(lowerDesc, pattern) {
			tags = append(tags, pattern)
		}
	}
	return tags
}

func (s *MCPRegistryService) setServerCommands(server *MCPServer) {
	serverPath := strings.ToLower(strings.ReplaceAll(server.Name, " ", ""))
	if server.Type == "python" {
		server.InstallCommand = fmt.Sprintf("uvx mcp-server-%s", serverPath)
		server.RunCommand = fmt.Sprintf("uvx mcp-server-%s", serverPath)
	} else {
		server.InstallCommand = fmt.Sprintf("npx -y @modelcontextprotocol/server-%s", serverPath)
		server.RunCommand = fmt.Sprintf("npx @modelcontextprotocol/server-%s", serverPath)
	}
}

func (s *MCPRegistryService) setThirdPartyCommands(server *MCPServer) {
	if strings.Contains(server.Repository, "github.com") {
		parts := strings.Split(server.Repository, "/")
		if len(parts) >= 2 {
			packageName := parts[len(parts)-1]
			if server.Type == "python" {
				server.InstallCommand = fmt.Sprintf("uvx %s", packageName)
				server.RunCommand = fmt.Sprintf("uvx %s", packageName)
			} else {
				server.InstallCommand = fmt.Sprintf("npx -y %s", packageName)
				server.RunCommand = fmt.Sprintf("npx %s", packageName)
			}
		}
	}
}

func (s *MCPRegistryService) GetServers(filter MCPServerFilter) []*MCPServer {
	s.mutex.RLock()
	defer s.mutex.RUnlock()

	var result []*MCPServer
	for _, server := range s.servers {
		if s.matchesFilter(server, filter) {
			result = append(result, server)
		}
	}
	return result
}

func (s *MCPRegistryService) GetServerByID(id string) (*MCPServer, error) {
	s.mutex.RLock()
	defer s.mutex.RUnlock()

	server, exists := s.servers[id]
	if !exists {
		return nil, fmt.Errorf("server not found: %s", id)
	}
	return server, nil
}

func (s *MCPRegistryService) UpdateServerStatus(id, status string) {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	if server, exists := s.servers[id]; exists {
		server.Status = status
		server.UpdatedAt = time.Now()
	}
}

func (s *MCPRegistryService) GetLastSync() time.Time {
	s.mutex.RLock()
	defer s.mutex.RUnlock()
	return s.lastSync
}

func (s *MCPRegistryService) matchesFilter(server *MCPServer, filter MCPServerFilter) bool {
	if filter.Category != "" && server.Category != filter.Category {
		return false
	}
	if filter.Type != "" && server.Type != filter.Type {
		return false
	}
	if filter.Status != "" && server.Status != filter.Status {
		return false
	}
	if filter.Search != "" {
		searchLower := strings.ToLower(filter.Search)
		if !strings.Contains(strings.ToLower(server.Name), searchLower) &&
			!strings.Contains(strings.ToLower(server.Description), searchLower) {
			return false
		}
	}
	if len(filter.Tags) > 0 {
		hasTag := false
		for _, filterTag := range filter.Tags {
			for _, serverTag := range server.Tags {
				if strings.EqualFold(filterTag, serverTag) {
					hasTag = true
					break
				}
			}
			if hasTag {
				break
			}
		}
		if !hasTag {
			return false
		}
	}
	return true
}

func (s *MCPRegistryService) SearchRegistryCache(query string) []map[string]interface{} {
	s.registryCacheMutex.RLock()
	defer s.registryCacheMutex.RUnlock()

	lower := strings.ToLower(query)
	var results []map[string]interface{}

	for _, sv := range s.registryCache {
		name, _ := sv["name"].(string)
		desc, _ := sv["description"].(string)
		if strings.Contains(strings.ToLower(name), lower) ||
			strings.Contains(strings.ToLower(desc), lower) {
			results = append(results, sv)
		}
	}
	return results
}

func (s *MCPRegistryService) GenerateServerID(name string) string {
	return s.generateServerID(name)
}

func (s *MCPRegistryService) GetRegistryStatus() RegistryStatus {
	s.mutex.RLock()
	curatedCount := len(s.servers)
	s.mutex.RUnlock()

	s.registryCacheMutex.RLock()
	registryCount := len(s.registryCache)
	lastUpdated := s.registryCacheTime
	s.registryCacheMutex.RUnlock()

	s.fetchMutex.Lock()
	inProgress := s.fetchInProgress
	complete := s.persistedComplete
	s.fetchMutex.Unlock()

	var indexed int
	if s.embeddingIndex != nil {
		indexed = s.embeddingIndex.Len()
	}

	return RegistryStatus{
		CuratedCount:     curatedCount,
		RegistryCount:    registryCount,
		RegistryComplete: complete,
		LastUpdated:      lastUpdated,
		FetchInProgress:  inProgress,
		EmbeddingIndexed: indexed,
	}
}

func (s *MCPRegistryService) GetEmbeddingIndex() *EmbeddingIndex {
	return s.embeddingIndex
}

func (s *MCPRegistryService) buildEmbeddingIndexAsync() {
	if s.embeddingIndex == nil {
		return
	}

	go func() {
		s.registryCacheMutex.RLock()
		cache := make([]map[string]interface{}, len(s.registryCache))
		copy(cache, s.registryCache)
		s.registryCacheMutex.RUnlock()

		s.embeddingIndex.Build(cache)
	}()
}

func (s *MCPRegistryService) EnrichRegistryCache() {
	s.mutex.RLock()
	curated := make(map[string]*MCPServer, len(s.servers))
	for _, v := range s.servers {
		curated[strings.ToLower(v.Name)] = v
	}
	s.mutex.RUnlock()

	s.registryCacheMutex.Lock()
	for i, entry := range s.registryCache {
		name, _ := entry["name"].(string)
		if name == "" {
			continue
		}
		sv, ok := curated[strings.ToLower(name)]
		if !ok {
			continue
		}
		if sv.Category != "" {
			s.registryCache[i]["category"] = sv.Category
		}
		if sv.Type != "" {
			s.registryCache[i]["type"] = sv.Type
		}
		if sv.InstallCommand != "" {
			s.registryCache[i]["install_command"] = sv.InstallCommand
		}
		if sv.RunCommand != "" {
			s.registryCache[i]["run_command"] = sv.RunCommand
		}
		if len(sv.Tags) > 0 {
			s.registryCache[i]["tags"] = sv.Tags
		}
		if sv.Repository != "" {
			s.registryCache[i]["repository"] = sv.Repository
		}
	}
	s.registryCacheMutex.Unlock()

	log.Printf("[registry] enrichment pass complete")
}

func (s *MCPRegistryService) GetRegistryServers(ctx context.Context) ([]map[string]interface{}, error) {
	s.registryCacheMutex.RLock()
	cached := s.registryCache
	s.registryCacheMutex.RUnlock()

	if cached == nil {
		return []map[string]interface{}{}, nil
	}
	return cached, nil
}

func (s *MCPRegistryService) fetchRegistryBatch(ctx context.Context) ([]map[string]interface{}, string, bool, error) {
	log.Printf("[registry] starting batch fetch from cursor %q", s.persistedCursor)
	client := &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{
			DisableKeepAlives: true,
		},
	}

	limit := "100"
	maxPages := 10
	var batch []map[string]interface{}
	cursor := s.persistedCursor
	page := 0

	for page < maxPages {
		select {
		case <-ctx.Done():
			return batch, cursor, false, ctx.Err()
		default:
		}

		page++
		apiURL := fmt.Sprintf("%s/servers?limit=%s&version=latest", mcpRegistryBase, limit)
		if cursor != "" {
			apiURL += "&cursor=" + url.QueryEscape(cursor)
		}

		log.Printf("[registry] page %d: %s", page, apiURL)
		req, err := http.NewRequestWithContext(ctx, "GET", apiURL, nil)
		if err != nil {
			return batch, cursor, false, fmt.Errorf("create request: %w", err)
		}

		resp, err := client.Do(req)
		if err != nil {
			return batch, cursor, false, fmt.Errorf("fetch page: %w", err)
		}

		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			return batch, cursor, false, fmt.Errorf("read response: %w", err)
		}

		if resp.StatusCode != http.StatusOK {
			return batch, cursor, false, fmt.Errorf("status %d", resp.StatusCode)
		}

		var regResp struct {
			Servers  []RegistryServerEntry `json:"servers"`
			Metadata struct {
				Count      int    `json:"count"`
				NextCursor string `json:"nextCursor"`
			} `json:"metadata"`
		}
		if err := json.Unmarshal(body, &regResp); err != nil {
			return batch, cursor, false, fmt.Errorf("parse: %w", err)
		}

		for _, entry := range regResp.Servers {
			server := map[string]interface{}{
				"name":         entry.Server.Name,
				"description":  entry.Server.Description,
				"version":      entry.Server.Version,
				"status":       "available",
				"registry_url": fmt.Sprintf("https://registry.modelcontextprotocol.io/servers/%s/versions/%s", entry.Server.Name, entry.Server.Version),
			}
			if entry.Meta != nil {
				server["meta"] = entry.Meta
			}
			batch = append(batch, server)
		}

		if regResp.Metadata.NextCursor == "" {
			return batch, "", true, nil
		}
		cursor = regResp.Metadata.NextCursor
	}

	return batch, cursor, false, nil
}

func (s *MCPRegistryService) ClearDemoData() error {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	s.servers = make(map[string]*MCPServer)
	s.lastSync = time.Time{}
	return nil
}
