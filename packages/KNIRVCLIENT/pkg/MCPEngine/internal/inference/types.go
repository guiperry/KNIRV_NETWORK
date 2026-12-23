package inference

type RepoContext struct {
	RepoURL       string
	DefaultBranch string
	README        string
	PackageJSON   string
	PyProject     string
	Dockerfile    string
	Stars         int
	Language      string
}

type InstallationPlan struct {
	RepoURL      string       `json:"repo_url"`
	ServerName   string       `json:"server_name"`
	ServerType   string       `json:"server_type"`
	Prerequisites []InstallStep `json:"prerequisites"`
	InstallSteps  []InstallStep `json:"install_steps"`
	RunCommand   RunSpec      `json:"run_command"`
	EnvVars      []EnvVarSpec `json:"env_vars"`
	MCPConfig    MCPConfigSpec `json:"mcp_config"`
	Confidence   float64      `json:"confidence"`
	Notes        string       `json:"notes"`
}

type InstallStep struct {
	Command     string   `json:"command"`
	Description string   `json:"description"`
	Elevated    bool     `json:"elevated"`
	Platforms   []string `json:"platforms"`
	Optional    bool     `json:"optional"`
	WorkingDir  string   `json:"working_dir"`
}

type RunSpec struct {
	Command   string            `json:"command"`
	Args      []string          `json:"args"`
	Env       map[string]string `json:"env"`
	Transport string            `json:"transport"`
	Port      int               `json:"port,omitempty"`
}

type EnvVarSpec struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Required    bool   `json:"required"`
	Secret      bool   `json:"secret"`
	Example     string `json:"example"`
}

type MCPConfigSpec struct {
	Command string            `json:"command"`
	Args    []string          `json:"args"`
	Env     map[string]string `json:"env"`
	Type    string            `json:"type,omitempty"`
	URL     string            `json:"url,omitempty"`
}
