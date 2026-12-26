package config

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"sync"
	"time"

	"mcp_engine/internal/paths"
	"mcp_engine/internal/registry"

	"github.com/gorilla/mux"
)

type MCPServerConfig struct {
	ServerID      string            `json:"server_id"`
	Name          string            `json:"name"`
	Description   string            `json:"description"`
	Environment   map[string]string `json:"environment"`
	Arguments     []string          `json:"arguments"`
	WorkingDir    string            `json:"working_dir"`
	AutoStart     bool              `json:"auto_start"`
	RestartOnFail bool              `json:"restart_on_fail"`
	MaxRestarts   int               `json:"max_restarts"`
	HealthCheck   struct {
		Enabled  bool `json:"enabled"`
		Interval int  `json:"interval"`
		Timeout  int  `json:"timeout"`
	} `json:"health_check"`
	Resources struct {
		MaxMemory int `json:"max_memory"`
		MaxCPU    int `json:"max_cpu"`
	} `json:"resources"`
	Security struct {
		Sandboxed     bool     `json:"sandboxed"`
		AllowedPaths  []string `json:"allowed_paths"`
		AllowedHosts  []string `json:"allowed_hosts"`
		AllowedPorts  []int    `json:"allowed_ports"`
		ReadOnlyMode  bool     `json:"read_only_mode"`
	} `json:"security"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
}

type MCPConfigService struct {
	registryService *registry.MCPRegistryService
	configs         map[string]*MCPServerConfig
	mutex           sync.RWMutex
	configDir       string
}

func NewMCPConfigService(registryService *registry.MCPRegistryService) *MCPConfigService {
	configDir, err := paths.GetMCPConfigDir()
	if err != nil {
		configDir = filepath.Join(".", "mcp_configs")
	}
	paths.EnsureDir(configDir)

	service := &MCPConfigService{
		registryService: registryService,
		configs:         make(map[string]*MCPServerConfig),
		configDir:       configDir,
	}

	service.loadConfigurations()
	return service
}

func (s *MCPConfigService) loadConfigurations() {
	files, err := filepath.Glob(filepath.Join(s.configDir, "*.json"))
	if err != nil {
		return
	}

	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			continue
		}

		var config MCPServerConfig
		if err := json.Unmarshal(data, &config); err != nil {
			continue
		}

		s.configs[config.ServerID] = &config
	}
}

func (s *MCPConfigService) saveConfiguration(config *MCPServerConfig) error {
	data, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		return err
	}

	filename := filepath.Join(s.configDir, fmt.Sprintf("%s.json", config.ServerID))
	// Environment values can hold secrets (PUT /servers/{id}/env): owner-only.
	return os.WriteFile(filename, data, 0600)
}

func (s *MCPConfigService) GetServerConfig(serverID string) (*MCPServerConfig, error) {
	s.mutex.RLock()
	config, exists := s.configs[serverID]
	s.mutex.RUnlock()

	if !exists {
		server, err := s.registryService.GetServerByID(serverID)
		if err != nil {
			return nil, fmt.Errorf("server not found: %w", err)
		}

		config = s.createDefaultConfig(server)
		s.mutex.Lock()
		s.configs[serverID] = config
		s.mutex.Unlock()
	}

	return config, nil
}

func (s *MCPConfigService) UpdateServerConfig(serverID string, updates map[string]interface{}) (*MCPServerConfig, error) {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	config, exists := s.configs[serverID]
	if !exists {
		server, err := s.registryService.GetServerByID(serverID)
		if err != nil {
			return nil, fmt.Errorf("server not found: %w", err)
		}
		config = s.createDefaultConfig(server)
	}

	if name, ok := updates["name"].(string); ok {
		config.Name = name
	}
	if description, ok := updates["description"].(string); ok {
		config.Description = description
	}
	if env, ok := updates["environment"].(map[string]interface{}); ok {
		config.Environment = make(map[string]string)
		for k, v := range env {
			if str, ok := v.(string); ok {
				config.Environment[k] = str
			}
		}
	}
	if args, ok := updates["arguments"].([]interface{}); ok {
		config.Arguments = make([]string, 0, len(args))
		for _, arg := range args {
			if str, ok := arg.(string); ok {
				config.Arguments = append(config.Arguments, str)
			}
		}
	}
	if workingDir, ok := updates["working_dir"].(string); ok {
		config.WorkingDir = workingDir
	}
	if autoStart, ok := updates["auto_start"].(bool); ok {
		config.AutoStart = autoStart
	}
	if restartOnFail, ok := updates["restart_on_fail"].(bool); ok {
		config.RestartOnFail = restartOnFail
	}
	if maxRestarts, ok := updates["max_restarts"].(float64); ok {
		config.MaxRestarts = int(maxRestarts)
	}

	if healthCheck, ok := updates["health_check"].(map[string]interface{}); ok {
		if enabled, ok := healthCheck["enabled"].(bool); ok {
			config.HealthCheck.Enabled = enabled
		}
		if interval, ok := healthCheck["interval"].(float64); ok {
			config.HealthCheck.Interval = int(interval)
		}
		if timeout, ok := healthCheck["timeout"].(float64); ok {
			config.HealthCheck.Timeout = int(timeout)
		}
	}

	if resources, ok := updates["resources"].(map[string]interface{}); ok {
		if maxMemory, ok := resources["max_memory"].(float64); ok {
			config.Resources.MaxMemory = int(maxMemory)
		}
		if maxCPU, ok := resources["max_cpu"].(float64); ok {
			config.Resources.MaxCPU = int(maxCPU)
		}
	}

	if security, ok := updates["security"].(map[string]interface{}); ok {
		if sandboxed, ok := security["sandboxed"].(bool); ok {
			config.Security.Sandboxed = sandboxed
		}
		if allowedPaths, ok := security["allowed_paths"].([]interface{}); ok {
			config.Security.AllowedPaths = make([]string, 0, len(allowedPaths))
			for _, path := range allowedPaths {
				if str, ok := path.(string); ok {
					config.Security.AllowedPaths = append(config.Security.AllowedPaths, str)
				}
			}
		}
		if allowedHosts, ok := security["allowed_hosts"].([]interface{}); ok {
			config.Security.AllowedHosts = make([]string, 0, len(allowedHosts))
			for _, host := range allowedHosts {
				if str, ok := host.(string); ok {
					config.Security.AllowedHosts = append(config.Security.AllowedHosts, str)
				}
			}
		}
		if allowedPorts, ok := security["allowed_ports"].([]interface{}); ok {
			config.Security.AllowedPorts = make([]int, 0, len(allowedPorts))
			for _, port := range allowedPorts {
				if num, ok := port.(float64); ok {
					config.Security.AllowedPorts = append(config.Security.AllowedPorts, int(num))
				}
			}
		}
		if readOnlyMode, ok := security["read_only_mode"].(bool); ok {
			config.Security.ReadOnlyMode = readOnlyMode
		}
	}

	config.UpdatedAt = fmt.Sprintf("%d", time.Now().Unix())
	s.configs[serverID] = config

	if err := s.saveConfiguration(config); err != nil {
		return nil, fmt.Errorf("failed to save configuration: %w", err)
	}

	return config, nil
}

func (s *MCPConfigService) DeleteServerConfig(serverID string) error {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	delete(s.configs, serverID)

	filename := filepath.Join(s.configDir, fmt.Sprintf("%s.json", serverID))
	if err := os.Remove(filename); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("failed to delete configuration file: %w", err)
	}

	return nil
}

func (s *MCPConfigService) GetAllConfigs() map[string]*MCPServerConfig {
	s.mutex.RLock()
	defer s.mutex.RUnlock()

	result := make(map[string]*MCPServerConfig)
	for k, v := range s.configs {
		result[k] = v
	}
	return result
}

func (s *MCPConfigService) createDefaultConfig(server *registry.MCPServer) *MCPServerConfig {
	config := &MCPServerConfig{
		ServerID:      server.ID,
		Name:          server.Name,
		Description:   server.Description,
		Environment:   make(map[string]string),
		Arguments:     []string{},
		WorkingDir:    "",
		AutoStart:     false,
		RestartOnFail: true,
		MaxRestarts:   3,
		CreatedAt:     fmt.Sprintf("%d", time.Now().Unix()),
		UpdatedAt:     fmt.Sprintf("%d", time.Now().Unix()),
	}

	config.HealthCheck.Enabled = true
	config.HealthCheck.Interval = 30
	config.HealthCheck.Timeout = 10
	config.Resources.MaxMemory = 512
	config.Resources.MaxCPU = 50
	config.Security.Sandboxed = true
	config.Security.AllowedPaths = []string{"/tmp", "/var/tmp"}
	config.Security.AllowedHosts = []string{"localhost", "127.0.0.1"}
	config.Security.AllowedPorts = []int{80, 443, 8080}
	config.Security.ReadOnlyMode = false

	return config
}

// redactedEnvValue replaces environment values in every read response. A PUT
// that sends this marker back keeps the stored value (see mergeEnvUpdate).
const redactedEnvValue = "********"

// envNamePattern is a valid environment variable name.
var envNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)

// redactConfig returns a copy of cfg whose environment values are masked.
func redactConfig(cfg *MCPServerConfig) *MCPServerConfig {
	view := *cfg
	view.Environment = make(map[string]string, len(cfg.Environment))
	for name := range cfg.Environment {
		view.Environment[name] = redactedEnvValue
	}
	return &view
}

// mergeEnvUpdate applies an incoming environment update to the stored one.
// Values equal to the redaction marker keep the stored value; names not stored
// are dropped rather than written as the marker.
func mergeEnvUpdate(current map[string]string, incoming map[string]interface{}) map[string]interface{} {
	merged := make(map[string]interface{}, len(incoming))
	for name, raw := range incoming {
		str, isString := raw.(string)
		if isString && str == redactedEnvValue {
			if old, ok := current[name]; ok {
				merged[name] = old
			}
			continue
		}
		merged[name] = raw
	}
	return merged
}

func (s *MCPConfigService) GetServerConfigHandler(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	serverID := vars["id"]

	config, err := s.GetServerConfig(serverID)
	if err != nil {
		http.Error(w, fmt.Sprintf(`{"error":"%s"}`, err.Error()), http.StatusNotFound)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{"config": redactConfig(config)})
}

// SetEnvHandler handles PUT /servers/{id}/env. The body maps variable names to
// values; they are merged into the server's environment. The response carries
// names only, and values are never logged or echoed.
func (s *MCPConfigService) SetEnvHandler(w http.ResponseWriter, r *http.Request) {
	serverID := mux.Vars(r)["id"]

	var values map[string]string
	if err := json.NewDecoder(r.Body).Decode(&values); err != nil {
		http.Error(w, `{"error":"body must be a JSON object of string values"}`, http.StatusBadRequest)
		return
	}
	for name := range values {
		if !envNamePattern.MatchString(name) {
			http.Error(w, `{"error":"invalid environment variable name"}`, http.StatusBadRequest)
			return
		}
	}

	current, err := s.GetServerConfig(serverID)
	if err != nil {
		http.Error(w, `{"error":"server not found"}`, http.StatusNotFound)
		return
	}
	incoming := make(map[string]interface{}, len(current.Environment)+len(values))
	for name, value := range current.Environment {
		incoming[name] = value
	}
	for name, value := range values {
		incoming[name] = value
	}
	if _, err := s.UpdateServerConfig(serverID, map[string]interface{}{"environment": incoming}); err != nil {
		http.Error(w, `{"error":"failed to store environment"}`, http.StatusInternalServerError)
		return
	}

	names := make([]string, 0, len(incoming))
	for name := range incoming {
		names = append(names, name)
	}
	sort.Strings(names)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{"names": names})
}

func (s *MCPConfigService) UpdateServerConfigHandler(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	serverID := vars["id"]

	var updates map[string]interface{}
	if err := json.NewDecoder(r.Body).Decode(&updates); err != nil {
		http.Error(w, `{"error":"Invalid JSON"}`, http.StatusBadRequest)
		return
	}

	if raw, ok := updates["environment"].(map[string]interface{}); ok {
		current, err := s.GetServerConfig(serverID)
		if err != nil {
			http.Error(w, `{"error":"server not found"}`, http.StatusNotFound)
			return
		}
		updates["environment"] = mergeEnvUpdate(current.Environment, raw)
	}

	config, err := s.UpdateServerConfig(serverID, updates)
	if err != nil {
		http.Error(w, fmt.Sprintf(`{"error":"%s"}`, err.Error()), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{"config": redactConfig(config)})
}

func (s *MCPConfigService) GetAllConfigsHandler(w http.ResponseWriter, r *http.Request) {
	all := s.GetAllConfigs()
	configs := make(map[string]*MCPServerConfig, len(all))
	for id, cfg := range all {
		configs[id] = redactConfig(cfg)
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{"configs": configs, "count": len(configs)})
}

func (s *MCPConfigService) RegisterHandlers(router *mux.Router) {
	mcpRouter := router.PathPrefix("/api/v1/mcp").Subrouter()
	mcpRouter.HandleFunc("/servers/{id}/config", s.GetServerConfigHandler).Methods("GET")
	mcpRouter.HandleFunc("/servers/{id}/config", s.UpdateServerConfigHandler).Methods("PUT")
	mcpRouter.HandleFunc("/servers/{id}/env", s.SetEnvHandler).Methods("PUT")
	mcpRouter.HandleFunc("/configs", s.GetAllConfigsHandler).Methods("GET")
}
