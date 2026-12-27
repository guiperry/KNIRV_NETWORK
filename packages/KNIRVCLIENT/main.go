// Package main implements the KNIRV desktop client. The client opens its
// desktop surface first and keeps KNIRVSERVER image installation as an
// entitlement-gated, optional action.
//
// It pulls the selected official KNIRVSERVER Docker image and manages the full
// container lifecycle. eBPF-based features (XDP filtering, LSM sandboxing,
// NexusGuardian) run inside Docker Desktop's Linux VM at the container network
// boundary.
//
// Usage:
//
//	knirvserver [command] [flags]
//
// Commands:
//
//	install    Pull the image and start KNIRVSERVER (default when no command given)
//	update     Pull the latest image and restart the container
//	start      Start a previously stopped container
//	stop       Stop the running container (data is preserved)
//	status     Print container and service health information
//	uninstall  Stop and remove the container; pass --remove-image to also delete the image
//	version    Print installer version and exit
//
// Flags (global):
//
//	--edition    Server edition: pro or enterprise
//	--image      Docker Hub image  (overrides edition image selection)
//	--tag        Image tag          (default: latest)
//	--port       Host port for the KNIRV API gateway (default: 8090)
//	--data-dir   Host directory for persistent node data (default: OS-specific)
//	--privileged Run container in fully privileged mode instead of targeted --cap-add
//	--quiet      Suppress progress output; only errors are printed (skips GUI)
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"knirv-installer/internal/modelbridge"
	"knirv-installer/internal/services"
)

// ---------------------------------------------------------------------------
// Build-time metadata (injected by -ldflags)
// ---------------------------------------------------------------------------

var (
	Version   = "dev"
	BuildTime = "unknown"
	GitCommit = "unknown"
)

// ---------------------------------------------------------------------------
// Defaults
// ---------------------------------------------------------------------------

const (
	// Pro and Enterprise editions are published as distinct tags on the same
	// knirvcorp/knirvserver Docker Hub repository (there is no separate
	// per-edition repo), mirroring container_deployer's default --hub-tag
	// scheme.
	defaultImage           = "knirvcorp/knirvserver"
	defaultProImage        = "knirvcorp/knirvserver"
	defaultEnterpriseImage = "knirvcorp/knirvserver"
	defaultTag             = "latest"
	defaultProTag          = "debian-latest"
	defaultEnterpriseTag   = "kali-latest"
	containerName          = "knirvserver"
	dataVolumeName         = "knirvserver-data"

	// Container ports (internal).
	// 8080 — KNIRVGATEWAY public-facing HTTP
	// 8082 — internal backend API
	// 8089 — internal service bus / admin
	// 8090 — wrapper API gateway
	// 4001 — P2P transport (TCP + UDP)
	// 9090 — Prometheus metrics
	portGateway = "8090"
	portPublic  = "8080"
	portBackend = "8082"
	portAdmin   = "8089"
	portP2P     = "4001"
	portMetrics = "9090"

	healthPath    = "/health"
	healthTimeout = 120 * time.Second
	pollInterval  = 2 * time.Second
	readyLogLine  = "Starting KNIRV-SERVER on 0.0.0.0:8090"
	serverCommand = "/app/knirv-server"

	// Docker Desktop start wait
	dockerStartTimeout = 90 * time.Second
)

// ---------------------------------------------------------------------------
// Global flags (parsed once in main)
// ---------------------------------------------------------------------------

var (
	flagImage       string
	flagTag         string
	flagPort        string
	flagDataDir     string
	flagPrivileged  bool
	flagQuiet       bool
	flagRemoveImage bool   // uninstall only
	flagMode        string // local or cloud
	flagEnv         string // production or testnet
	flagEdition     string // pro or enterprise

	flagImageExplicit bool
	flagTagExplicit   bool

	// Cloud (SSH remote deploy) target. sshPassword is never exposed as a
	// flag — it is prompted for interactively (masked) or read from
	// KNIRV_SSH_PASSWORD, matching how bootKeyPassword is handled.
	flagSSHHost string
	flagSSHPort string
	flagSSHUser string
	sshPassword string
)

// ---------------------------------------------------------------------------
// Entry point
// ---------------------------------------------------------------------------

func main() {
	// Pull out the sub-command before flag.Parse() so flags after the command
	// are parsed correctly.
	args := os.Args[1:]
	// Opening the client must never pull or start a server image implicitly.
	// The optional installer is available only through the explicit install
	// command (or the equivalent desktop action).
	cmd := "desktop"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd = args[0]
		args = args[1:]
	}

	fs := flag.NewFlagSet("knirv-client", flag.ExitOnError)
	fs.StringVar(&flagImage, "image", defaultImage, "Docker Hub image name")
	fs.StringVar(&flagTag, "tag", defaultTag, "Image tag to pull and run")
	fs.StringVar(&flagPort, "port", portGateway, "Host port to expose the KNIRV gateway on")
	fs.StringVar(&flagDataDir, "data-dir", defaultDataDir(), "Host directory for persistent node data (mounted at /var/lib/knirvserver)")
	fs.BoolVar(&flagPrivileged, "privileged", false, "Run container with --privileged instead of targeted capabilities")
	fs.BoolVar(&flagQuiet, "quiet", false, "Suppress progress output and skip GUI (errors only)")
	fs.BoolVar(&flagRemoveImage, "remove-image", false, "Also remove the Docker image when uninstalling")
	fs.StringVar(&flagMode, "mode", "", "Deployment mode: local or cloud (interactive if not set)")
	fs.StringVar(&flagEnv, "env", "", "Environment: production or testnet (interactive if not set)")
	fs.StringVar(&flagEdition, "edition", "", "Server edition: pro or enterprise (interactive if not set)")
	fs.StringVar(&flagSSHHost, "ssh-host", "", "Cloud mode: remote host to deploy to (interactive if not set)")
	fs.StringVar(&flagSSHPort, "ssh-port", "22", "Cloud mode: remote SSH port")
	fs.StringVar(&flagSSHUser, "ssh-user", "", "Cloud mode: remote SSH username (interactive if not set)")
	fs.Usage = usage
	_ = fs.Parse(args)
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "image":
			flagImageExplicit = true
		case "tag":
			flagTagExplicit = true
		}
	})

	switch cmd {
	case "desktop", "monitor":
		launchGUI(mainInstallerRuntime{})
	case "install":
		requireServerInstallEntitlement()
		runInstall()
	case "install-worker":
		requireServerInstallEntitlement()
		runInstallWorker()
	case "update":
		requireServerInstallEntitlement()
		runUpdate()
	case "start":
		requireServerInstallEntitlement()
		runStart()
	case "stop":
		runStop()
	case "status":
		runStatus()
	case "uninstall":
		runUninstall()
	case "version":
		printVersion()
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q — run with no arguments for help\n", cmd)
		usage()
		os.Exit(1)
	}
}

// ---------------------------------------------------------------------------
// Commands
// ---------------------------------------------------------------------------

func runInstall() {
	promptServerEdition()
	promptDeploymentConfig()

	// Cloud deployment happens entirely over SSH against a remote host, so it
	// needs none of the local-privilege machinery below (that's only for
	// installing/running Docker on *this* machine).
	if flagMode == "cloud" {
		runCloudDeploy()
		return
	}

	if runningAsSudoWorker() {
		runInstallWorker()
		return
	}

	if canRunInstallDirectly() {
		runInstallWorker()
		if err := launchGUIMonitorFromCurrentUser(); err != nil {
			warn("Failed to launch GUI monitor: %v", err)
		}
		return
	}

	if err := runInstallWorkerAsPrivilegedChild(); err != nil {
		fatal("Could not start privileged installer: %v", err)
	}
	if err := launchGUIMonitorFromCurrentUser(); err != nil {
		warn("Failed to launch GUI monitor: %v", err)
	}
}

// promptDeploymentConfig interactively asks the operator to choose a
// deployment mode (local or cloud) and environment (production or testnet)
// when those values have not already been provided via --mode / --env flags.
func promptDeploymentConfig() {
	if flagMode == "" {
		fmt.Println()
		fmt.Println(colored(colorCyan, "  Select deployment mode:"))
		fmt.Println("    1. Local (run server on this machine, GUI monitor shown)")
		fmt.Println("    2. Cloud (deploy to a remote server over SSH, no GUI)")
		fmt.Print("  Enter your choice (1 or 2): ")
		reader := bufio.NewReader(os.Stdin)
		line, _ := reader.ReadString('\n')
		line = strings.TrimSpace(line)
		switch line {
		case "2":
			flagMode = "cloud"
		default:
			flagMode = "local"
		}
		info("Deployment mode: %s", flagMode)
	}
	if flagMode != "local" && flagMode != "cloud" {
		fatal("Invalid deployment mode: %s (must be 'local' or 'cloud')", flagMode)
	}

	if flagEnv == "" {
		fmt.Println()
		fmt.Println(colored(colorCyan, "  Select environment:"))
		fmt.Println("    1. Production (mainnet)")
		fmt.Println("    2. Testnet")
		fmt.Print("  Enter your choice (1 or 2): ")
		reader := bufio.NewReader(os.Stdin)
		line, _ := reader.ReadString('\n')
		line = strings.TrimSpace(line)
		switch line {
		case "2":
			flagEnv = "testnet"
		default:
			flagEnv = "production"
		}
		info("Environment: %s", flagEnv)
	}
	if flagEnv != "production" && flagEnv != "testnet" {
		fatal("Invalid environment: %s (must be 'production' or 'testnet')", flagEnv)
	}
}

func runInstallWorker() {
	promptServerEdition()
	promptDeploymentConfig()
	if flagMode == "cloud" {
		runCloudDeploy()
		return
	}

	printBanner()

	step("Checking Docker installation")
	if err := checkDockerInstalled(); err != nil {
		printDockerInstallGuide()
		fatal("Docker not found: %v", err)
	}
	ok("Docker found")

	step("Checking Docker is running")
	if err := waitForDocker(5 * time.Second); err != nil {
		step("Docker is not running — attempting to start Docker Desktop")
		if startErr := startDockerDesktop(); startErr != nil {
			warn("Could not launch Docker Desktop automatically: %v", startErr)
			fmt.Println("  Please open Docker Desktop manually and re-run the installer.")
			os.Exit(1)
		}
		step("Waiting for Docker to become available")
		if err := waitForDocker(dockerStartTimeout); err != nil {
			fatal("Docker did not start within %s: %v", dockerStartTimeout, err)
		}
	}
	ok("Docker is running")

	if flagDataDir == "" {
		flagDataDir = defaultDataDir()
	}
	if flagDataDir == "" {
		fatal("Could not determine a persistent data directory")
	}
	if abs, err := filepath.Abs(flagDataDir); err == nil {
		flagDataDir = abs
	}
	if err := os.MkdirAll(flagDataDir, 0o755); err != nil {
		fatal("Could not create data directory %s: %v", flagDataDir, err)
	}
	savePersistedDataDir(flagDataDir)

	stageBootKeys()

	step("Checking for node identity key")
	if err := ensureNodeKey(flagDataDir); err != nil {
		fatal("Node key setup failed: %v", err)
	}

	// Prompt once a root.key or boot.key has actually landed in the config
	// directory — regardless of whether stageBootKeys' host search found it
	// (env var override, ~/.knirvserver/keys, /etc/knirv-server, ...) or
	// ensureNodeKey's broader fallback did (beside the installer binary,
	// the invocation cwd, or a manually entered path). Gating on
	// rootKeyStaged/bootKeyStaged alone missed keys ensureNodeKey finds
	// that stageBootKeys' narrower search doesn't look for, so the
	// password was silently never asked for and never passed to the
	// container.
	configDir := filepath.Join(flagDataDir, "config")
	if stagedNodeKeyPresent(configDir, "root.key") || stagedNodeKeyPresent(configDir, "boot.key") {
		promptBootKeyPassword()
	}

	imageRef := imageRef()
	step("Refreshing image %s", imageRef)
	if err := pullImage(imageRef); err != nil {
		fatal("Image pull failed: %v", err)
	}
	ok("Image is up to date")

	if containerExists() {
		step("Removing existing container")
		_ = dockerSilent("stop", containerName)
		_ = dockerSilent("rm", containerName)
	}

	step("Starting KNIRVSERVER container")
	if err := startContainer(imageRef); err != nil {
		fatal("Could not start container: %v\n  Run with --privileged if eBPF capability errors appear in logs.", err)
	}

	step("Waiting for health check (up to %s)", healthTimeout)
	healthURL := fmt.Sprintf("http://localhost:%s%s", flagPort, healthPath)
	if err := waitForHealth(healthURL, healthTimeout); err != nil {
		warn("Health check did not succeed within %s — the container may still be initialising.", healthTimeout)
		warn("Check logs with: docker logs %s", containerName)
	} else {
		ok("KNIRVSERVER is healthy")
	}

	// Stream initialisation logs until the server announces readiness, then
	// hand off to the GUI monitor.
	if err := streamContainerLogsUntilReady(readyLogLine); err != nil {
		warn("Log stream ended before readiness marker was observed: %v", err)
	}
	printSuccessBox("localhost")
}

// promptServerEdition asks which published server image should be pulled when
// the caller has not provided an explicit --image. Pro maps to the Debian
// image; Enterprise maps to the Kali image.
func promptServerEdition() {
	if flagImageExplicit {
		if flagEdition == "" {
			info("Using explicit image: %s", imageRef())
		}
		return
	}

	if flagEdition == "" {
		if flagQuiet || !stdinInteractive() {
			flagEdition = "pro"
			info("Server edition: pro (default for non-interactive install)")
		} else {
			fmt.Println()
			fmt.Println(colored(colorCyan, "  Select server edition to download:"))
			fmt.Println("    1. Pro (Debian latest)")
			fmt.Println("    2. Enterprise (Kali latest)")
			fmt.Print("  Enter your choice (1 or 2): ")
			reader := bufio.NewReader(os.Stdin)
			line, _ := reader.ReadString('\n')
			line = strings.TrimSpace(line)
			switch strings.ToLower(line) {
			case "2", "enterprise", "kali":
				flagEdition = "enterprise"
			default:
				flagEdition = "pro"
			}
		}
	}

	var editionTag string
	switch strings.ToLower(strings.TrimSpace(flagEdition)) {
	case "pro", "debian", "1":
		flagEdition = "pro"
		flagImage = defaultProImage
		editionTag = defaultProTag
	case "enterprise", "kali", "2":
		flagEdition = "enterprise"
		flagImage = defaultEnterpriseImage
		editionTag = defaultEnterpriseTag
	default:
		fatal("Invalid server edition: %s (must be 'pro' or 'enterprise')", flagEdition)
	}

	if !flagTagExplicit {
		flagTag = editionTag
	}
	info("Server edition: %s (%s)", flagEdition, imageRef())
}

func stdinInteractive() bool {
	if info, err := os.Stdin.Stat(); err == nil {
		return (info.Mode() & os.ModeCharDevice) != 0
	}
	return false
}

func runInstallWorkerAsPrivilegedChild() error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("could not determine installer executable: %w", err)
	}

	innerArgs := []string{exe, "install-worker"}
	innerArgs = append(innerArgs, forwardedArgs()...)
	// Forward deployment mode and environment to the child process
	innerArgs = append(innerArgs, "--mode", flagMode, "--env", flagEnv)
	innerArgs = append(innerArgs, "--edition", flagEdition, "--image", flagImage, "--tag", flagTag)

	sudoArgs := []string{}
	if envArgs := rootElevationEnvArgs(); len(envArgs) > 0 {
		sudoArgs = append(sudoArgs, "env")
		sudoArgs = append(sudoArgs, envArgs...)
	}
	sudoArgs = append(sudoArgs, innerArgs...)

	cmd := exec.Command("sudo", sudoArgs...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Stdin = os.Stdin
	return cmd.Run()
}

func runningAsSudoWorker() bool {
	if runtime.GOOS == "windows" {
		return false
	}
	return os.Getuid() == 0 && os.Getenv("SUDO_USER") != ""
}

func canRunInstallDirectly() bool {
	switch runtime.GOOS {
	case "windows":
		return isWindowsAdmin()
	case "linux":
		return os.Getuid() == 0 || inDockerGroup()
	case "darwin":
		return os.Getuid() == 0
	default:
		return false
	}
}

func launchGUIMonitorFromCurrentUser() error {
	if flagQuiet {
		return nil
	}
	if !desktopSessionAvailable() {
		return fmt.Errorf("no graphical desktop session detected")
	}
	if shouldSpawnGUIMonitorChild() {
		// Running under sudo: re-exec as the original desktop user so the
		// window can attach to the display server.
		info("Launching GUI monitor as desktop user %s", os.Getenv("SUDO_USER"))
		return spawnGUIMonitorChild()
	}
	info("Launching GUI monitor")
	return spawnDetachedMonitor()
}

// spawnDetachedMonitor re-execs the installer as "monitor" in a new session
// so that closing the TUI terminal does not deliver SIGHUP to the GUI process.
func spawnDetachedMonitor() error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("could not determine installer executable: %w", err)
	}
	cmd := exec.Command(exe, monitorChildArgs()...)
	// nil Stdin/Stdout/Stderr → os.DevNull; the GUI opens its own window.
	services.DetachProc(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

func forwardedArgs() []string {
	args := os.Args[1:]
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		args = args[1:]
	}
	return args
}

func desktopSessionAvailable() bool {
	if runtime.GOOS == "windows" {
		return true
	}
	return os.Getenv("DISPLAY") != "" || os.Getenv("WAYLAND_DISPLAY") != ""
}

func runUpdate() {
	ensurePrivileged()
	promptServerEdition()

	step("Pulling latest image %s", imageRef())
	if err := pullImage(imageRef()); err != nil {
		fatal("Pull failed: %v", err)
	}
	ok("Image updated")

	if !containerExists() {
		info("No existing container found — running install")
		runInstall()
		return
	}

	step("Restarting container with new image")
	_ = dockerSilent("stop", containerName)
	_ = dockerSilent("rm", containerName)
	if err := startContainer(imageRef()); err != nil {
		fatal("Could not restart container: %v", err)
	}
	savePersistedDataDir(flagDataDir)

	healthURL := fmt.Sprintf("http://localhost:%s%s", flagPort, healthPath)
	step("Waiting for health check")
	if err := waitForHealth(healthURL, healthTimeout); err != nil {
		warn("Health check timed out — check: docker logs %s", containerName)
	} else {
		ok("KNIRVSERVER updated and running")
	}

	streamContainerLogs()
}

func runStart() {
	if !containerExists() {
		fatal("No KNIRVSERVER container found. Run 'install' first.")
	}
	if containerRunning() {
		info("KNIRVSERVER is already running")
		streamContainerLogs()
		return
	}

	step("Starting container")
	if err := dockerSilent("start", containerName); err != nil {
		fatal("docker start failed: %v", err)
	}
	ok("KNIRVSERVER started")
	streamContainerLogs()
}

func runStop() {
	if !containerRunning() {
		info("KNIRVSERVER is not running")
		return
	}

	step("Stopping container")
	if err := dockerSilent("stop", containerName); err != nil {
		fatal("docker stop failed: %v", err)
	}
	ok("KNIRVSERVER stopped (data volume preserved)")
}

func runStatus() {
	if !containerExists() {
		fmt.Println("status: not installed")
		os.Exit(0)
	}

	out, err := dockerOutput("inspect", "--format",
		`{"id":"{{.Id}}","status":"{{.State.Status}}","started":"{{.State.StartedAt}}","image":"{{.Config.Image}}"}`,
		containerName)
	if err != nil {
		fatal("docker inspect failed: %v", err)
	}

	var cinfo struct {
		ID      string `json:"id"`
		Status  string `json:"status"`
		Started string `json:"started"`
		Image   string `json:"image"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &cinfo); err != nil {
		fmt.Println(out)
		return
	}

	fmt.Printf("container : %s\n", containerName)
	fmt.Printf("id        : %s\n", cinfo.ID[:12])
	fmt.Printf("image     : %s\n", cinfo.Image)
	fmt.Printf("status    : %s\n", cinfo.Status)
	fmt.Printf("started   : %s\n", cinfo.Started)

	healthURL := fmt.Sprintf("http://localhost:%s%s", flagPort, healthPath)
	resp, err := http.Get(healthURL) //nolint:gosec
	if err == nil {
		defer resp.Body.Close()
		fmt.Printf("health    : %s\n", http.StatusText(resp.StatusCode))
	} else {
		fmt.Printf("health    : unreachable (%v)\n", err)
	}

	fmt.Printf("\nGateway   : http://localhost:%s\n", portPublic)
	fmt.Printf("API       : http://localhost:%s\n", portGateway)
	fmt.Printf("Backend   : http://localhost:%s\n", portBackend)
	fmt.Printf("Logs      : docker logs -f %s\n", containerName)
}

func runUninstall() {
	if containerRunning() {
		step("Stopping container")
		_ = dockerSilent("stop", containerName)
	}
	if containerExists() {
		step("Removing container")
		_ = dockerSilent("rm", containerName)
		ok("Container removed")
	} else {
		info("No container to remove")
	}

	if flagRemoveImage {
		step("Removing image %s", imageRef())
		_ = dockerSilent("rmi", imageRef())
		ok("Image removed")
	} else {
		info("Image retained (pass --remove-image to delete it)")
	}

	if flagDataDir != "" {
		info("Host data directory %q has been preserved.", flagDataDir)
		info("  Remove manually with: rm -rf %s", flagDataDir)
	} else {
		info("Data volume %q has been preserved. Remove manually with:", dataVolumeName)
		info("  docker volume rm %s", dataVolumeName)
	}
}

func printVersion() {
	fmt.Printf("knirvserver %s\n", Version)
	fmt.Printf("  built   : %s\n", BuildTime)
	fmt.Printf("  commit  : %s\n", GitCommit)
	fmt.Printf("  go      : %s\n", runtime.Version())
	fmt.Printf("  os/arch : %s/%s\n", runtime.GOOS, runtime.GOARCH)
}

// ---------------------------------------------------------------------------
// Privilege escalation
// ---------------------------------------------------------------------------

// ensurePrivileged verifies the process has the rights needed to manage
// Docker containers. On Linux/macOS this means running as root (or in the
// docker group). On Windows it means running as Administrator. If not
// elevated, the process re-launches itself with the appropriate escalation
// mechanism and exits.
func ensurePrivileged() {
	switch runtime.GOOS {
	case "linux", "darwin":
		if os.Getuid() == 0 {
			return // already root
		}
		// Check docker group membership as an alternative to root on Linux.
		if runtime.GOOS == "linux" && inDockerGroup() {
			return
		}
		promptSudo()
	case "windows":
		if isWindowsAdmin() {
			return
		}
		promptWindowsUAC()
	}
}

// inDockerGroup returns true when the current user is a member of the
// "docker" Unix group (Linux-only; allows non-root docker access).
func inDockerGroup() bool {
	out, err := exec.Command("id", "-Gn").Output()
	if err != nil {
		return false
	}
	for _, g := range strings.Fields(string(out)) {
		if g == "docker" {
			return true
		}
	}
	return false
}

// promptSudo re-executes the current process under sudo on Linux/macOS.
func promptSudo() {
	fmt.Fprintf(os.Stderr, "%s Administrator privileges are required to manage Docker containers.\n",
		colored(colorYellow, "⚠"))
	fmt.Fprintf(os.Stderr, "  Re-launching with sudo…\n\n")

	exe, err := os.Executable()
	if err != nil {
		fatal("could not determine installer executable: %v", err)
	}

	args := append([]string{exe}, os.Args[1:]...)
	cmdArgs := []string{}
	if envArgs := rootElevationEnvArgs(); len(envArgs) > 0 {
		cmdArgs = append(cmdArgs, "env")
		cmdArgs = append(cmdArgs, envArgs...)
	}
	cmdArgs = append(cmdArgs, args...)

	cmd := exec.Command("sudo", cmdArgs...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		fatal("sudo elevation failed: %v", err)
	}
	os.Exit(0)
}

// isWindowsAdmin reports whether the current process has Windows Administrator
// privileges by attempting to open a handle to the raw physical disk —
// an operation that requires elevation.
func isWindowsAdmin() bool {
	f, err := os.Open("\\\\.\\PHYSICALDRIVE0")
	if err == nil {
		f.Close()
		return true
	}
	return false
}

// promptWindowsUAC re-launches the executable with the "runas" ShellExecute
// verb, which triggers the Windows UAC elevation prompt.
func promptWindowsUAC() {
	fmt.Fprintf(os.Stderr, "%s Administrator privileges are required.\n",
		colored(colorYellow, "⚠"))
	fmt.Fprintf(os.Stderr, "  Requesting elevation via Windows UAC…\n\n")

	exe, err := os.Executable()
	if err != nil {
		fatal("could not determine executable path: %v", err)
	}
	// Escape the argument list for PowerShell.
	psArgs := strings.Join(os.Args[1:], " ")
	cmd := exec.Command("powershell", "-NoProfile", "-NonInteractive",
		"Start-Process",
		"-FilePath", fmt.Sprintf("'%s'", exe),
		"-ArgumentList", fmt.Sprintf("'%s'", psArgs),
		"-Verb", "RunAs",
		"-Wait",
	)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		fatal("UAC elevation failed: %v", err)
	}
	os.Exit(0)
}

// ---------------------------------------------------------------------------
// Log streaming
// ---------------------------------------------------------------------------

// streamContainerLogsUntilReady attaches to the running container and pipes
// its stdout to the terminal until a readiness marker is observed.
// This is the TUI-only startup path.
func streamContainerLogsUntilReady(marker string) error {
	if !containerRunning() {
		return nil
	}

	if flagQuiet {
		return nil
	}

	fmt.Printf("\n%s Streaming container logs until readiness:\n",
		colored(colorBlue, "→"))
	fmt.Println(colored(colorGray, "%s", strings.Repeat("─", 60)))

	cmd := exec.Command("docker", "logs", "--follow", "--timestamps", containerName)
	// Combine stdout and stderr into one pipe so the scanner sees log lines
	// regardless of which stream the container uses for its readiness message.
	pr, pw := io.Pipe()
	cmd.Stdout = pw
	cmd.Stderr = pw

	if err := cmd.Start(); err != nil {
		_ = pw.Close()
		_ = pr.Close()
		return err
	}

	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		_ = pw.Close() // unblocks scanner when the process exits
		close(done)
	}()
	defer func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		select {
		case <-done:
		default:
		}
	}()

	scanner := bufio.NewScanner(pr)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)

	readySeen := false
	for scanner.Scan() {
		line := scanner.Text()
		fmt.Println(line)
		if shouldStopInstallLogStream(line, marker) {
			readySeen = true
			break
		}
	}

	if err := scanner.Err(); err != nil {
		return err
	}
	if !readySeen {
		return fmt.Errorf("readiness marker %q not observed", marker)
	}
	return nil
}

// shouldStopInstallLogStream reports whether a log line indicates the server
// has reached the ready state expected by the TUI.
func shouldStopInstallLogStream(line, marker string) bool {
	return strings.Contains(line, marker)
}

// streamContainerLogs attaches to the running container and pipes its
// combined stdout/stderr to the terminal for ongoing monitoring. If the GUI
// is available, it takes over the monitoring view.
func streamContainerLogs() {
	if !containerRunning() {
		return
	}

	if !flagQuiet {
		fmt.Printf("\n%s Streaming container logs (Ctrl-C to detach, container keeps running):\n",
			colored(colorBlue, "→"))
		fmt.Println(colored(colorGray, "%s", strings.Repeat("─", 60)))
	}

	if guiAvailable(mainInstallerRuntime{}) {
		if err := startGUIMonitor(); err != nil {
			warn("Failed to launch GUI monitor: %v", err)
		} else {
			return
		}
	}

	// Headless: pipe docker logs directly to the terminal.
	cmd := exec.Command("docker", "logs", "--follow", "--timestamps", containerName)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	// Ignore SIGINT — let the user Ctrl-C; the container keeps running.
	_ = cmd.Run()
}

// startGUIMonitor opens the GUI directly when possible. If the installer was
// re-launched via sudo on Unix-like systems, it spawns a child process under the
// original desktop user so the window can attach to the display server.
func startGUIMonitor() error {
	if flagQuiet {
		return nil
	}
	if shouldSpawnGUIMonitorChild() {
		info("Launching GUI monitor as desktop user %s", os.Getenv("SUDO_USER"))
		return spawnGUIMonitorChild()
	}
	info("Launching GUI monitor")
	return spawnDetachedMonitor()
}

func shouldSpawnGUIMonitorChild() bool {
	if runtime.GOOS == "windows" {
		return false
	}
	return os.Getenv("SUDO_USER") != ""
}

func monitorChildArgs() []string {
	args := os.Args[1:]
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		args = args[1:]
	}
	out := make([]string, 0, len(args)+1)
	out = append(out, "monitor")
	out = append(out, args...)
	return out
}

func spawnGUIMonitorChild() error {
	sudoUser := os.Getenv("SUDO_USER")
	if sudoUser == "" {
		return fmt.Errorf("SUDO_USER is not set")
	}

	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("could not determine installer executable: %w", err)
	}

	args := []string{"-u", sudoUser, "env"}
	args = append(args, desktopSessionEnvArgs()...)
	args = append(args, exe)
	args = append(args, monitorChildArgs()...)
	cmd := exec.Command("sudo", args...)
	services.DetachProc(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() {
		if err := cmd.Wait(); err != nil {
			warn("GUI monitor exited: %v", err)
		}
	}()
	info("GUI monitor child process started")
	return nil
}

// desktopSessionEnvArgs returns environment assignments that help GUI tools
// attach to the original desktop session after sudo elevation.
func desktopSessionEnvArgs() []string {
	keys := []string{
		"DISPLAY",
		"WAYLAND_DISPLAY",
		"XAUTHORITY",
		"XDG_RUNTIME_DIR",
		"DBUS_SESSION_BUS_ADDRESS",
	}

	args := make([]string, 0, len(keys))
	for _, key := range keys {
		if value := os.Getenv(key); value != "" {
			args = append(args, key+"="+value)
		}
	}
	return args
}

// rootElevationEnvArgs returns the environment assignments to forward when
// re-exec'ing via sudo to become root (promptSudo,
// runInstallWorkerAsPrivilegedChild). Beyond the desktop-session variables,
// this preserves HOME from the invoking user: plain "sudo" resets HOME to
// root's home directory (/root, or /var/root on macOS) by default, which
// silently redirects every os.UserHomeDir()-based path — including
// defaultDataDir's macOS default and keys.go's key-search locations — into
// root's profile instead of the actual operator's, even though those paths
// are documented (and intended) to live under the invoking user's home.
func rootElevationEnvArgs() []string {
	args := desktopSessionEnvArgs()
	if home := os.Getenv("HOME"); home != "" {
		args = append(args, "HOME="+home)
	}
	return args
}

// ---------------------------------------------------------------------------
// Docker helpers
// ---------------------------------------------------------------------------

// checkDockerInstalled verifies the docker CLI is on PATH.
func checkDockerInstalled() error {
	_, err := exec.LookPath("docker")
	if err != nil {
		return errors.New("'docker' binary not found on PATH")
	}
	return nil
}

// waitForDocker polls "docker info" until it succeeds or deadline expires.
func waitForDocker(timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if err := dockerSilent("info"); err == nil {
			return nil
		}
		time.Sleep(pollInterval)
	}
	return fmt.Errorf("docker not ready after %s", timeout)
}

// startDockerDesktop attempts to launch Docker Desktop using platform-specific methods.
func startDockerDesktop() error {
	switch runtime.GOOS {
	case "darwin":
		return exec.Command("open", "-a", "Docker").Run()
	case "windows":
		dockerExe := filepath.Join(os.Getenv("ProgramFiles"), "Docker", "Docker", "Docker Desktop.exe")
		if _, err := os.Stat(dockerExe); err != nil {
			dockerExe = filepath.Join(os.Getenv("ProgramFiles(x86)"), "Docker", "Docker", "Docker Desktop.exe")
		}
		return exec.Command(dockerExe).Start()
	case "linux":
		if err := exec.Command("systemctl", "start", "docker").Run(); err != nil {
			return exec.Command("service", "docker", "start").Run()
		}
		return nil
	}
	return fmt.Errorf("unsupported platform: %s", runtime.GOOS)
}

// imageRef returns the full image:tag reference.
func imageRef() string {
	return flagImage + ":" + flagTag
}

// pullImage streams "docker pull" to stdout so the user sees progress.
func pullImage(ref string) error {
	cmd := exec.Command("docker", "pull", ref)
	if !flagQuiet {
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
	}
	return cmd.Run()
}

// containerExists checks whether a container named containerName exists (any state).
func containerExists() bool {
	out, err := dockerOutput("ps", "-aq", "--filter", "name=^"+containerName+"$")
	return err == nil && strings.TrimSpace(out) != ""
}

// containerRunning checks whether the container is in the "running" state.
func containerRunning() bool {
	out, err := dockerOutput("ps", "-q", "--filter", "name=^"+containerName+"$")
	return err == nil && strings.TrimSpace(out) != ""
}

// startContainer creates and starts the KNIRVSERVER container.
func startContainer(ref string) error {
	if err := ensurePublishedPortsFree(); err != nil {
		return err
	}

	args, err := dockerRunArgs(ref)
	if err != nil {
		return err
	}

	if !flagQuiet {
		info("docker %s", strings.Join(args, " "))
	}

	cmd := exec.Command("docker", args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

// dockerRunArgs assembles the docker run invocation used by install/update.
func dockerRunArgs(ref string) ([]string, error) {
	args := []string{
		"run",
		"--detach",
		"--name", containerName,
		"--restart", "unless-stopped",
		// Ports — must match containerfile-kali.j2 EXPOSE declarations.
		"--publish", portPublic + ":" + portPublic,
		"--publish", flagPort + ":" + portGateway,
		"--publish", portBackend + ":" + portBackend,
		"--publish", portAdmin + ":" + portAdmin,
		"--publish", portP2P + ":" + portP2P,
		"--publish", portP2P + ":" + portP2P + "/udp",
		"--publish", portMetrics + ":" + portMetrics,
	}

	// eBPF capabilities.
	if flagPrivileged {
		args = append(args, "--privileged")
	} else {
		args = append(args,
			"--cap-add", "NET_ADMIN",
			"--cap-add", "BPF",
			"--cap-add", "SYS_PTRACE",
			"--cap-add", "PERFMON",
			"--cap-add", "NET_RAW",
			"--security-opt", "seccomp=unconfined",
		)
	}

	// Data volume — a Docker-managed named volume only if the caller
	// explicitly opted out of a host directory with --data-dir="".
	var keysDir string
	if flagDataDir != "" {
		if err := os.MkdirAll(flagDataDir, 0o755); err != nil {
			return nil, fmt.Errorf("could not create data directory %s: %w", flagDataDir, err)
		}
		abs, err := filepath.Abs(flagDataDir)
		if err != nil {
			return nil, err
		}
		// Record the resolved absolute path back onto the flag so callers
		// (runUpdate) can persist the exact directory actually mounted.
		flagDataDir = abs
		args = append(args, "--volume", abs+":/var/lib/knirvserver")
		keysDir = filepath.Join(abs, keyStageDirName)
		// Separate, read-only mount for the node identity key: the
		// container only ever needs to read it, and containerKeyStageMount
		// must match backend_server/internal/config.CanonicalRootKeyPath.
		args = append(args, "--volume", keysDir+":"+containerKeyStageMount+":ro")
	} else {
		args = append(args, "--volume", dataVolumeName+":/var/lib/knirvserver")
		// No host directory is mounted, so there's nothing to bind-mount the
		// key from either — the container starts with no node identity key
		// and runs in restricted mode until a host data dir is configured.
		keysDir = stagedKeysDir
	}

	// Boot key decryption password, collected by promptBootKeyPassword.
	// root.key uses ORACLE_KEY_PASSWORD, boot.key uses BOOT_KEY_PASSWORD —
	// a node only ever has one of the two keys, so setting both is
	// harmless; only the relevant one is read. Gated on what's actually
	// staged on disk rather than rootKeyStaged/bootKeyStaged alone, since
	// those only reflect stageBootKeys' narrower host search and miss keys
	// ensureNodeKey found some other way (beside the installer binary, the
	// invocation cwd, or manual entry).
	if bootKeyPassword != "" {
		if stagedNodeKeyPresent(keysDir, "root.key") {
			args = append(args, "-e", "ORACLE_KEY_PASSWORD="+bootKeyPassword)
		}
		if stagedNodeKeyPresent(keysDir, "boot.key") {
			args = append(args, "-e", "BOOT_KEY_PASSWORD="+bootKeyPassword)
		}
	}

	// Container entrypoint arguments.
	// Testnet is the default runtime mode. Production requires the explicit
	// -prod flag so the image boots with the mainnet configuration.
	args = append(args, ref, serverCommand)
	if flagEnv == "production" {
		args = append(args, "-prod")
	}

	return args, nil
}

// portConflict is a host port that another process already listens on.
type portConflict struct {
	Port string
	PIDs []int
}

func (c portConflict) String() string {
	return fmt.Sprintf("port %s (PID(s) %s)", c.Port, joinInts(c.PIDs))
}

// publishedPortConflicts reports every host port in ports that another process
// already listens on, with the holder PIDs. It never stops a holder (S-1 C2.4):
// the installer reports the conflict and leaves the holder running.
func publishedPortConflicts(ports []string) ([]portConflict, error) {
	seen := make(map[string]struct{}, len(ports))
	var conflicts []portConflict
	for _, port := range ports {
		if port == "" {
			continue
		}
		if _, ok := seen[port]; ok {
			continue
		}
		seen[port] = struct{}{}

		pids, err := pidsListeningOnPort(port)
		if err != nil {
			return nil, fmt.Errorf("could not inspect host port %s: %w", port, err)
		}
		if len(pids) > 0 {
			conflicts = append(conflicts, portConflict{Port: port, PIDs: pids})
		}
	}
	return conflicts, nil
}

// ensurePublishedPortsFree fails the KNIRVSERVER start when a host port that
// docker run needs is already held by another process. The holder is not
// stopped. The message says what the user can change: --port moves only the
// gateway port; the other published ports are fixed (S-1 C2.4).
func ensurePublishedPortsFree() error {
	hostPorts := []string{
		portPublic,
		flagPort,
		portBackend,
		portAdmin,
		portP2P,
		portMetrics,
	}

	conflicts, err := publishedPortConflicts(hostPorts)
	if err != nil {
		return err
	}
	if len(conflicts) == 0 {
		return nil
	}
	return fmt.Errorf("%s", portConflictMessage(conflicts, flagPort))
}

// portConflictMessage explains a start blocked by busy published ports. Only
// the gateway port (gatewayPort, set by --port) can be moved; the others are
// fixed and must be freed.
func portConflictMessage(conflicts []portConflict, gatewayPort string) string {
	names := make([]string, 0, len(conflicts))
	var fixed []string
	gatewayBusy := false
	for _, c := range conflicts {
		names = append(names, c.String())
		if c.Port == gatewayPort {
			gatewayBusy = true
		} else {
			fixed = append(fixed, c.Port)
		}
	}

	msg := fmt.Sprintf("KNIRVSERVER cannot start: %s already in use. The installer does not stop other processes; stop the process holding the port and retry.", strings.Join(names, ", "))
	if gatewayBusy {
		msg += fmt.Sprintf(" The gateway port %s can also be moved with --port.", gatewayPort)
	}
	if len(fixed) > 0 {
		msg += fmt.Sprintf(" --port does not change port(s) %s; those must be freed.", strings.Join(fixed, ", "))
	}
	return msg
}

// pidsListeningOnPort returns the process IDs holding a TCP or UDP socket on
// the given host port.
func pidsListeningOnPort(port string) ([]int, error) {
	switch runtime.GOOS {
	case "windows":
		return windowsPIDsListeningOnPort(port)
	default:
		return unixPIDsListeningOnPort(port)
	}
}

func unixPIDsListeningOnPort(port string) ([]int, error) {
	pidSet := map[int]struct{}{}
	hasInspector := false

	if _, err := exec.LookPath("lsof"); err == nil {
		hasInspector = true
		if err := collectPIDsFromLsof(pidSet, "-t", "-iTCP:"+port, "-sTCP:LISTEN"); err != nil {
			return nil, err
		}
		if err := collectPIDsFromLsof(pidSet, "-t", "-iUDP:"+port); err != nil {
			return nil, err
		}
	}

	if _, err := exec.LookPath("ss"); err == nil {
		hasInspector = true
		if err := collectPIDsFromSS(pidSet, "-H", "-ltnp", "sport = :"+port); err != nil {
			return nil, err
		}
		if err := collectPIDsFromSS(pidSet, "-H", "-lunp", "sport = :"+port); err != nil {
			return nil, err
		}
	}

	if !hasInspector {
		return nil, fmt.Errorf("neither 'lsof' nor 'ss' is available on PATH")
	}

	return intsFromSet(pidSet), nil
}

func collectPIDsFromLsof(pidSet map[int]struct{}, args ...string) error {
	out, err := exec.Command("lsof", args...).Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok && exitErr.ExitCode() == 1 {
			return nil
		}
		return err
	}
	for _, line := range strings.Fields(string(out)) {
		pid, convErr := strconv.Atoi(strings.TrimSpace(line))
		if convErr != nil {
			continue
		}
		pidSet[pid] = struct{}{}
	}
	return nil
}

var ssPIDPattern = regexp.MustCompile(`pid=(\d+)`)

func collectPIDsFromSS(pidSet map[int]struct{}, args ...string) error {
	out, err := exec.Command("ss", args...).Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok && exitErr.ExitCode() == 1 {
			return nil
		}
		return err
	}

	matches := ssPIDPattern.FindAllStringSubmatch(string(out), -1)
	for _, match := range matches {
		if len(match) < 2 {
			continue
		}
		pid, convErr := strconv.Atoi(match[1])
		if convErr != nil {
			continue
		}
		pidSet[pid] = struct{}{}
	}
	return nil
}

func windowsPIDsListeningOnPort(port string) ([]int, error) {
	script := fmt.Sprintf(`
$pids = @()
$pids += Get-NetTCPConnection -State Listen -LocalPort %s -ErrorAction SilentlyContinue | Select-Object -ExpandProperty OwningProcess
$pids += Get-NetUDPEndpoint -LocalPort %s -ErrorAction SilentlyContinue | Select-Object -ExpandProperty OwningProcess
$pids | Where-Object { $_ -ne $null } | Sort-Object -Unique
`, port, port)

	out, err := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command", script).Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok && exitErr.ExitCode() == 1 && len(strings.TrimSpace(string(out))) == 0 {
			return nil, nil
		}
		return nil, err
	}

	pidSet := map[int]struct{}{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		pid, convErr := strconv.Atoi(line)
		if convErr != nil {
			continue
		}
		pidSet[pid] = struct{}{}
	}

	return intsFromSet(pidSet), nil
}

func intsFromSet(set map[int]struct{}) []int {
	out := make([]int, 0, len(set))
	for pid := range set {
		out = append(out, pid)
	}
	sort.Ints(out)
	return out
}

func joinInts(values []int) string {
	parts := make([]string, 0, len(values))
	for _, value := range values {
		parts = append(parts, strconv.Itoa(value))
	}
	return strings.Join(parts, ", ")
}

// waitForHealth polls the given URL until it returns HTTP 200 or deadline passes.
func waitForHealth(url string, timeout time.Duration) error {
	client := &http.Client{Timeout: 5 * time.Second}
	deadline := time.Now().Add(timeout)
	dots := 0
	for time.Now().Before(deadline) {
		resp, err := client.Get(url) //nolint:gosec
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				if dots > 0 && !flagQuiet {
					fmt.Println()
				}
				return nil
			}
		}
		if !flagQuiet {
			fmt.Print(".")
			dots++
			if dots%60 == 0 {
				fmt.Println()
			}
		}
		time.Sleep(pollInterval)
	}
	if dots > 0 && !flagQuiet {
		fmt.Println()
	}
	return fmt.Errorf("health check at %s did not return 200 within %s", url, timeout)
}

// dockerSilent runs a docker sub-command, discarding all output.
func dockerSilent(args ...string) error {
	cmd := exec.Command("docker", args...)
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	return cmd.Run()
}

// dockerOutput runs a docker sub-command and returns its trimmed stdout.
func dockerOutput(args ...string) (string, error) {
	out, err := exec.Command("docker", args...).Output()
	return strings.TrimSpace(string(out)), err
}

// ---------------------------------------------------------------------------
// Platform helpers
// ---------------------------------------------------------------------------

// defaultDataDir returns an appropriate persistent-data directory for the
// host OS. A data directory chosen on a previous run (recorded in the
// installer state file — see loadPersistedDataDir) always takes precedence,
// so that "update", "stop", "start", and "uninstall" keep operating on the
// same host directory an earlier "install --data-dir ..." set up, even
// though each command is a fresh process with no memory of prior flags.
func defaultDataDir() string {
	if persisted := loadPersistedDataDir(); persisted != "" {
		return persisted
	}
	switch runtime.GOOS {
	case "darwin":
		home, _ := os.UserHomeDir()
		return filepath.Join(home, "Library", "Application Support", "knirvserver")
	case "windows":
		appData := os.Getenv("LOCALAPPDATA")
		if appData == "" {
			appData = filepath.Join(os.Getenv("USERPROFILE"), "AppData", "Local")
		}
		return filepath.Join(appData, "knirvserver")
	case "linux":
		// /var/lib is only writable by root. Being in the "docker" group
		// (which canRunInstallDirectly treats as sufficient privilege to
		// skip sudo — see README's Privilege Escalation table) grants
		// access to the Docker socket, not the filesystem, so a non-root
		// docker-group user must get a directory they actually own.
		if os.Getuid() == 0 {
			return "/var/lib/knirvserver"
		}
		return linuxUserDataDir()
	default:
		return "/var/lib/knirvserver"
	}
}

// linuxUserDataDir returns a per-user, XDG-compliant data directory for
// non-root Linux installs, mirroring the fallback KNIRVSERVER itself uses
// when it can't write to /var/lib/knirvserver (see getAppDataDir in
// KNIRV_CORP/packages/server/full_source/main.go).
func linuxUserDataDir() string {
	if xdg := strings.TrimSpace(os.Getenv("XDG_DATA_HOME")); xdg != "" {
		return filepath.Join(xdg, "knirvserver")
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "/var/lib/knirvserver"
	}
	return filepath.Join(home, ".local", "share", "knirvserver")
}

// ---------------------------------------------------------------------------
// Installer state — remembers the resolved data directory across separate
// invocations (install, update, stop, start, uninstall) so a custom
// --data-dir, or a privilege-dependent default, isn't silently recomputed
// differently on a later command.
// ---------------------------------------------------------------------------

type installerState struct {
	DataDir string `json:"dataDir"`
}

// stateFilePath returns where the installer's small persisted-state JSON
// file lives. Root installs (whether logged in as root or elevated via
// sudo) share a system-wide location so any root invocation sees the same
// state; non-root installs use the current user's config directory.
func stateFilePath() string {
	if runtime.GOOS != "windows" && os.Getuid() == 0 {
		return "/etc/knirvserver/installer-state.json"
	}
	configDir, err := os.UserConfigDir()
	if err != nil || configDir == "" {
		return ""
	}
	return filepath.Join(configDir, "knirvserver", "installer-state.json")
}

func loadPersistedDataDir() string {
	path := stateFilePath()
	if path == "" {
		return ""
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var state installerState
	if err := json.Unmarshal(data, &state); err != nil {
		return ""
	}
	return strings.TrimSpace(state.DataDir)
}

// savePersistedDataDir records the resolved data directory so later
// commands default to the same host path. Best-effort: a failure here
// should never block install/update, so errors are silently ignored.
func savePersistedDataDir(dataDir string) {
	path := stateFilePath()
	if path == "" || dataDir == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	data, err := json.MarshalIndent(installerState{DataDir: dataDir}, "", "  ")
	if err != nil {
		return
	}
	_ = os.WriteFile(path, data, 0o644)
}

// keyStageDirName is the hidden subdirectory of the host data directory that
// gets bind-mounted to containerKeyStageMount. Named ".key" (not "config")
// so it doesn't turn up in a casual `ls` of the data directory — a
// discoverability speed bump, not a substitute for the tight permissions
// applied below or the AES encryption already on the file's contents.
const keyStageDirName = ".key"

// containerKeyStageMount is the fixed, single location inside the container
// where KNIRVSERVER looks for its node identity key (see
// backend_server/internal/config.CanonicalRootKeyPath — must stay in sync).
// Since the container runs as root, os.UserConfigDir() there resolves to
// /root/.config, so this must match "/root/.config/knirv-server/.key".
const containerKeyStageMount = "/root/.config/knirv-server/.key"

// ensureNodeKey checks the data directory for a recognised node identity key
// (root.key, enterprise.key, or boot.key). If none is found there, it
// searches beside the installer binary and in the installer's invocation
// cwd — the expected place an operator drops the key before running
// `install` — and stages a copy into the hidden key directory, then removes
// the original from wherever it was found so it doesn't linger next to the
// installer. If none is found anywhere, it prompts the operator via the TUI
// for a path instead.
//
// Key placement (host):      <dataDir>/.key/root.key       — root / oracle node
//
//	<dataDir>/.key/enterprise.key  — enterprise operator node
//	<dataDir>/.key/boot.key        — bootnode / network seed node
//
// dockerRunArgs bind-mounts <dataDir>/.key to containerKeyStageMount
// (read-only) in addition to the main <dataDir>:/var/lib/knirvserver mount.
// KNIRVSERVER will automatically load whichever key type is present there
// on first boot.
func ensureNodeKey(dataDir string) error {
	keyStageDir := filepath.Join(dataDir, keyStageDirName)
	if err := os.MkdirAll(keyStageDir, 0o700); err != nil {
		return fmt.Errorf("could not create key directory %s: %w", keyStageDir, err)
	}

	knownKeys := []string{"root.key", "enterprise.key", "boot.key"}

	for _, name := range knownKeys {
		if _, err := os.Stat(filepath.Join(keyStageDir, name)); err == nil {
			ok("Found %s in the key directory — node identity is set", name)
			return nil
		}
	}

	// Build the list of directories to scan: the binary's own directory first,
	// then the working directory the installer was invoked from. This covers
	// both "key placed next to the installer binary" and "key placed in the
	// shell's cwd at invocation time".
	searchDirs := []string{}
	if exe, err := os.Executable(); err == nil {
		// Follow any symlink so we get the real binary location.
		if real, err := filepath.EvalSymlinks(exe); err == nil {
			exe = real
		}
		searchDirs = append(searchDirs, filepath.Dir(exe))
	}
	if cwd, err := os.Getwd(); err == nil {
		searchDirs = append(searchDirs, cwd)
	}

	for _, dir := range searchDirs {
		for _, name := range knownKeys {
			src := filepath.Join(dir, name)
			if _, err := os.Stat(src); err == nil {
				dest := filepath.Join(keyStageDir, name)
				data, readErr := os.ReadFile(src)
				if readErr != nil {
					return fmt.Errorf("could not read %s: %w", name, readErr)
				}
				if writeErr := os.WriteFile(dest, data, 0o600); writeErr != nil {
					return fmt.Errorf("could not copy %s to key directory: %w", name, writeErr)
				}
				// Remove the source now that it's safely staged, so it
				// doesn't linger next to the installer binary or in its
				// invocation cwd where a general user might stumble onto it.
				if removeErr := os.Remove(src); removeErr != nil {
					warn("Staged %s to %s but could not remove the original at %s: %v", name, dest, src, removeErr)
				} else {
					ok("Found %s in %s — staged to %s and removed the original", name, dir, dest)
				}
				return nil
			}
		}
	}

	// No key found anywhere — ask the operator to provide one.
	fmt.Println()
	fmt.Println(colored(colorYellow, "  ⚠  No node identity key found in the data directory or installer directory."))
	fmt.Println()
	fmt.Println("  KNIRVSERVER requires one of the following key files to activate its node identity:")
	fmt.Println("    • root.key       — root / oracle node (highest privileges)")
	fmt.Println("    • enterprise.key — enterprise operator node")
	fmt.Println("    • boot.key       — bootnode / network seed node")
	fmt.Println()
	fmt.Println("  Without a key the server starts in restricted mode (no oracle, no root routes).")
	fmt.Println()
	fmt.Print("  Enter the full path to your key file (or press Enter to skip): ")

	reader := bufio.NewReader(os.Stdin)
	line, err := reader.ReadString('\n')
	if err != nil {
		return fmt.Errorf("could not read key path: %w", err)
	}
	line = strings.TrimSpace(line)

	if line == "" {
		warn("No key provided — KNIRVSERVER will start in restricted mode")
		return nil
	}

	// Resolve to absolute path and verify the file exists.
	src, err := filepath.Abs(line)
	if err != nil {
		return fmt.Errorf("invalid path %q: %w", line, err)
	}
	if _, err := os.Stat(src); err != nil {
		return fmt.Errorf("key file not found at %q: %w", src, err)
	}

	// Determine the destination key name from the source filename. This path
	// was typed by the operator (not auto-discovered beside the installer),
	// so unlike the auto-discovery branch above, the source is left in place
	// rather than removed — deleting a file at an arbitrary operator-typed
	// path without being asked would be surprising.
	baseName := filepath.Base(src)
	destName := canonicalNodeKeyName(baseName)
	dest := filepath.Join(keyStageDir, destName)

	// Copy the key file.
	data, err := os.ReadFile(src)
	if err != nil {
		return fmt.Errorf("could not read key file: %w", err)
	}
	if err := os.WriteFile(dest, data, 0o600); err != nil {
		return fmt.Errorf("could not write key to key directory: %w", err)
	}

	ok("Copied %s → %s", baseName, dest)
	return nil
}

func canonicalNodeKeyName(name string) string {
	return strings.ToLower(name)
}

// stagedNodeKeyPresent reports whether the given key filename (e.g.
// "root.key" or "boot.key") exists directly inside keysDir. It's the single
// source of truth for "does the container actually have this key to
// decrypt" — used both to decide whether to prompt for the boot key
// password and, in dockerRunArgs, to decide which *_KEY_PASSWORD env var(s)
// to pass into the container — rather than trusting rootKeyStaged/
// bootKeyStaged, which only reflect stageBootKeys' own narrower host search
// and can be false even though ensureNodeKey staged the key some other way.
func stagedNodeKeyPresent(keysDir, name string) bool {
	if keysDir == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(keysDir, name))
	return err == nil
}

func printDockerInstallGuide() {
	fmt.Fprintln(os.Stderr, "")
	switch runtime.GOOS {
	case "darwin":
		fmt.Fprintln(os.Stderr, "  Docker Desktop for macOS is required.")
		fmt.Fprintln(os.Stderr, "  Download: https://www.docker.com/products/docker-desktop/")
		fmt.Fprintln(os.Stderr, "  Apple Silicon (M1/M2/M3/M4): choose the Apple Chip download.")
	case "windows":
		fmt.Fprintln(os.Stderr, "  Docker Desktop for Windows is required.")
		fmt.Fprintln(os.Stderr, "  Download: https://www.docker.com/products/docker-desktop/")
		fmt.Fprintln(os.Stderr, "  Ensure WSL2 is enabled (recommended backend).")
	default:
		fmt.Fprintln(os.Stderr, "  Install Docker Engine: https://docs.docker.com/engine/install/")
	}
	fmt.Fprintln(os.Stderr, "")
}

// ---------------------------------------------------------------------------
// Terminal output
// ---------------------------------------------------------------------------

const (
	colorReset  = "\033[0m"
	colorGreen  = "\033[0;32m"
	colorYellow = "\033[1;33m"
	colorBlue   = "\033[0;34m"
	colorRed    = "\033[0;31m"
	colorGray   = "\033[0;37m"
	colorCyan   = "\033[0;36m"
)

func colored(color, format string, a ...any) string {
	if runtime.GOOS == "windows" {
		return fmt.Sprintf(format, a...)
	}
	return color + fmt.Sprintf(format, a...) + colorReset
}

func step(format string, a ...any) {
	if flagQuiet {
		return
	}
	fmt.Printf("%s %s\n", colored(colorBlue, "→"), fmt.Sprintf(format, a...))
}

func ok(format string, a ...any) {
	if flagQuiet {
		return
	}
	fmt.Printf("%s %s\n", colored(colorGreen, "✓"), fmt.Sprintf(format, a...))
}

func info(format string, a ...any) {
	if flagQuiet {
		return
	}
	fmt.Printf("%s %s\n", colored(colorGray, "·"), fmt.Sprintf(format, a...))
}

func warn(format string, a ...any) {
	fmt.Fprintf(os.Stderr, "%s %s\n", colored(colorYellow, "⚠"), fmt.Sprintf(format, a...))
}

func fatal(format string, a ...any) {
	fmt.Fprintf(os.Stderr, "%s %s\n", colored(colorRed, "✗"), fmt.Sprintf(format, a...))
	os.Exit(1)
}

// ---------------------------------------------------------------------------
// Banner with animated SERVER block
// ---------------------------------------------------------------------------

// knirvLines is the KNIRV logo as a static block (printed in full first).
var knirvLines = []string{
	"  ██╗  ██╗███╗  ██╗██╗██████╗ ██╗   ██╗",
	"  ██║ ██╔╝████╗ ██║██║██╔══██╗██║   ██║",
	"  █████╔╝ ██╔██╗██║██║██████╔╝██║   ██║",
	"  ██╔═██╗ ██║╚████║██║██╔══██╗╚██╗ ██╔╝",
	"  ██║  ██╗██║  ███║██║██║  ██║ ╚████╔╝ ",
	"  ╚═╝  ╚═╝╚═╝  ╚══╝╚═╝╚═╝  ╚═╝  ╚═══╝ ",
}

// serverLines is the SERVER word in block letters — animated below KNIRV.
var serverLines = []string{
	"  ███████╗███████╗██████╗ ██╗   ██╗███████╗██████╗ ",
	"  ██╔════╝██╔════╝██╔══██╗██║   ██║██╔════╝██╔══██╗",
	"  ███████╗█████╗  ██████╔╝██║   ██║█████╗  ██████╔╝",
	"  ╚════██║██╔══╝  ██╔══██╗╚██╗ ██╔╝██╔══╝  ██╔══██╗",
	"  ███████║███████╗██║  ██║ ╚████╔╝ ███████╗██║  ██║",
	"  ╚══════╝╚══════╝╚═╝  ╚═╝  ╚═══╝ ╚══════╝╚═╝  ╚═╝",
}

func printBanner() {
	if flagQuiet {
		return
	}

	fmt.Println()

	// ── KNIRV block: printed all at once in blue ──────────────────────────
	for _, line := range knirvLines {
		fmt.Println(colored(colorBlue, "%s", line))
	}

	// ── SERVER block: animated line-by-line, char-by-char in cyan ─────────
	// Each character of each line is printed with a short delay producing a
	// left-to-right scan effect on each row.
	for _, line := range serverLines {
		runes := []rune(line)
		for j, ch := range runes {
			fmt.Print(colored(colorCyan, "%s", string(ch)))
			// Faster at the end of each line to keep total time under ~1 s.
			if j < len(runes)-1 {
				time.Sleep(4 * time.Millisecond)
			}
		}
		fmt.Println()
	}

	fmt.Println()
	fmt.Printf("  Installer %s\n", Version)
	fmt.Printf("  Image     %s\n", imageRef())
	fmt.Println()
}

// printSuccessBox prints the post-install summary. host is "localhost" for a
// local install, or the remote SSH host for a cloud deployment.
func printSuccessBox(host string) {
	if flagQuiet {
		return
	}
	portInt, _ := strconv.Atoi(flagPort)

	fmt.Println(colored(colorGreen, "  ╔══════════════════════════════════════════╗"))
	fmt.Println(colored(colorGreen, "  ║   KNIRVSERVER is running!               ║"))
	fmt.Println(colored(colorGreen, "  ╚══════════════════════════════════════════╝"))

	fmt.Printf("  Gateway (public)  → http://%s:%s\n", host, portPublic)
	fmt.Printf("  UI / API          → http://%s:%d\n", host, portInt)
	fmt.Printf("  Backend API       → http://%s:%s\n", host, portBackend)
	fmt.Printf("  P2P               → 0.0.0.0:%s (TCP + UDP)\n", portP2P)

	fmt.Println("  Useful commands:")
	if host == "localhost" {
		fmt.Printf("    docker logs -f %s\n", containerName)
		fmt.Printf("    docker stats %s\n", containerName)
		fmt.Printf("    %s status\n", os.Args[0])
		fmt.Printf("    %s stop\n", os.Args[0])
	} else {
		sshTarget := flagSSHUser + "@" + host
		fmt.Printf("    ssh %s docker logs -f %s\n", sshTarget, containerName)
		fmt.Printf("    ssh %s docker stats %s\n", sshTarget, containerName)
	}
}

func usage() {
	fmt.Fprintf(os.Stderr, `
KNIRV Client — desktop entry point with optional KNIRVSERVER management

Usage:
  knirv-client [command] [flags]

Commands:
  desktop      Open the desktop client  (default)
  monitor      Alias for desktop
  install      Pull the image and start KNIRVSERVER (Enterprise/Investor only)
  update       Pull the latest image and restart the container (Enterprise/Investor only)
  start        Start a stopped container (Enterprise/Investor only)
  stop         Stop the running container (data is preserved)
  status       Show container and health status
  uninstall    Stop and remove the container
  version      Print version information

Flags:
  --edition string    Server edition: pro (Debian latest) or enterprise (Kali latest)
  --image string       Docker image  (default %q)
  --tag string         Image tag     (default %q)
  --port string        Host port for the gateway UI  (default %q)
  --data-dir string    Host directory for node data  (default: OS/privilege-specific;
                        pass --data-dir="" for a Docker-managed named volume %q instead)
  --mode string        Deployment mode: local or cloud (interactive if omitted)
                        cloud deploys to a remote host over SSH instead of
                        installing on this machine — see --ssh-* below
  --ssh-host string    Cloud mode: remote host to deploy to (interactive if omitted)
  --ssh-port string    Cloud mode: remote SSH port  (default "22")
  --ssh-user string    Cloud mode: remote SSH username (interactive if omitted)
                        SSH password is always prompted for (or read from
                        KNIRV_SSH_PASSWORD in non-interactive sessions)
  --env string         Environment: production or testnet (interactive if omitted)
  --privileged         Use --privileged instead of targeted --cap-add flags
  --quiet              Suppress all output except errors (also skips GUI)
  --remove-image       (uninstall only) also delete the Docker image

Examples:
  knirv-client                              # open the desktop application
  knirv-client install --edition pro
                                            # optional local server install
  knirv-client install --mode cloud --ssh-host 203.0.113.5 --ssh-user ubuntu
                                            # deploy to a remote server over SSH
  knirv-client update                        # pull latest and restart
  knirv-client status
  knirv-client stop
  knirv-client uninstall --remove-image

`, defaultImage, defaultTag, portGateway, dataVolumeName)
}

// mainInstallerRuntime is the installerRuntime main.go hands to the GUI. It is
// a thin delegate: the GUI depends on the interface, not on these package
// symbols.
type mainInstallerRuntime struct{}

func (mainInstallerRuntime) ContainerRunning() bool            { return containerRunning() }
func (mainInstallerRuntime) DockerSilent(args ...string) error { return dockerSilent(args...) }
func (mainInstallerRuntime) Ok(format string, a ...any)        { ok(format, a...) }
func (mainInstallerRuntime) Warn(format string, a ...any)      { warn(format, a...) }
func (mainInstallerRuntime) FlagPort() string                  { return flagPort }
func (mainInstallerRuntime) FlagQuiet() bool                   { return flagQuiet }
func (mainInstallerRuntime) ContainerName() string             { return containerName }
func (mainInstallerRuntime) Version() string                   { return Version }
func (mainInstallerRuntime) HealthPath() string                { return healthPath }
func (mainInstallerRuntime) StopModelBridgeRuntime() bool {
	return modelbridge.StopModelBridgeRuntime()
}
func (mainInstallerRuntime) CLIStateText() string                { return cliStateText() }
func (mainInstallerRuntime) ServerFrontendURL(m userMode) string { return serverFrontendURL(m) }
