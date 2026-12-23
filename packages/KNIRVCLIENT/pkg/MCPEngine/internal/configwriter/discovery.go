package configwriter

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

type AgentConfigLocation struct {
	AgentName  string `json:"agent_name"`
	ConfigPath string `json:"config_path"`
	Format     string `json:"format"`
	MCPKey     string `json:"mcp_key"`
	Found      bool   `json:"found"`
}

type AgentDiscoveryService struct{}

func NewAgentDiscoveryService() *AgentDiscoveryService {
	return &AgentDiscoveryService{}
}

func (d *AgentDiscoveryService) DiscoverAll() []AgentConfigLocation {
	return []AgentConfigLocation{
		d.discoverClaudeCode(),
		d.discoverOpencode(),
		d.discoverCodex(),
		d.discoverCursor(),
		d.discoverContinue(),
		d.discoverWindsurf(),
		d.discoverKilo(),
		d.discoverHermes(),
	}
}

func (d *AgentDiscoveryService) DiscoverPresent() []AgentConfigLocation {
	all := d.DiscoverAll()
	var present []AgentConfigLocation
	for _, a := range all {
		if a.Found {
			present = append(present, a)
		}
	}
	return present
}

func (d *AgentDiscoveryService) discoverClaudeCode() AgentConfigLocation {
	loc := AgentConfigLocation{
		AgentName: "claude-code",
		Format:    "json",
		MCPKey:    "mcpServers",
	}

	if runtime.GOOS == "windows" {
		loc.ConfigPath = filepath.Join(os.Getenv("APPDATA"), "Claude", "claude_desktop_config.json")
	} else {
		home, _ := os.UserHomeDir()
		loc.ConfigPath = filepath.Join(home, ".claude", "claude_desktop_config.json")
	}

	_, err := os.Stat(loc.ConfigPath)
	loc.Found = err == nil
	return loc
}

func (d *AgentDiscoveryService) discoverOpencode() AgentConfigLocation {
	loc := AgentConfigLocation{
		AgentName: "opencode",
		Format:    "json",
		MCPKey:    "mcp.servers",
	}

	if runtime.GOOS == "windows" {
		loc.ConfigPath = filepath.Join(os.Getenv("APPDATA"), "opencode", "config.json")
	} else {
		configDir, err := os.UserConfigDir()
		if err == nil {
			loc.ConfigPath = filepath.Join(configDir, "opencode", "config.json")
		} else {
			home, _ := os.UserHomeDir()
			loc.ConfigPath = filepath.Join(home, ".config", "opencode", "config.json")
		}
	}

	_, err := os.Stat(loc.ConfigPath)
	loc.Found = err == nil
	return loc
}

func (d *AgentDiscoveryService) discoverCodex() AgentConfigLocation {
	loc := AgentConfigLocation{
		AgentName: "codex",
		Format:    "json",
		MCPKey:    "mcpServers",
	}

	if runtime.GOOS == "windows" {
		loc.ConfigPath = filepath.Join(os.Getenv("USERPROFILE"), ".codex", "config.json")
	} else {
		home, _ := os.UserHomeDir()
		loc.ConfigPath = filepath.Join(home, ".codex", "config.json")
	}

	_, err := os.Stat(loc.ConfigPath)
	loc.Found = err == nil
	return loc
}

func (d *AgentDiscoveryService) discoverCursor() AgentConfigLocation {
	loc := AgentConfigLocation{
		AgentName: "cursor",
		Format:    "json",
		MCPKey:    "mcpServers",
	}

	if runtime.GOOS == "windows" {
		loc.ConfigPath = filepath.Join(os.Getenv("APPDATA"), "Cursor", "mcp.json")
	} else {
		home, _ := os.UserHomeDir()
		loc.ConfigPath = filepath.Join(home, ".cursor", "mcp.json")
	}

	_, err := os.Stat(loc.ConfigPath)
	loc.Found = err == nil
	return loc
}

func (d *AgentDiscoveryService) discoverContinue() AgentConfigLocation {
	loc := AgentConfigLocation{
		AgentName: "continue",
		Format:    "json",
		MCPKey:    "mcpServers",
	}

	if runtime.GOOS == "windows" {
		loc.ConfigPath = filepath.Join(os.Getenv("USERPROFILE"), ".continue", "config.json")
	} else {
		home, _ := os.UserHomeDir()
		loc.ConfigPath = filepath.Join(home, ".continue", "config.json")
	}

	_, err := os.Stat(loc.ConfigPath)
	loc.Found = err == nil
	return loc
}

func (d *AgentDiscoveryService) discoverWindsurf() AgentConfigLocation {
	loc := AgentConfigLocation{
		AgentName: "windsurf",
		Format:    "json",
		MCPKey:    "mcpServers",
	}

	if runtime.GOOS == "windows" {
		loc.ConfigPath = filepath.Join(os.Getenv("APPDATA"), "Codeium", "windsurf", "mcp_config.json")
	} else {
		home, _ := os.UserHomeDir()
		loc.ConfigPath = filepath.Join(home, ".codeium", "windsurf", "mcp_config.json")
	}

	_, err := os.Stat(loc.ConfigPath)
	loc.Found = err == nil
	return loc
}

func (d *AgentDiscoveryService) discoverKilo() AgentConfigLocation {
	loc := AgentConfigLocation{
		AgentName: "kilo",
		Format:    "jsonc",
		MCPKey:    "mcp",
	}

	if runtime.GOOS == "windows" {
		loc.ConfigPath = filepath.Join(os.Getenv("APPDATA"), "kilo", "kilo.jsonc")
	} else {
		home, _ := os.UserHomeDir()
		loc.ConfigPath = filepath.Join(home, ".config", "kilo", "kilo.jsonc")
	}

	_, err := os.Stat(loc.ConfigPath)
	loc.Found = err == nil
	return loc
}

func (d *AgentDiscoveryService) discoverHermes() AgentConfigLocation {
	loc := AgentConfigLocation{
		AgentName: "hermes",
		Format:    "yaml",
		MCPKey:    "mcp_servers",
	}

	if runtime.GOOS == "windows" {
		loc.ConfigPath = filepath.Join(os.Getenv("USERPROFILE"), ".hermes", "config.yaml")
	} else {
		home, _ := os.UserHomeDir()
		loc.ConfigPath = filepath.Join(home, ".hermes", "config.yaml")
	}

	_, err := os.Stat(loc.ConfigPath)
	loc.Found = err == nil
	return loc
}

func (l *AgentConfigLocation) String() string {
	status := "not found"
	if l.Found {
		status = "found"
	}
	return fmt.Sprintf("%s (%s): %s [%s]", l.AgentName, status, l.ConfigPath, l.Format)
}
