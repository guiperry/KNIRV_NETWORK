package main

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	knirvhost "knirv-installer/internal/host"
)

func TestShouldStopInstallLogStream(t *testing.T) {
	tests := []struct {
		name   string
		line   string
		marker string
		want   bool
	}{
		{
			name:   "matches readiness marker",
			line:   "2026-06-18T18:11:36Z Starting KNIRV-SERVER on 0.0.0.0:8090",
			marker: readyLogLine,
			want:   true,
		},
		{
			name:   "does not match unrelated line",
			line:   "2026-06-18T18:11:35Z Container initialising",
			marker: readyLogLine,
			want:   false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := shouldStopInstallLogStream(tt.line, tt.marker); got != tt.want {
				t.Fatalf("shouldStopInstallLogStream() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestServerHealthStatusLabels(t *testing.T) {
	tests := []struct {
		name   string
		status serverHealthStatus
		label  string
		detail string
	}{
		{name: "healthy", status: healthHealthy, label: "Healthy", detail: "Health check is returning HTTP 200."},
		{name: "starting", status: healthStarting, label: "Starting", detail: "Waiting for the health endpoint to respond."},
		{name: "stopped", status: healthStopped, label: "Stopped", detail: "Container is not running."},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.status.label(); got != tt.label {
				t.Fatalf("label() = %q, want %q", got, tt.label)
			}
			if got := tt.status.detail(); got != tt.detail {
				t.Fatalf("detail() = %q, want %q", got, tt.detail)
			}
		})
	}
}

func TestControllerModeServerInstallAccessAndFrontend(t *testing.T) {
	tests := []struct {
		mode       string
		wantMode   userMode
		canInstall bool
		frontend   string
	}{
		{mode: "developer", wantMode: userModeDeveloper, canInstall: false, frontend: "http://localhost:8080"},
		{mode: "professional", wantMode: userModeProfessional, canInstall: false, frontend: "http://localhost:8080"},
		{mode: "admin", wantMode: userModeAdministrator, canInstall: false, frontend: "http://localhost:8090"},
		{mode: "enterprise", wantMode: userModeEnterprise, canInstall: true, frontend: "http://localhost:8090"},
		{mode: "investor", wantMode: userModeInvestor, canInstall: true, frontend: "http://localhost:8090"},
		{mode: "unknown", wantMode: userModeUnknown, canInstall: false, frontend: ""},
	}

	for _, tt := range tests {
		t.Run(tt.mode, func(t *testing.T) {
			got := controllerMode(tt.mode, "")
			if got != tt.wantMode {
				t.Fatalf("controllerMode() = %q, want %q", got, tt.wantMode)
			}
			entitlement := controllerEntitlement{mode: got, verified: true, entitled: tt.canInstall}
			if entitlement.canInstallServer() != tt.canInstall {
				t.Fatalf("canInstallServer() = %v, want %v", entitlement.canInstallServer(), tt.canInstall)
			}
			if frontend := serverFrontendURL(got); frontend != tt.frontend {
				t.Fatalf("serverFrontendURL(%q) = %q, want %q", got, frontend, tt.frontend)
			}
		})
	}
}

func TestFetchControllerEntitlementUsesAuthenticatedGatewayResponses(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if got := r.Header.Get("Authorization"); got != "Bearer controller-signed-token" {
			t.Fatalf("Authorization = %q", got)
		}
		var body string
		switch r.URL.Path {
		case "/api/auth/me":
			body = `{"role":"enterprise"}`
		case "/api/auth/entitlement":
			body = `{"plan":"enterprise","entitled":true}`
		default:
			return &http.Response{StatusCode: http.StatusNotFound, Status: "404 Not Found", Body: io.NopCloser(strings.NewReader("not found")), Header: make(http.Header)}, nil
		}
		return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})}

	entitlement, err := fetchControllerEntitlement(context.Background(), "https://controller.example", "controller-signed-token", client)
	if err != nil {
		t.Fatalf("fetchControllerEntitlement() error = %v", err)
	}
	if entitlement.mode != userModeEnterprise || !entitlement.verified || !entitlement.entitled || !entitlement.canInstallServer() {
		t.Fatalf("unexpected entitlement: %+v", entitlement)
	}
}

func TestInitiateDeviceLoginUsesGatewayOwnedQRSession(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/auth/device/initiate" {
			t.Fatalf("unexpected device-login request: %s %s", r.Method, r.URL.Path)
		}
		body := `{"device_code":"device-code","qr_url":"knirv://auth?token=device-code","expires_in":60,"interval":2}`
		return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})}

	login, err := knirvhost.InitiateDeviceLogin(context.Background(), "https://controller.example", client)
	if err != nil {
		t.Fatalf("initiateDeviceLogin() error = %v", err)
	}
	if login.DeviceCode != "device-code" || login.QRURL != "knirv://auth?token=device-code" {
		t.Fatalf("unexpected device login: %+v", login)
	}
}

func TestTerminalEnvironmentReplacesInheritedControllerValues(t *testing.T) {
	t.Setenv("KNIRV_TOKEN", "untrusted-host-value")
	environment := terminalEnvironment([]string{"KNIRV_TOKEN=qr-approved-token", "KNIRV_GATEWAY_URL=https://controller.example"})
	values := make(map[string]string)
	for _, entry := range environment {
		key, value, ok := strings.Cut(entry, "=")
		if ok {
			values[key] = value
		}
	}
	if values["KNIRV_TOKEN"] != "qr-approved-token" || values["KNIRV_GATEWAY_URL"] != "https://controller.example" {
		t.Fatalf("Controller session was not applied to CLI environment: %#v", values)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func TestPromptServerEditionUsesPublishedEditionTags(t *testing.T) {
	origImage := flagImage
	origTag := flagTag
	origEdition := flagEdition
	origImageExplicit := flagImageExplicit
	origTagExplicit := flagTagExplicit
	t.Cleanup(func() {
		flagImage = origImage
		flagTag = origTag
		flagEdition = origEdition
		flagImageExplicit = origImageExplicit
		flagTagExplicit = origTagExplicit
	})

	tests := []struct {
		edition string
		want    string
	}{
		{edition: "pro", want: "knirvcorp/knirvserver:debian-latest"},
		{edition: "enterprise", want: "knirvcorp/knirvserver:kali-latest"},
	}

	for _, tt := range tests {
		t.Run(tt.edition, func(t *testing.T) {
			flagImage = defaultImage
			flagTag = defaultTag
			flagEdition = tt.edition
			flagImageExplicit = false
			flagTagExplicit = false

			promptServerEdition()

			if got := imageRef(); got != tt.want {
				t.Fatalf("imageRef() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestMonitorChildArgs(t *testing.T) {
	origArgs := os.Args
	t.Cleanup(func() { os.Args = origArgs })

	tests := []struct {
		name string
		args []string
		want []string
	}{
		{
			name: "install command is replaced with monitor",
			args: []string{"installer", "install", "--port", "9000"},
			want: []string{"monitor", "--port", "9000"},
		},
		{
			name: "flag-only invocation keeps flags",
			args: []string{"installer", "--quiet"},
			want: []string{"monitor", "--quiet"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			os.Args = tt.args
			if got := monitorChildArgs(); !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("monitorChildArgs() = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestForwardedArgs(t *testing.T) {
	origArgs := os.Args
	t.Cleanup(func() { os.Args = origArgs })

	tests := []struct {
		name string
		args []string
		want []string
	}{
		{
			name: "install command is stripped",
			args: []string{"installer", "install", "--port", "9000"},
			want: []string{"--port", "9000"},
		},
		{
			name: "flag-only invocation is preserved",
			args: []string{"installer", "--quiet"},
			want: []string{"--quiet"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			os.Args = tt.args
			if got := forwardedArgs(); !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("forwardedArgs() = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestDockerRunArgsProductionAddsProdFlag(t *testing.T) {
	origEnv := flagEnv
	origPrivileged := flagPrivileged
	origQuiet := flagQuiet
	origPort := flagPort
	origDataDir := flagDataDir
	origStagedKeysDir := stagedKeysDir
	origBootKeyPassword := bootKeyPassword
	origRootKeyStaged := rootKeyStaged
	origBootKeyStaged := bootKeyStaged
	t.Cleanup(func() {
		flagEnv = origEnv
		flagPrivileged = origPrivileged
		flagQuiet = origQuiet
		flagPort = origPort
		flagDataDir = origDataDir
		stagedKeysDir = origStagedKeysDir
		bootKeyPassword = origBootKeyPassword
		rootKeyStaged = origRootKeyStaged
		bootKeyStaged = origBootKeyStaged
	})

	flagEnv = "production"
	flagPrivileged = false
	flagQuiet = true
	flagPort = "8090"
	flagDataDir = ""
	stagedKeysDir = ""
	bootKeyPassword = ""
	rootKeyStaged = false
	bootKeyStaged = false

	args, err := dockerRunArgs("knirvcorp/knirvserver:latest")
	if err != nil {
		t.Fatalf("dockerRunArgs() returned error: %v", err)
	}
	if got, want := args[len(args)-3:], []string{"knirvcorp/knirvserver:latest", serverCommand, "-prod"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("dockerRunArgs() tail = %#v, want %#v", got, want)
	}
}

func TestDockerRunArgsTestnetOmitsProdFlag(t *testing.T) {
	origEnv := flagEnv
	origPrivileged := flagPrivileged
	origQuiet := flagQuiet
	origPort := flagPort
	origDataDir := flagDataDir
	origStagedKeysDir := stagedKeysDir
	origBootKeyPassword := bootKeyPassword
	origRootKeyStaged := rootKeyStaged
	origBootKeyStaged := bootKeyStaged
	t.Cleanup(func() {
		flagEnv = origEnv
		flagPrivileged = origPrivileged
		flagQuiet = origQuiet
		flagPort = origPort
		flagDataDir = origDataDir
		stagedKeysDir = origStagedKeysDir
		bootKeyPassword = origBootKeyPassword
		rootKeyStaged = origRootKeyStaged
		bootKeyStaged = origBootKeyStaged
	})

	flagEnv = "testnet"
	flagPrivileged = false
	flagQuiet = true
	flagPort = "8090"
	flagDataDir = ""
	stagedKeysDir = ""
	bootKeyPassword = ""
	rootKeyStaged = false
	bootKeyStaged = false

	args, err := dockerRunArgs("knirvcorp/knirvserver:latest")
	if err != nil {
		t.Fatalf("dockerRunArgs() returned error: %v", err)
	}
	if got, want := args[len(args)-2:], []string{"knirvcorp/knirvserver:latest", serverCommand}; !reflect.DeepEqual(got, want) {
		t.Fatalf("dockerRunArgs() tail = %#v, want %#v", got, want)
	}
	if strings.Contains(strings.Join(args, " "), "-prod") {
		t.Fatalf("dockerRunArgs() unexpectedly contains -prod: %#v", args)
	}
}

func TestDesktopSessionEnvArgs(t *testing.T) {
	keys := []string{"DISPLAY", "WAYLAND_DISPLAY", "XAUTHORITY", "XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS"}
	orig := make(map[string]string, len(keys))
	for _, key := range keys {
		orig[key] = os.Getenv(key)
	}
	t.Cleanup(func() {
		for _, key := range keys {
			_ = os.Setenv(key, orig[key])
		}
	})

	_ = os.Setenv("DISPLAY", ":1")
	_ = os.Setenv("XDG_RUNTIME_DIR", "/run/user/1000")
	_ = os.Unsetenv("WAYLAND_DISPLAY")
	_ = os.Unsetenv("XAUTHORITY")
	_ = os.Unsetenv("DBUS_SESSION_BUS_ADDRESS")

	want := []string{"DISPLAY=:1", "XDG_RUNTIME_DIR=/run/user/1000"}
	if got := desktopSessionEnvArgs(); !reflect.DeepEqual(got, want) {
		t.Fatalf("desktopSessionEnvArgs() = %#v, want %#v", got, want)
	}
}

func TestRootElevationEnvArgsPreservesHome(t *testing.T) {
	origHome := os.Getenv("HOME")
	t.Cleanup(func() { _ = os.Setenv("HOME", origHome) })

	_ = os.Setenv("HOME", "/home/alice")

	args := rootElevationEnvArgs()
	found := false
	for _, a := range args {
		if a == "HOME=/home/alice" {
			found = true
		}
	}
	if !found {
		t.Fatalf("rootElevationEnvArgs() = %#v, want it to include HOME=/home/alice so sudo's env_reset does not redirect os.UserHomeDir()-based paths (e.g. defaultDataDir on macOS) into root's home", args)
	}
}

func TestLinuxUserDataDirPrefersXDGDataHome(t *testing.T) {
	origXDG := os.Getenv("XDG_DATA_HOME")
	t.Cleanup(func() { _ = os.Setenv("XDG_DATA_HOME", origXDG) })

	_ = os.Setenv("XDG_DATA_HOME", "/custom/xdg")

	want := filepath.Join("/custom/xdg", "knirvserver")
	if got := linuxUserDataDir(); got != want {
		t.Fatalf("linuxUserDataDir() = %q, want %q", got, want)
	}
}

func TestLinuxUserDataDirFallsBackToHomeLocalShare(t *testing.T) {
	origXDG := os.Getenv("XDG_DATA_HOME")
	t.Cleanup(func() { _ = os.Setenv("XDG_DATA_HOME", origXDG) })
	_ = os.Unsetenv("XDG_DATA_HOME")

	home, err := os.UserHomeDir()
	if err != nil {
		t.Skipf("no home directory available: %v", err)
	}

	want := filepath.Join(home, ".local", "share", "knirvserver")
	if got := linuxUserDataDir(); got != want {
		t.Fatalf("linuxUserDataDir() = %q, want %q", got, want)
	}
}

func TestDefaultDataDirLinuxNonRootAvoidsVarLib(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux-specific default")
	}
	if os.Getuid() == 0 {
		t.Skip("test must run as a non-root user to exercise the docker-group path")
	}

	origConfigHome := os.Getenv("XDG_CONFIG_HOME")
	origDataHome := os.Getenv("XDG_DATA_HOME")
	t.Cleanup(func() {
		_ = os.Setenv("XDG_CONFIG_HOME", origConfigHome)
		_ = os.Setenv("XDG_DATA_HOME", origDataHome)
	})
	// No persisted state and no XDG_DATA_HOME so the plain home fallback runs.
	_ = os.Setenv("XDG_CONFIG_HOME", t.TempDir())
	_ = os.Unsetenv("XDG_DATA_HOME")

	got := defaultDataDir()
	if got == "/var/lib/knirvserver" {
		t.Fatalf("defaultDataDir() = %q for a non-root user — /var/lib is root-owned, "+
			"so a docker-group (non-root) install can never create it (main.go MkdirAll would fail)", got)
	}
}

func TestPersistedDataDirRoundTrip(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("stateFilePath uses os.UserConfigDir, exercised on unix here")
	}
	if os.Getuid() == 0 {
		t.Skip("root uses a fixed /etc path — do not touch it in tests")
	}

	origConfigHome := os.Getenv("XDG_CONFIG_HOME")
	t.Cleanup(func() { _ = os.Setenv("XDG_CONFIG_HOME", origConfigHome) })
	_ = os.Setenv("XDG_CONFIG_HOME", t.TempDir())

	if got := loadPersistedDataDir(); got != "" {
		t.Fatalf("loadPersistedDataDir() = %q before any save, want empty", got)
	}

	savePersistedDataDir("/mnt/custom-knirv-data")

	if got, want := loadPersistedDataDir(), "/mnt/custom-knirv-data"; got != want {
		t.Fatalf("loadPersistedDataDir() = %q, want %q", got, want)
	}

	// defaultDataDir must surface the persisted choice so a later "update"
	// or "stop" (a fresh process with no --data-dir flag) reuses the same
	// host directory "install --data-dir ..." set up, instead of silently
	// recomputing the OS default and mounting a different directory.
	if got, want := defaultDataDir(), "/mnt/custom-knirv-data"; got != want {
		t.Fatalf("defaultDataDir() = %q, want persisted value %q", got, want)
	}
}

func TestStagedNodeKeyPresent(t *testing.T) {
	dir := t.TempDir()

	if stagedNodeKeyPresent(dir, "root.key") {
		t.Fatalf("stagedNodeKeyPresent() = true before any key was written")
	}
	if stagedNodeKeyPresent("", "root.key") {
		t.Fatalf("stagedNodeKeyPresent() = true for an empty keysDir")
	}

	if err := os.WriteFile(filepath.Join(dir, "root.key"), []byte("encrypted"), 0o600); err != nil {
		t.Fatalf("could not write test key: %v", err)
	}

	if !stagedNodeKeyPresent(dir, "root.key") {
		t.Fatalf("stagedNodeKeyPresent() = false after root.key was written to %s", dir)
	}
	if stagedNodeKeyPresent(dir, "boot.key") {
		t.Fatalf("stagedNodeKeyPresent() = true for boot.key which was never written")
	}
}

// TestDockerRunArgsSetsOracleKeyPasswordFromStagedKey reproduces the
// reported bug: a root.key that ensureNodeKey staged into <dataDir>/.key
// (e.g. because it was found beside the installer binary or in the cwd —
// paths stageBootKeys' own host search deliberately doesn't look at) must
// still result in -e ORACLE_KEY_PASSWORD=... being passed to the container,
// even though rootKeyStaged (set only by stageBootKeys) is false. It also
// checks that dockerRunArgs bind-mounts the key directory read-only at the
// fixed container path KNIRVSERVER actually looks for it at.
func TestDockerRunArgsSetsOracleKeyPasswordFromStagedKey(t *testing.T) {
	origEnv := flagEnv
	origPrivileged := flagPrivileged
	origQuiet := flagQuiet
	origPort := flagPort
	origDataDir := flagDataDir
	origBootKeyPassword := bootKeyPassword
	origRootKeyStaged := rootKeyStaged
	origBootKeyStaged := bootKeyStaged
	t.Cleanup(func() {
		flagEnv = origEnv
		flagPrivileged = origPrivileged
		flagQuiet = origQuiet
		flagPort = origPort
		flagDataDir = origDataDir
		bootKeyPassword = origBootKeyPassword
		rootKeyStaged = origRootKeyStaged
		bootKeyStaged = origBootKeyStaged
	})

	dataDir := t.TempDir()
	keyDir := filepath.Join(dataDir, keyStageDirName)
	if err := os.MkdirAll(keyDir, 0o700); err != nil {
		t.Fatalf("could not create key dir: %v", err)
	}
	// Simulate ensureNodeKey having staged root.key via its binary/cwd
	// fallback search — a path stageBootKeys never looks at — so
	// rootKeyStaged stays false even though the key is genuinely staged.
	if err := os.WriteFile(filepath.Join(keyDir, "root.key"), []byte("encrypted"), 0o600); err != nil {
		t.Fatalf("could not write test key: %v", err)
	}

	flagEnv = "testnet"
	flagPrivileged = false
	flagQuiet = true
	flagPort = "8090"
	flagDataDir = dataDir
	bootKeyPassword = "hunter2"
	rootKeyStaged = false
	bootKeyStaged = false

	args, err := dockerRunArgs("knirvcorp/knirvserver:latest")
	if err != nil {
		t.Fatalf("dockerRunArgs() returned error: %v", err)
	}

	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "-e ORACLE_KEY_PASSWORD=hunter2") {
		t.Fatalf("dockerRunArgs() = %#v, want it to contain \"-e ORACLE_KEY_PASSWORD=hunter2\" "+
			"since root.key is staged in <dataDir>/.key regardless of rootKeyStaged", args)
	}
	if strings.Contains(joined, "BOOT_KEY_PASSWORD") {
		t.Fatalf("dockerRunArgs() = %#v, unexpectedly contains BOOT_KEY_PASSWORD (no boot.key was staged)", args)
	}
	wantMount := "--volume " + keyDir + ":" + containerKeyStageMount + ":ro"
	if !strings.Contains(joined, wantMount) {
		t.Fatalf("dockerRunArgs() = %#v, want it to contain %q", args, wantMount)
	}
}

// TestEnsureNodeKeyStagesFromCWDAndRemovesOriginal reproduces the intended
// installer flow: an operator drops root.key in the directory they invoke
// the installer from, ensureNodeKey finds it there, copies it into the
// hidden key directory, and removes the original so it doesn't linger next
// to the installer where a general user might stumble onto it.
func TestEnsureNodeKeyStagesFromCWDAndRemovesOriginal(t *testing.T) {
	invocationDir := t.TempDir()
	t.Chdir(invocationDir)

	srcPath := filepath.Join(invocationDir, "root.key")
	if err := os.WriteFile(srcPath, []byte("encrypted-root-key"), 0o600); err != nil {
		t.Fatalf("could not write source key: %v", err)
	}

	dataDir := t.TempDir()
	if err := ensureNodeKey(dataDir); err != nil {
		t.Fatalf("ensureNodeKey() error = %v", err)
	}

	staged, err := os.ReadFile(filepath.Join(dataDir, keyStageDirName, "root.key"))
	if err != nil {
		t.Fatalf("staged key not found: %v", err)
	}
	if string(staged) != "encrypted-root-key" {
		t.Fatalf("staged key contents = %q, want %q", staged, "encrypted-root-key")
	}

	if _, err := os.Stat(srcPath); !os.IsNotExist(err) {
		t.Fatalf("source key at %s still exists after staging; want it removed", srcPath)
	}
}

// TestEnsureNodeKeySkipsSearchWhenAlreadyStaged confirms that a key already
// present in the hidden key directory short-circuits ensureNodeKey before it
// reaches the interactive prompt (which would otherwise block on stdin).
func TestEnsureNodeKeySkipsSearchWhenAlreadyStaged(t *testing.T) {
	emptyInvocationDir := t.TempDir()
	t.Chdir(emptyInvocationDir)

	dataDir := t.TempDir()
	keyDir := filepath.Join(dataDir, keyStageDirName)
	if err := os.MkdirAll(keyDir, 0o700); err != nil {
		t.Fatalf("could not create key dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(keyDir, "root.key"), []byte("already-staged"), 0o600); err != nil {
		t.Fatalf("could not write staged key: %v", err)
	}

	if err := ensureNodeKey(dataDir); err != nil {
		t.Fatalf("ensureNodeKey() error = %v, want it to short-circuit on the already-staged key", err)
	}
}

// TestFindHostKeyChecksInvocationCWD confirms findHostKey (used by both the
// local stageBootKeys path and the cloud stageRemoteBootKeys path) picks up
// a key dropped in the installer's invocation cwd, matching ensureNodeKey's
// local search behavior.
func TestFindHostKeyChecksInvocationCWD(t *testing.T) {
	invocationDir := t.TempDir()
	t.Chdir(invocationDir)

	srcPath := filepath.Join(invocationDir, "root.key")
	if err := os.WriteFile(srcPath, []byte("encrypted"), 0o600); err != nil {
		t.Fatalf("could not write source key: %v", err)
	}

	got, found := findHostKey("root.key", "KNIRV_ROOT_KEY_PATH")
	if !found {
		t.Fatalf("findHostKey() found = false, want true for a key in the invocation cwd")
	}
	if got != srcPath {
		t.Fatalf("findHostKey() = %q, want %q", got, srcPath)
	}
}

// TestFindHostKeyEnvOverrideTakesPriorityOverCWD confirms the explicit env
// var override is checked before the cwd, not after.
func TestFindHostKeyEnvOverrideTakesPriorityOverCWD(t *testing.T) {
	invocationDir := t.TempDir()
	t.Chdir(invocationDir)

	cwdKeyPath := filepath.Join(invocationDir, "root.key")
	if err := os.WriteFile(cwdKeyPath, []byte("cwd-key"), 0o600); err != nil {
		t.Fatalf("could not write cwd key: %v", err)
	}

	overridePath := filepath.Join(t.TempDir(), "override-root.key")
	if err := os.WriteFile(overridePath, []byte("override-key"), 0o600); err != nil {
		t.Fatalf("could not write override key: %v", err)
	}
	t.Setenv("KNIRV_ROOT_KEY_PATH", overridePath)

	got, found := findHostKey("root.key", "KNIRV_ROOT_KEY_PATH")
	if !found {
		t.Fatalf("findHostKey() found = false, want true")
	}
	if got != overridePath {
		t.Fatalf("findHostKey() = %q, want env override path %q (checked before cwd)", got, overridePath)
	}
}

// TestRemoteDockerRunArgsMountsKeyDirReadOnly confirms the remote deploy
// path bind-mounts the staged key directory at the same canonical container
// path (containerKeyStageMount) the local install flow uses, read-only.
func TestRemoteDockerRunArgsMountsKeyDirReadOnly(t *testing.T) {
	origPrivileged := flagPrivileged
	origQuiet := flagQuiet
	origPort := flagPort
	origBootKeyPassword := bootKeyPassword
	t.Cleanup(func() {
		flagPrivileged = origPrivileged
		flagQuiet = origQuiet
		flagPort = origPort
		bootKeyPassword = origBootKeyPassword
	})

	flagPrivileged = false
	flagQuiet = true
	flagPort = "8090"
	bootKeyPassword = "hunter2"

	args := remoteDockerRunArgs("knirvcorp/knirvserver:latest", true, false)
	joined := strings.Join(args, " ")

	wantMount := "--volume " + remoteConfigDir() + ":" + containerKeyStageMount + ":ro"
	if !strings.Contains(joined, wantMount) {
		t.Fatalf("remoteDockerRunArgs() = %#v, want it to contain %q", args, wantMount)
	}
	if !strings.Contains(joined, "-e ORACLE_KEY_PASSWORD=hunter2") {
		t.Fatalf("remoteDockerRunArgs() = %#v, want it to contain \"-e ORACLE_KEY_PASSWORD=hunter2\"", args)
	}
	if strings.Contains(joined, "/var/lib/knirvserver/config") {
		t.Fatalf("remoteDockerRunArgs() = %#v, still references the old /var/lib/knirvserver/config mount", args)
	}
}
