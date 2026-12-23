package mcpserver

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"strings"

	"mcp_engine/internal/registry"
)

type Server struct {
	registry *registry.MCPRegistryService
}

func NewServer(reg *registry.MCPRegistryService) *Server {
	return &Server{registry: reg}
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string      `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  interface{} `json:"result,omitempty"`
	Error   *rpcError   `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type tool struct {
	Name        string      `json:"name"`
	Description string      `json:"description"`
	InputSchema inputSchema `json:"inputSchema"`
}

type inputSchema struct {
	Type       string                    `json:"type"`
	Properties map[string]propertySchema `json:"properties"`
	Required   []string                  `json:"required,omitempty"`
}

type propertySchema struct {
	Type        string `json:"type"`
	Description string `json:"description"`
}

var tools = []tool{
	{
		Name:        "list_servers",
		Description: "List all available MCP servers from the registry",
		InputSchema: inputSchema{
			Type:       "object",
			Properties: map[string]propertySchema{},
		},
	},
	{
		Name:        "get_server",
		Description: "Get details of a specific MCP server by ID",
		InputSchema: inputSchema{
			Type: "object",
			Properties: map[string]propertySchema{
				"server_id": {Type: "string", Description: "Server ID to look up"},
			},
			Required: []string{"server_id"},
		},
	},
	{
		Name:        "search_servers",
		Description: "Search MCP servers by keyword (searches both curated and full registry)",
		InputSchema: inputSchema{
			Type: "object",
			Properties: map[string]propertySchema{
				"query": {Type: "string", Description: "Search keyword"},
			},
			Required: []string{"query"},
		},
	},
	{
		Name:        "get_registry_status",
		Description: "Returns counts of available MCP servers, registry fetch progress, and semantic index coverage. Call this before searching to understand what data is available.",
		InputSchema: inputSchema{
			Type:       "object",
			Properties: map[string]propertySchema{},
		},
	},
	{
		Name:        "list_registry_servers",
		Description: "List servers from the full MCP registry (3000+ entries). Supports pagination via offset and limit. Use get_registry_status first to check total count.",
		InputSchema: inputSchema{
			Type: "object",
			Properties: map[string]propertySchema{
				"offset": {Type: "number", Description: "Start index (0-based). Default 0."},
				"limit":  {Type: "number", Description: "Number of results to return. Default 20, max 100."},
			},
		},
	},
	{
		Name:        "semantic_search_servers",
		Description: "Find MCP servers using natural language. Describe what you need (e.g. 'interact with GitHub repositories', 'manage Kubernetes clusters', 'read and write files'). Returns the top matches ranked by semantic similarity across 3000+ servers. Use this instead of search_servers when keyword search is insufficient.",
		InputSchema: inputSchema{
			Type: "object",
			Properties: map[string]propertySchema{
				"query": {Type: "string", Description: "Natural language description of the capability you need."},
				"limit": {Type: "number", Description: "Maximum results to return. Default 10, max 25."},
			},
			Required: []string{"query"},
		},
	},
}

func (s *Server) Run() {
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 0, 1024*1024), 1024*1024)

	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			continue
		}

		var req rpcRequest
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			continue
		}

		resp := s.handleRequest(req)
		if resp == nil {
			continue
		}

		data, _ := json.Marshal(resp)
		fmt.Println(string(data))
	}

	if err := scanner.Err(); err != nil {
		log.Fatalf("MCP server stdin error: %v", err)
	}
}

func (s *Server) handleRequest(req rpcRequest) *rpcResponse {
	switch req.Method {
	case "initialize":
		st := s.registry.GetRegistryStatus()
		statusLine := fmt.Sprintf(
			"%d curated + %d registry servers available",
			st.CuratedCount, st.RegistryCount,
		)
		if st.EmbeddingIndexed > 0 {
			statusLine += fmt.Sprintf(
				" (%d semantically indexed — use semantic_search_servers for natural language queries)",
				st.EmbeddingIndexed,
			)
		} else {
			statusLine += " (use search_servers to find servers; semantic index is building)"
		}
		if st.FetchInProgress {
			statusLine += " [fetch in progress]"
		}

		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]interface{}{
				"protocolVersion": "2024-11-05",
				"capabilities": map[string]interface{}{
					"tools":     map[string]interface{}{},
					"resources": map[string]interface{}{},
				},
				"serverInfo": map[string]string{
					"name":    "mcp-engine",
					"version": "0.2.0",
					"status":  statusLine,
				},
			},
		}

	case "tools/list":
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]interface{}{
				"tools": tools,
			},
		}

	case "tools/call":
		return s.handleToolCall(req)

	case "resources/list":
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]interface{}{
				"resources": []map[string]interface{}{
					{
						"uri":         "mcp://registry/curated",
						"name":        "Curated MCP Servers",
						"description": "Curated list of MCP servers parsed from the official GitHub README with full metadata.",
						"mimeType":    "application/json",
					},
					{
						"uri":         "mcp://registry/status",
						"name":        "Registry Status",
						"description": "Current sync status: server counts, fetch progress, and embedding index coverage.",
						"mimeType":    "application/json",
					},
				},
			},
		}

	case "resources/read":
		var params struct {
			URI string `json:"uri"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return errorResponse(req.ID, -32602, "invalid params")
		}

		switch params.URI {
		case "mcp://registry/curated":
			servers := s.registry.GetServers(registry.MCPServerFilter{})
			data, _ := json.MarshalIndent(servers, "", "  ")
			return &rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result: map[string]interface{}{
					"contents": []map[string]interface{}{{
						"uri":      params.URI,
						"mimeType": "application/json",
						"text":     string(data),
					}},
				},
			}

		case "mcp://registry/status":
			st := s.registry.GetRegistryStatus()
			data, _ := json.MarshalIndent(st, "", "  ")
			return &rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result: map[string]interface{}{
					"contents": []map[string]interface{}{{
						"uri":      params.URI,
						"mimeType": "application/json",
						"text":     string(data),
					}},
				},
			}

		default:
			return errorResponse(req.ID, -32002, "resource not found: "+params.URI)
		}

	case "notifications/initialized":
		return nil
	}

	return &rpcResponse{
		JSONRPC: "2.0",
		ID:      req.ID,
		Error: &rpcError{
			Code:    -32601,
			Message: fmt.Sprintf("Method not found: %s", req.Method),
		},
	}
}

func (s *Server) handleToolCall(req rpcRequest) *rpcResponse {
	var params struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(req.Params, &params); err != nil {
		return errorResponse(req.ID, -32602, "Invalid params")
	}

	switch params.Name {
	case "list_servers":
		servers := s.registry.GetServers(registry.MCPServerFilter{})
		var result []serverEntry
		for _, sv := range servers {
			result = append(result, serverEntry{
				ID:          sv.ID,
				Name:        sv.Name,
				Description: sv.Description,
				Type:        sv.Type,
				Category:    sv.Category,
				Status:      sv.Status,
				Tags:        sv.Tags,
			})
		}
		if result == nil {
			result = []serverEntry{}
		}
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]interface{}{
				"content": []map[string]string{
					{
						"type": "text",
						"text": formatServerList(result),
					},
				},
			},
		}

	case "get_server":
		var args struct {
			ServerID string `json:"server_id"`
		}
		if err := json.Unmarshal(params.Arguments, &args); err != nil || args.ServerID == "" {
			return errorResponse(req.ID, -32602, "server_id is required")
		}
		sv, err := s.registry.GetServerByID(args.ServerID)
		if err != nil {
			return errorResponse(req.ID, -32602, err.Error())
		}
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]interface{}{
				"content": []map[string]string{
					{
						"type": "text",
						"text": fmt.Sprintf("ID: %s\nName: %s\nDescription: %s\nType: %s\nCategory: %s\nStatus: %s\nRepo: %s\nInstall: %s\nRun: %s",
							sv.ID, sv.Name, sv.Description, sv.Type, sv.Category, sv.Status, sv.Repository, sv.InstallCommand, sv.RunCommand),
					},
				},
			},
		}

	case "search_servers":
		var args struct {
			Query string `json:"query"`
		}
		if err := json.Unmarshal(params.Arguments, &args); err != nil || args.Query == "" {
			return errorResponse(req.ID, -32602, "query is required")
		}

		filter := registry.MCPServerFilter{Search: args.Query}
		curated := s.registry.GetServers(filter)

		seen := make(map[string]bool, len(curated))
		var result []serverEntry
		for _, sv := range curated {
			seen[strings.ToLower(sv.Name)] = true
			result = append(result, serverEntry{
				ID:          sv.ID,
				Name:        sv.Name,
				Description: sv.Description,
				Type:        sv.Type,
				Category:    sv.Category,
				Status:      sv.Status,
				Tags:        sv.Tags,
			})
		}

		regMatches := s.registry.SearchRegistryCache(args.Query)
		for _, sv := range regMatches {
			name, _ := sv["name"].(string)
			if seen[strings.ToLower(name)] {
				continue
			}
			seen[strings.ToLower(name)] = true
			desc, _ := sv["description"].(string)
			result = append(result, serverEntry{
				ID:          s.registry.GenerateServerID(name),
				Name:        name,
				Description: desc,
				Type:        "unknown",
				Category:    "registry",
				Status:      "available",
			})
		}

		if result == nil {
			result = []serverEntry{}
		}

		summary := fmt.Sprintf("Found %d servers matching %q:\n\n", len(result), args.Query)
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]interface{}{
				"content": []map[string]string{{
					"type": "text",
					"text": summary + formatServerList(result),
				}},
			},
		}

	case "get_registry_status":
		st := s.registry.GetRegistryStatus()
		text := fmt.Sprintf(
			"Registry Status:\n"+
				"  Curated servers (GitHub README): %d\n"+
				"  Full registry servers cached:    %d\n"+
				"  Registry fetch complete:         %v\n"+
				"  Fetch in progress:               %v\n"+
				"  Semantic index coverage:         %d\n"+
				"  Last updated:                    %s\n\n"+
				"Use search_servers for keyword search or semantic_search_servers for natural language search.",
			st.CuratedCount,
			st.RegistryCount,
			st.RegistryComplete,
			st.FetchInProgress,
			st.EmbeddingIndexed,
			st.LastUpdated.Format("2006-01-02T15:04:05Z07:00"),
		)
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]interface{}{
				"content": []map[string]string{{"type": "text", "text": text}},
			},
		}

	case "list_registry_servers":
		var args struct {
			Offset int `json:"offset"`
			Limit  int `json:"limit"`
		}
		args.Limit = 20
		json.Unmarshal(params.Arguments, &args)
		if args.Limit <= 0 || args.Limit > 100 {
			args.Limit = 20
		}
		if args.Offset < 0 {
			args.Offset = 0
		}

		all, err := s.registry.GetRegistryServers(context.Background())
		if err != nil || len(all) == 0 {
			return &rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result: map[string]interface{}{
					"content": []map[string]string{{
						"type": "text",
						"text": "Registry cache is empty. Call get_registry_status to check fetch progress.",
					}},
				},
			}
		}

		total := len(all)
		start, end, ok := pageBounds(total, args.Offset, args.Limit)
		if !ok {
			// E16: an offset past the end is a normal empty answer, not a panic.
			return &rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result: map[string]interface{}{
					"content": []map[string]string{{
						"type": "text",
						"text": fmt.Sprintf("Offset %d is past the end of the registry (%d servers).", args.Offset, total),
					}},
				},
			}
		}
		page := all[start:end]

		var b strings.Builder
		fmt.Fprintf(&b, "Registry servers %d–%d of %d:\n\n", start+1, end, total)
		for _, sv := range page {
			name, _ := sv["name"].(string)
			desc, _ := sv["description"].(string)
			ver, _ := sv["version"].(string)
			fmt.Fprintf(&b, "- %s (v%s): %s\n", name, ver, desc)
		}
		fmt.Fprintf(&b, "\nNext page: offset=%d limit=%d", end, args.Limit)

		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]interface{}{
				"content": []map[string]string{{"type": "text", "text": b.String()}},
			},
		}

	case "semantic_search_servers":
		var args struct {
			Query string `json:"query"`
			Limit int    `json:"limit"`
		}
		args.Limit = 10
		json.Unmarshal(params.Arguments, &args)
		if args.Query == "" {
			return errorResponse(req.ID, -32602, "query is required")
		}
		if args.Limit <= 0 || args.Limit > 25 {
			args.Limit = 10
		}

		idx := s.registry.GetEmbeddingIndex()
		if !idx.Ready() {
			return &rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result: map[string]interface{}{
					"content": []map[string]string{{
						"type": "text",
						"text": "Semantic index is still building. Call get_registry_status to check progress, or use search_servers for keyword search in the meantime.",
					}},
				},
			}
		}

		results := idx.Search(args.Query, args.Limit)
		if len(results) == 0 {
			return &rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result: map[string]interface{}{
					"content": []map[string]string{{
						"type": "text",
						"text": "No matching servers found. Try broader terms.",
					}},
				},
			}
		}

		var b strings.Builder
		fmt.Fprintf(&b, "Top %d semantic matches for %q:\n\n", len(results), args.Query)
		for i, r := range results {
			fmt.Fprintf(&b, "%d. %s (v%s) — score: %.3f\n   %s\n",
				i+1, r.Name, r.Version, r.Score, r.Description)
			if r.RegistryURL != "" {
				fmt.Fprintf(&b, "   Registry: %s\n", r.RegistryURL)
			}
			b.WriteString("\n")
		}

		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]interface{}{
				"content": []map[string]string{{"type": "text", "text": b.String()}},
			},
		}

	default:
		return errorResponse(req.ID, -32601, fmt.Sprintf("Tool not found: %s", params.Name))
	}
}

type serverEntry struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Type        string   `json:"type"`
	Category    string   `json:"category"`
	Status      string   `json:"status"`
	Tags        []string `json:"tags"`
}

func formatServerList(servers []serverEntry) string {
	var b strings.Builder
	for _, sv := range servers {
		b.WriteString(fmt.Sprintf("- %s (%s): %s [%s/%s]", sv.Name, sv.ID, sv.Description, sv.Type, sv.Category))
		if len(sv.Tags) > 0 {
			b.WriteString(fmt.Sprintf(" [%s]", strings.Join(sv.Tags, ", ")))
		}
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

func errorResponse(id json.RawMessage, code int, msg string) *rpcResponse {
	return &rpcResponse{
		JSONRPC: "2.0",
		ID:      id,
		Error:   &rpcError{Code: code, Message: msg},
	}
}

// pageBounds returns the half-open slice [start, end) for one page of total
// items. ok is false when offset is at or past the end, so there is no page (E16).
func pageBounds(total, offset, limit int) (start, end int, ok bool) {
	if offset < 0 {
		offset = 0
	}
	if offset >= total {
		return 0, 0, false
	}
	end = offset + limit
	if end > total {
		end = total
	}
	return offset, end, true
}
