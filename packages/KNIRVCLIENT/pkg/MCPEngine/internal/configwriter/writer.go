package configwriter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"mcp_engine/internal/inference"
	"mcp_engine/internal/paths"
)

type WriteResult struct {
	AgentName  string `json:"agent_name"`
	ConfigPath string `json:"config_path"`
	Success    bool   `json:"success"`
	Error      string `json:"error,omitempty"`
}

type ConfigWriterService struct {
	discovery *AgentDiscoveryService
	backupDir string
	mu        sync.Mutex
	planFor   func(serverID string) (*inference.InstallationPlan, error)
}

// SetPlanSource sets how a server's stored installation plan is looked up for
// REST registration (E15). Without a source, REST registration is refused.
func (w *ConfigWriterService) SetPlanSource(planFor func(serverID string) (*inference.InstallationPlan, error)) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.planFor = planFor
}

// StoredPlan returns the stored installation plan for serverID (E15).
func (w *ConfigWriterService) StoredPlan(serverID string) (*inference.InstallationPlan, error) {
	w.mu.Lock()
	planFor := w.planFor
	w.mu.Unlock()
	if planFor == nil {
		return nil, fmt.Errorf("no plan source configured")
	}
	return planFor(serverID)
}

// NewConfigWriterService keeps backups under dataDir/config_backups (E8). Nothing
// is written to the working directory. An empty dataDir falls back to the app
// data dir; if that is unavailable, backupDir stays empty and every write is
// refused (E5), so no backup means no write.
func NewConfigWriterService(discovery *AgentDiscoveryService, dataDir string) *ConfigWriterService {
	backupDir := ""
	if dataDir == "" {
		if d, err := paths.GetAppDataDir(); err == nil {
			dataDir = d
		}
	}
	if dataDir != "" {
		backupDir = filepath.Join(dataDir, "config_backups")
	}
	return &ConfigWriterService{
		discovery: discovery,
		backupDir: backupDir,
	}
}

func (w *ConfigWriterService) RegisterServer(
	ctx context.Context,
	serverID string,
	plan *inference.InstallationPlan,
	userEnvVars map[string]string,
	targetAgents []string,
) ([]WriteResult, error) {
	// E15: never fall back to a default command. Without a stored plan, the
	// config entry would run "npx" for any ID.
	if plan == nil {
		return nil, fmt.Errorf("no installation plan for %s: refusing to write a default command", serverID)
	}

	agents := w.discovery.DiscoverAll()
	var results []WriteResult

	for _, agent := range agents {
		if !agent.Found {
			continue
		}

		if targetAgents != nil && !contains(targetAgents, agent.AgentName) {
			results = append(results, WriteResult{
				AgentName:  agent.AgentName,
				ConfigPath: agent.ConfigPath,
				Success:    false,
				Error:      "skipped (not in target list)",
			})
			continue
		}

		result := w.writeToAgentConfig(agent, serverID, plan, userEnvVars)
		results = append(results, result)
	}

	return results, nil
}

func (w *ConfigWriterService) UnregisterServer(ctx context.Context, serverID string) ([]WriteResult, error) {
	agents := w.discovery.DiscoverAll()
	var results []WriteResult

	for _, agent := range agents {
		if !agent.Found {
			continue
		}

		result := w.removeFromAgentConfig(agent, serverID)
		results = append(results, result)
	}

	return results, nil
}

func (w *ConfigWriterService) writeToAgentConfig(
	agent AgentConfigLocation,
	serverID string,
	plan *inference.InstallationPlan,
	userEnvVars map[string]string,
) WriteResult {
	fail := func(msg string) WriteResult {
		return WriteResult{
			AgentName:  agent.AgentName,
			ConfigPath: agent.ConfigPath,
			Success:    false,
			Error:      msg,
		}
	}

	if agent.Format != "json" && agent.Format != "jsonc" {
		return fail(fmt.Sprintf("unsupported config format: %s", agent.Format))
	}

	w.mu.Lock()
	defer w.mu.Unlock()

	data, err := os.ReadFile(agent.ConfigPath)
	if err != nil {
		return fail(fmt.Sprintf("cannot read config: %v", err))
	}

	// Back up before every write; no backup, no write (E5).
	if _, err := w.createBackup(agent); err != nil {
		return fail(fmt.Sprintf("cannot back up config, not writing: %v", err))
	}

	config, err := parseAgentConfig(agent, data)
	if err != nil {
		// Abort and report; never overwrite from an empty map (E5).
		return fail(fmt.Sprintf("cannot parse config, not overwritten: %v", err))
	}

	if agent.AgentName == "kilo" {
		mcpEntry := buildKiloMCPEntry(plan, userEnvVars)
		mcpSection := ensureMap(config, "mcp")
		config["mcp"] = mergeMCPServers(mcpSection, serverID, mcpEntry)
	} else {
		mcpConfig := buildMCPEntry(plan, userEnvVars)
		mcpKey := agent.MCPKey
		if mcpKey == "mcp.servers" {
			mcpParts := strings.Split(mcpKey, ".")
			mcpSection := ensureMap(config, mcpParts[0])
			mcpSection[mcpParts[1]] = mergeMCPServers(mcpSection[mcpParts[1]], serverID, mcpConfig)
		} else {
			config[mcpKey] = mergeMCPServers(config[mcpKey], serverID, mcpConfig)
		}
	}

	updated, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		return fail(fmt.Sprintf("cannot marshal config: %v", err))
	}

	if err := replaceFile(agent.ConfigPath, updated); err != nil {
		return fail(err.Error())
	}

	return WriteResult{
		AgentName:  agent.AgentName,
		ConfigPath: agent.ConfigPath,
		Success:    true,
	}
}

func (w *ConfigWriterService) removeFromAgentConfig(agent AgentConfigLocation, serverID string) WriteResult {
	fail := func(msg string) WriteResult {
		return WriteResult{
			AgentName:  agent.AgentName,
			ConfigPath: agent.ConfigPath,
			Success:    false,
			Error:      msg,
		}
	}

	if agent.Format != "json" && agent.Format != "jsonc" {
		return fail(fmt.Sprintf("unsupported config format: %s", agent.Format))
	}

	w.mu.Lock()
	defer w.mu.Unlock()

	data, err := os.ReadFile(agent.ConfigPath)
	if err != nil {
		return fail(fmt.Sprintf("cannot read config: %v", err))
	}

	if _, err := w.createBackup(agent); err != nil {
		return fail(fmt.Sprintf("cannot back up config, not writing: %v", err))
	}

	config, err := parseAgentConfig(agent, data)
	if err != nil {
		return fail(fmt.Sprintf("cannot parse config: %v", err))
	}

	mcpKey := agent.MCPKey
	if agent.AgentName == "kilo" {
		if servers, ok := config["mcp"].(map[string]interface{}); ok {
			delete(servers, serverID)
			config["mcp"] = servers
		}
	} else if mcpKey == "mcp.servers" {
		mcpParts := strings.Split(mcpKey, ".")
		mcpSection := ensureMap(config, mcpParts[0])
		if servers, ok := mcpSection[mcpParts[1]].(map[string]interface{}); ok {
			delete(servers, serverID)
			mcpSection[mcpParts[1]] = servers
		}
	} else {
		if servers, ok := config[mcpKey].(map[string]interface{}); ok {
			delete(servers, serverID)
			config[mcpKey] = servers
		}
	}

	updated, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		return fail(fmt.Sprintf("cannot marshal config: %v", err))
	}

	if err := replaceFile(agent.ConfigPath, updated); err != nil {
		return fail(err.Error())
	}

	return WriteResult{
		AgentName:  agent.AgentName,
		ConfigPath: agent.ConfigPath,
		Success:    true,
	}
}

// createBackup copies the agent config's current bytes into the backup dir and
// returns the backup path. Any failure is returned, and the caller refuses the
// write (E5).
func (w *ConfigWriterService) createBackup(agent AgentConfigLocation) (string, error) {
	if w.backupDir == "" {
		return "", errors.New("no backup directory configured")
	}
	data, err := os.ReadFile(agent.ConfigPath)
	if err != nil {
		return "", fmt.Errorf("read for backup: %w", err)
	}
	if err := os.MkdirAll(w.backupDir, 0700); err != nil {
		return "", fmt.Errorf("create backup dir: %w", err)
	}
	// Nanoseconds keep names unique and sortable, so Rollback picks the newest.
	timestamp := time.Now().Format("20060102_150405.000000000")
	backupName := fmt.Sprintf("%s_%s.bak.%s", agent.AgentName, filepath.Base(agent.ConfigPath), timestamp)
	backupPath := filepath.Join(w.backupDir, backupName)
	if err := os.WriteFile(backupPath, data, 0600); err != nil {
		return "", fmt.Errorf("write backup: %w", err)
	}
	return backupPath, nil
}

// parseAgentConfig decodes a json or jsonc agent config into an object. Anything
// else is an error, so the caller aborts instead of overwriting (E5).
func parseAgentConfig(agent AgentConfigLocation, data []byte) (map[string]interface{}, error) {
	if agent.Format == "jsonc" {
		data = stripJSONCComments(data)
	}
	var config map[string]interface{}
	if err := json.Unmarshal(data, &config); err != nil {
		return nil, err
	}
	if config == nil {
		return nil, errors.New("config is not a JSON object")
	}
	return config, nil
}

// replaceFile writes data to a temp file and renames it over path. On any error
// the temp file is removed.
func replaceFile(path string, data []byte) error {
	tmpPath := path + ".tmp"
	if err := os.WriteFile(tmpPath, data, 0644); err != nil {
		return fmt.Errorf("cannot write config: %v", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		os.Remove(tmpPath)
		return fmt.Errorf("cannot replace config: %v", err)
	}
	return nil
}

func (w *ConfigWriterService) Rollback(agentName string) error {
	w.mu.Lock()
	defer w.mu.Unlock()

	pattern := filepath.Join(w.backupDir, agentName+"_*.bak.*")
	matches, err := filepath.Glob(pattern)
	if err != nil || len(matches) == 0 {
		return fmt.Errorf("no backup found for agent: %s", agentName)
	}

	latest := matches[len(matches)-1]
	data, err := os.ReadFile(latest)
	if err != nil {
		return err
	}

	agents := w.discovery.DiscoverAll()
	for _, agent := range agents {
		if agent.AgentName == agentName {
			tmpPath := agent.ConfigPath + ".tmp"
			os.WriteFile(tmpPath, data, 0644)
			return os.Rename(tmpPath, agent.ConfigPath)
		}
	}

	return fmt.Errorf("agent not found: %s", agentName)
}

func (w *ConfigWriterService) GetRegistrations(serverID string) []AgentConfigLocation {
	agents := w.discovery.DiscoverAll()
	var registered []AgentConfigLocation

	for _, agent := range agents {
		if !agent.Found {
			continue
		}

		if w.isServerRegistered(agent, serverID) {
			registered = append(registered, agent)
		}
	}

	return registered
}

func (w *ConfigWriterService) isServerRegistered(agent AgentConfigLocation, serverID string) bool {
	data, err := os.ReadFile(agent.ConfigPath)
	if err != nil {
		return false
	}

	if agent.Format == "jsonc" {
		data = stripJSONCComments(data)
	}

	var config map[string]interface{}
	if err := json.Unmarshal(data, &config); err != nil {
		return false
	}

	if agent.AgentName == "kilo" {
		if servers, ok := config["mcp"].(map[string]interface{}); ok {
			_, exists := servers[serverID]
			return exists
		}
		return false
	}

	if agent.MCPKey == "mcp.servers" {
		if mcp, ok := config["mcp"].(map[string]interface{}); ok {
			if servers, ok := mcp["servers"].(map[string]interface{}); ok {
				_, exists := servers[serverID]
				return exists
			}
		}
	} else {
		if servers, ok := config[agent.MCPKey].(map[string]interface{}); ok {
			_, exists := servers[serverID]
			return exists
		}
	}

	return false
}

// stripJSONCComments turns JSONC into strict JSON (E6). It removes // and /* */
// comments outside strings and drops commas that directly precede ] or }. Text
// inside strings, including // and /* sequences, is kept as is.
func stripJSONCComments(data []byte) []byte {
	out := make([]byte, 0, len(data))
	inStr := false
	for i := 0; i < len(data); i++ {
		c := data[i]
		if inStr {
			out = append(out, c)
			if c == '\\' && i+1 < len(data) {
				i++
				out = append(out, data[i])
			} else if c == '"' {
				inStr = false
			}
			continue
		}
		switch {
		case c == '"':
			inStr = true
			out = append(out, c)
		case c == '/' && i+1 < len(data) && data[i+1] == '/':
			for i < len(data) && data[i] != '\n' {
				i++
			}
			if i < len(data) {
				out = append(out, '\n')
			}
		case c == '/' && i+1 < len(data) && data[i+1] == '*':
			i += 2
			for i+1 < len(data) && !(data[i] == '*' && data[i+1] == '/') {
				i++
			}
			i++ // now on the closing '/'; the loop step moves past it
			out = append(out, ' ')
		default:
			out = append(out, c)
		}
	}
	return dropTrailingCommas(out)
}

func dropTrailingCommas(data []byte) []byte {
	out := make([]byte, 0, len(data))
	inStr := false
	for i := 0; i < len(data); i++ {
		c := data[i]
		if inStr {
			out = append(out, c)
			if c == '\\' && i+1 < len(data) {
				i++
				out = append(out, data[i])
			} else if c == '"' {
				inStr = false
			}
			continue
		}
		if c == '"' {
			inStr = true
		}
		if c == ',' {
			j := i + 1
			for j < len(data) && (data[j] == ' ' || data[j] == '\t' || data[j] == '\r' || data[j] == '\n') {
				j++
			}
			if j < len(data) && (data[j] == ']' || data[j] == '}') {
				continue
			}
		}
		out = append(out, c)
	}
	return out
}

func buildKiloMCPEntry(plan *inference.InstallationPlan, userEnvVars map[string]string) map[string]interface{} {
	serverName := "mcp-server"
	cmdArray := []string{"npx"}

	if plan != nil {
		if plan.ServerName != "" {
			serverName = plan.ServerName
		}
		if plan.MCPConfig.Command != "" {
			cmdArray = []string{plan.MCPConfig.Command}
			cmdArray = append(cmdArray, plan.MCPConfig.Args...)
		}
	}

	entry := map[string]interface{}{
		"type":    "local",
		"command": cmdArray,
	}

	env := make(map[string]string)
	if plan != nil {
		for k, v := range plan.MCPConfig.Env {
			env[k] = v
		}
	}
	for k, v := range userEnvVars {
		env[k] = v
	}

	if len(env) > 0 {
		entry["environment"] = env
	}

	return map[string]interface{}{
		serverName: entry,
	}
}

func buildMCPEntry(plan *inference.InstallationPlan, userEnvVars map[string]string) map[string]interface{} {
	command := "npx"
	var args []string
	serverName := "mcp-server"

	if plan != nil {
		if plan.MCPConfig.Command != "" {
			command = plan.MCPConfig.Command
		}
		if plan.MCPConfig.Args != nil {
			args = plan.MCPConfig.Args
		}
		if plan.ServerName != "" {
			serverName = plan.ServerName
		}
	}

	entry := map[string]interface{}{
		"command": command,
		"args":    args,
	}

	env := make(map[string]string)
	if plan != nil {
		for k, v := range plan.MCPConfig.Env {
			env[k] = v
		}
	}
	for k, v := range userEnvVars {
		env[k] = v
	}

	if len(env) > 0 {
		entry["env"] = env
	}

	if plan != nil {
		if plan.MCPConfig.Type != "" {
			entry["type"] = plan.MCPConfig.Type
		}
		if plan.MCPConfig.URL != "" {
			entry["url"] = plan.MCPConfig.URL
		}
	}

	return map[string]interface{}{
		serverName: entry,
	}
}

func mergeMCPServers(existing interface{}, serverID string, newEntry map[string]interface{}) map[string]interface{} {
	result := make(map[string]interface{})

	if existing != nil {
		if existingMap, ok := existing.(map[string]interface{}); ok {
			for k, v := range existingMap {
				result[k] = v
			}
		}
	}

	for k, v := range newEntry {
		result[k] = v
	}

	return result
}

func ensureMap(config map[string]interface{}, key string) map[string]interface{} {
	if sub, ok := config[key].(map[string]interface{}); ok {
		return sub
	}
	sub := make(map[string]interface{})
	config[key] = sub
	return sub
}

func contains(slice []string, item string) bool {
	for _, s := range slice {
		if s == item {
			return true
		}
	}
	return false
}
