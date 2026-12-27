// Package inference — allow-list check for README-driven MCP install plans (S-1/15, spec C5.4).
//
// The plan (InstallationPlan) comes from an LLM and is not trusted. CheckPlan decides, before
// anything runs, whether every command and environment setting is allowed. Nothing here executes
// a command: it only tokenizes, checks and returns a decision with reasons. Execution stays in the caller.
//
// Rules (T-664 v4, SUP 14:08 and OQ-1203 B):
//   - npx, uvx: run a package by registry name (optional @version) only. Only boolean options before
//     the package (runnerBoolFlags); no inline-code or
//     package-selecting flags, no scheme-like or path-like arguments.
//   - python, python3: exactly "-m <dotted module> [args]". No other python flag, no -c.
//   - node: exactly "node <script.js|.mjs|.cjs> [args]", script inside the server folder, no node flags.
//   - Environment names are compared upper-cased; code-loading and tool-config families are denied.
package inference

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

// DefaultAllowedBinaries is the command allow-list. Each entry has its own argument rules (checkArgv).
var DefaultAllowedBinaries = map[string]bool{
	"npx":     true,
	"uvx":     true,
	"python":  true,
	"python3": true,
	"node":    true,
}

// DefaultAllowedTransports are the MCP transports a run spec may use.
var DefaultAllowedTransports = map[string]bool{"stdio": true, "http": true, "sse": true}

// shellMeta rejects shell syntax. Plans are argv lists, never shell strings.
var shellMeta = regexp.MustCompile("[;&|<>$`(){}\\\\\"'\\n\\r*?~]")

// dangerousLong are long options that run code, load code, or pick another program (npx/uvx).
// A long option is refused when its name equals one of these or is a prefix of one (abbreviations).
var dangerousLong = []string{"eval", "print", "call", "package", "command", "exec", "from", "with", "require", "import", "loader", "experimental-loader", "inspect"}

// dangerousShort are single letters that, inside a short-flag cluster of npx/uvx, mean "run code",
// "another package" or "another interpreter": c (call), e (eval), m (module), p (package/python).
var dangerousShort = "cemp"

// deniedEnvExact are variables that change how a loaded program starts, which code it loads, or
// where tool configuration is read from. Names are compared upper-cased.
var deniedEnvExact = map[string]bool{
	"PATH": true, "PATHEXT": true, "COMSPEC": true, "IFS": true, "BASH_ENV": true, "ENV": true,
	"HOME": true, "USERPROFILE": true,
	"NODE_OPTIONS": true, "NODE_PATH": true,
	"PYTHONSTARTUP": true, "PYTHONPATH": true, "PYTHONHOME": true, "PYTHONINSPECT": true,
	"PERL5OPT": true, "RUBYOPT": true,
	"LD_PRELOAD": true, "LD_LIBRARY_PATH": true, "LD_AUDIT": true,
	"JAVA_TOOL_OPTIONS": true, "_JAVA_OPTIONS": true, "JDK_JAVA_OPTIONS": true,
}

// deniedEnvPrefixes refuse whole families (upper-cased names): dynamic loader, Python, Node, Perl,
// Ruby startup settings, uv interpreter/config redirects, npm config (incl. NPM_CONFIG_SCRIPT_SHELL),
// XDG config/data directories, git (GIT_SSH_COMMAND, GIT_CONFIG_GLOBAL, GIT_EXEC_PATH) and pip config.
var deniedEnvPrefixes = []string{"LD_", "DYLD_", "BASH_FUNC_", "PYTHON", "NODE_", "PERL", "RUBY", "UV_", "NPM_CONFIG_", "XDG_", "GIT_", "PIP_"}

// runnerBoolFlags are the only npx/uvx options allowed before the package name. Every other option
// (--userconfig, --cache, --script-shell, --prefix, ...) takes a value or changes where code comes
// from, so it is refused, with or without "=".
var runnerBoolFlags = map[string]bool{
	"-y": true, "--yes": true, "-q": true, "--quiet": true, "-v": true, "--verbose": true,
	"-h": true, "--help": true, "--no-install": true, "--isolated": true, "--refresh": true,
}

var envNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)

// envValueMeta refuses shell syntax, control characters and NUL in environment values.
var envValueMeta = regexp.MustCompile("[;&|<>$`(){}\\\\\"'\\n\\r\\x00*?~]")

// registryNameRE: a package name from a registry, optionally scoped, with an optional @version.
var registryNameRE = regexp.MustCompile(`^(@[A-Za-z0-9][A-Za-z0-9._-]*/)?[A-Za-z0-9][A-Za-z0-9._-]*(@[A-Za-z0-9][A-Za-z0-9._+-]*)?$`)

// schemeRE matches a scheme-like "name:" prefix (github:, gist:, file:, git+https:, and Windows drive "C:").
var schemeRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*:`)

// pyModuleRE: a dotted Python module name (no leading, trailing or doubled dots).
var pyModuleRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(\.[A-Za-z_][A-Za-z0-9_]*)*$`)

// Policy is the allow-list configuration. Zero value is not usable; use DefaultPolicy.
type Policy struct {
	Binaries   map[string]bool
	Transports map[string]bool
	// PortMin/PortMax bound run ports when Transport is http or sse. 0 means "no port".
	PortMin, PortMax int
}

// DefaultPolicy returns the stock allow-list.
func DefaultPolicy() Policy {
	return Policy{Binaries: DefaultAllowedBinaries, Transports: DefaultAllowedTransports, PortMin: 1024, PortMax: 65535}
}

// StepDecision is the verdict for one command or one environment setting.
type StepDecision struct {
	Index   int      // position in the combined prerequisites+install list (run and env use -1)
	Kind    string   // "prerequisite", "install", "run", "env"
	Argv    []string // tokenized argv, empty when refused before tokenizing
	Allowed bool
	Skipped bool // step is for another platform: not run, not a refusal
	Reasons []string
}

// Decision is the verdict for a whole plan.
type Decision struct {
	Allowed bool
	Steps   []StepDecision
}

// Refusals returns the reasons of every refused step, for the user-facing message.
func (d Decision) Refusals() []string {
	var out []string
	for _, s := range d.Steps {
		if s.Allowed {
			continue
		}
		for _, r := range s.Reasons {
			out = append(out, fmt.Sprintf("%s[%d] %q: %s", s.Kind, s.Index, strings.Join(s.Argv, " "), r))
		}
	}
	return out
}

// CheckPlan validates a plan against the policy. serverDir is the per-server directory;
// every working_dir and every node script in the plan must stay inside it.
func CheckPlan(plan *InstallationPlan, serverDir string, p Policy) Decision {
	d := Decision{Allowed: true}
	if plan == nil {
		return Decision{Allowed: false, Steps: []StepDecision{{Index: -1, Kind: "plan", Allowed: false, Reasons: []string{"no plan"}}}}
	}

	idx := 0
	for _, st := range plan.Prerequisites {
		d.add(checkStep(idx, "prerequisite", st, serverDir, p))
		idx++
	}
	for _, st := range plan.InstallSteps {
		d.add(checkStep(idx, "install", st, serverDir, p))
		idx++
	}

	d.add(checkRun(plan, serverDir, p))

	for _, ev := range plan.EnvVars {
		d.add(checkEnvName(ev.Name))
	}
	d.add(checkEnvMap("run", plan.RunCommand.Env))
	d.add(checkEnvMap("mcp_config", plan.MCPConfig.Env))
	return d
}

func (d *Decision) add(s StepDecision) {
	if !s.Allowed {
		d.Allowed = false
	}
	d.Steps = append(d.Steps, s)
}

func checkStep(i int, kind string, st InstallStep, serverDir string, p Policy) StepDecision {
	sd := StepDecision{Index: i, Kind: kind}
	if st.Elevated {
		sd.Reasons = append(sd.Reasons, "elevated steps are refused: MCP installs run without root")
	}
	if !platformOK(st.Platforms) {
		// Skipped, not refused: the step is for another platform and is not run.
		sd.Skipped = true
		sd.Allowed = true
		return sd
	}
	// base is the directory the command runs in: the server folder, or its working_dir when that is valid.
	base := serverDir
	if r := checkWorkDir(st.WorkingDir, serverDir); r != "" {
		sd.Reasons = append(sd.Reasons, r)
	} else if st.WorkingDir != "" {
		base = filepath.Join(serverDir, st.WorkingDir)
	}
	argv, reasons := checkArgv(st.Command, base, serverDir, p)
	sd.Argv = argv
	sd.Reasons = append(sd.Reasons, reasons...)
	sd.Allowed = len(sd.Reasons) == 0
	return sd
}

func checkRun(plan *InstallationPlan, serverDir string, p Policy) StepDecision {
	sd := StepDecision{Index: -1, Kind: "run"}
	if plan.RunCommand.Command == "" {
		sd.Reasons = append(sd.Reasons, "run command is empty")
	} else {
		argv := append([]string{plan.RunCommand.Command}, plan.RunCommand.Args...)
		parsed, reasons := checkArgv(strings.Join(argv, " "), serverDir, serverDir, p)
		sd.Argv = parsed
		sd.Reasons = append(sd.Reasons, reasons...)
	}
	if !p.Transports[plan.RunCommand.Transport] {
		sd.Reasons = append(sd.Reasons, fmt.Sprintf("transport %q is not allowed", plan.RunCommand.Transport))
	}
	if plan.RunCommand.Transport == "http" || plan.RunCommand.Transport == "sse" {
		if plan.RunCommand.Port != 0 && (plan.RunCommand.Port < p.PortMin || plan.RunCommand.Port > p.PortMax) {
			sd.Reasons = append(sd.Reasons, fmt.Sprintf("port %d outside %d-%d", plan.RunCommand.Port, p.PortMin, p.PortMax))
		}
	}
	sd.Allowed = len(sd.Reasons) == 0
	return sd
}

// checkEnvMap checks every name and value of an environment map.
func checkEnvMap(where string, env map[string]string) StepDecision {
	sd := StepDecision{Index: -1, Kind: "env"}
	for k, v := range env {
		if r := envNameReason(k); r != "" {
			sd.Reasons = append(sd.Reasons, fmt.Sprintf("%s env %q: %s", where, k, r))
		}
		if envValueMeta.MatchString(v) {
			sd.Reasons = append(sd.Reasons, fmt.Sprintf("%s env %q: shell or control characters in value", where, k))
		}
	}
	sd.Allowed = len(sd.Reasons) == 0
	return sd
}

// checkEnvName checks one declared env var name (EnvVars list).
func checkEnvName(name string) StepDecision {
	sd := StepDecision{Index: -1, Kind: "env"}
	if r := envNameReason(name); r != "" {
		sd.Reasons = append(sd.Reasons, fmt.Sprintf("declared env %q: %s", name, r))
	}
	sd.Allowed = len(sd.Reasons) == 0
	return sd
}

// envNameReason returns "" for an allowed environment variable name, else the reason.
// The name is compared upper-cased, so "path" and "PATH" are the same on every platform.
func envNameReason(name string) string {
	if !envNameRE.MatchString(name) {
		return "invalid env var name"
	}
	up := strings.ToUpper(name)
	if deniedEnvExact[up] {
		return "denied env var (changes what code runs)"
	}
	for _, pre := range deniedEnvPrefixes {
		if strings.HasPrefix(up, pre) {
			return "denied env var family " + pre + "*"
		}
	}
	return ""
}

// checkArgv tokenizes a command string and enforces the allow-list and the per-binary argument rules.
// It refuses shell syntax instead of interpreting it, so no shell is ever involved.
// base is the directory the command runs in; serverDir is the per-server folder.
func checkArgv(command, base, serverDir string, p Policy) ([]string, []string) {
	cmd := strings.TrimSpace(command)
	if cmd == "" {
		return nil, []string{"empty command"}
	}
	if shellMeta.MatchString(cmd) {
		return nil, []string{"shell syntax is refused; plans must be plain argv"}
	}
	argv := strings.Fields(cmd)
	bin := argv[0]
	if filepath.Base(bin) != bin {
		return argv, []string{"command must be a bare name from the allow-list, not a path"}
	}
	if !p.Binaries[bin] {
		return argv, []string{fmt.Sprintf("command %q is not on the allow-list", bin)}
	}
	var reasons []string
	switch bin {
	case "npx", "uvx":
		reasons = checkRunnerArgs(argv[1:])
	case "python", "python3":
		reasons = checkPythonArgs(argv[1:])
	case "node":
		reasons = checkNodeArgs(argv[1:], base, serverDir)
	}
	return argv, reasons
}

// checkRunnerArgs: npx and uvx take flags and one package by registry name.
func checkRunnerArgs(args []string) []string {
	var r []string
	pkg := ""
	seenPkg := false
	for _, a := range args {
		if s := flagReason(a); s != "" {
			r = append(r, s)
		}
		if strings.Contains(a, "://") {
			r = append(r, "URL arguments are refused; install by package name")
		}
		if schemeRE.MatchString(a) {
			r = append(r, fmt.Sprintf("scheme-like argument %q is refused; install by registry name", a))
		}
		if pathLike(a) {
			r = append(r, fmt.Sprintf("path-like argument %q is refused; install by registry name", a))
		}
		if !seenPkg && strings.HasPrefix(a, "-") {
			// Option before the package: only the boolean allow-list passes (value-taking options refused).
			if !runnerBoolFlags[a] {
				r = append(r, fmt.Sprintf("npx/uvx option %q is not on the allow-list (boolean options only)", a))
			}
			continue
		}
		if !seenPkg {
			seenPkg = true
			pkg = a
		}
	}
	if pkg != "" && !registryNameRE.MatchString(pkg) {
		r = append(r, fmt.Sprintf("package name %q is not a registry name", pkg))
	}
	return r
}

// checkPythonArgs: exactly "-m <module> [args]". No other flag, no -c, no -X, no -i.
func checkPythonArgs(args []string) []string {
	if len(args) < 2 || args[0] != "-m" {
		return []string{`python must be exactly "python -m <module> [args]"; -c and every other python flag are refused`}
	}
	if !pyModuleRE.MatchString(args[1]) {
		return []string{fmt.Sprintf("module name %q is not a dotted identifier", args[1])}
	}
	return plainArgReasons(args[2:])
}

// checkNodeArgs: exactly "node <script> [args]". The script is a .js/.mjs/.cjs file inside the server folder.
// Every node flag is refused, because a flag comes before the script and only the script is allowed.
func checkNodeArgs(args []string, base, serverDir string) []string {
	if len(args) == 0 {
		return []string{"node must run a script file inside the server folder"}
	}
	target := args[0]
	if strings.HasPrefix(target, "-") {
		return []string{fmt.Sprintf("node flag %q is refused; the first argument must be a script file", target)}
	}
	var r []string
	switch strings.ToLower(filepath.Ext(target)) {
	case ".js", ".mjs", ".cjs":
	default:
		r = append(r, "node script must end in .js, .mjs or .cjs")
	}
	if s := scriptInsideReason(target, base, serverDir); s != "" {
		r = append(r, s)
	}
	return append(r, plainArgReasons(args[1:])...)
}

// scriptInsideReason requires a relative script path that resolves inside the server folder,
// with no symlink leaving it. A path that does not exist yet (created by an install step) is
// checked lexically here; the runtime must re-check it before it runs.
func scriptInsideReason(target, base, serverDir string) string {
	if filepath.IsAbs(target) || strings.HasPrefix(target, `\`) {
		return "script path must be relative to the server folder"
	}
	if schemeRE.MatchString(target) {
		return "scheme-like script path is refused"
	}
	root := filepath.Clean(serverDir)
	joined := filepath.Clean(filepath.Join(base, target))
	if !insideDir(joined, root) {
		return "script path escapes the server folder"
	}
	if _, err := os.Lstat(joined); err == nil {
		resolved, err := filepath.EvalSymlinks(joined)
		if err != nil {
			return "script path cannot be resolved (broken or looping symlink)"
		}
		rootResolved, err := filepath.EvalSymlinks(root)
		if err != nil {
			rootResolved = root
		}
		if !insideDir(resolved, rootResolved) {
			return "script symlink escapes the server folder"
		}
	}
	return ""
}

// plainArgReasons: arguments after the target keep the URL and scheme refusal.
func plainArgReasons(args []string) []string {
	var r []string
	for _, a := range args {
		if strings.Contains(a, "://") {
			r = append(r, "URL arguments are refused; install by package name")
		}
		if schemeRE.MatchString(a) {
			r = append(r, fmt.Sprintf("scheme-like argument %q is refused", a))
		}
	}
	return r
}

// pathLike reports an argument that names a filesystem path rather than a registry name.
func pathLike(a string) bool {
	if a == "." || a == ".." || strings.HasPrefix(a, "/") || strings.HasPrefix(a, `\`) {
		return true
	}
	for _, pre := range []string{"./", "../", `.\`, `..\`} {
		if strings.HasPrefix(a, pre) {
			return true
		}
	}
	return false
}

// flagReason parses one argument. Long options are matched by name (before any "="), including
// abbreviations. Short-flag clusters are scanned letter by letter, so "-yc" and "-Ic" are caught.
func flagReason(arg string) string {
	switch {
	case strings.HasPrefix(arg, "--"):
		name := strings.TrimPrefix(arg, "--")
		if i := strings.IndexByte(name, '='); i >= 0 {
			name = name[:i]
		}
		name = strings.ToLower(name)
		if name == "" {
			return ""
		}
		for _, d := range dangerousLong {
			if name == d || strings.HasPrefix(d, name) {
				return fmt.Sprintf("code-loading or package-selecting flag %q is refused", arg)
			}
		}
	case len(arg) >= 2 && arg[0] == '-':
		for _, c := range arg[1:] {
			if strings.ContainsRune(dangerousShort, c) {
				return fmt.Sprintf("code-loading or package-selecting flag %q is refused", arg)
			}
		}
	}
	return ""
}

// insideDir reports whether path p is root or below it. Both must be cleaned.
func insideDir(p, root string) bool {
	return p == root || strings.HasPrefix(p, root+string(filepath.Separator))
}

// checkWorkDir requires a relative path that stays inside the per-server directory.
func checkWorkDir(wd, serverDir string) string {
	if wd == "" {
		return ""
	}
	if filepath.IsAbs(wd) {
		return "working_dir must be relative to the server directory"
	}
	if !insideDir(filepath.Clean(filepath.Join(serverDir, wd)), filepath.Clean(serverDir)) {
		return "working_dir escapes the server directory"
	}
	// Lexical check passed; resolve symlinks so a link inside the folder cannot point outside it.
	// A working_dir that does not exist yet is left to the lexical check (the install creates it).
	if real, err := filepath.EvalSymlinks(filepath.Join(serverDir, wd)); err == nil {
		if root, rerr := filepath.EvalSymlinks(serverDir); rerr == nil && !insideDir(filepath.Clean(real), filepath.Clean(root)) {
			return "working_dir escapes the server directory (symlink)"
		}
	}
	return ""
}

// platformGOOS is the running OS; a var so tests can override it.
var platformGOOS = runtime.GOOS

func platformOK(list []string) bool {
	if len(list) == 0 {
		return true
	}
	for _, p := range list {
		if p == platformGOOS {
			return true
		}
	}
	return false
}
