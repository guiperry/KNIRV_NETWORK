package controller

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"knirvmodels/internal/analyzer"
	"knirvmodels/internal/cli/embedded"
	"knirvmodels/internal/client"
	"knirvmodels/internal/config"
	"knirvmodels/pkg/hashing/validation"
)

type Controller struct {
	model     *uiModel
	deployer  *analyzer.Deployer
	apiClient *client.APIClient

	activeOps map[string]OperationStatus
	opsMu     sync.RWMutex

	pipelineLogChan chan PipelineLogMsg
	logChan         chan string
	logsMu          sync.RWMutex
	pipelineLogs    []PipelineLogMsg

	serverCmd       *exec.Cmd
	knirvbaseCmd    *exec.Cmd
	knirvbaseCancel context.CancelFunc
	serverReady     bool
	serverStarting  bool
	goatMode        bool

	pipelineState struct {
		Cmd           *exec.Cmd
		Running       bool
		StopRequested bool
		Mu            sync.Mutex
	}
}

const maxPipelineLogHistory = 200

type uiModel struct {
	ServerCmd       *exec.Cmd
	ServerReady     bool
	ServerStarting  bool
	DeviceIP        string
	DeviceType      string
	CryptoEnabled   bool
	PipelineRunning bool
	PipelineStage   string
	PipelineType    string
	PipelineStages  []PipelineStage
}

type OperationStatus struct {
	ID        string
	Type      string
	Status    string
	Progress  float64
	Message   string
	StartTime time.Time
}

type PipelineStage struct {
	Name    string
	BinName string
	Args    []string
	Desc    string
}

type PipelineLogMsg struct {
	Log        string
	StageIndex int
	Stage      string
	Error      bool
	Complete   bool
}

type DiscoveryResult struct {
	Devices      []analyzer.DeviceInfo
	SelectedIP   string
	SelectedType string
	Output       string
	Duration     float64
}

func NewController(goatMode bool) *Controller {
	config := analyzer.DefaultDeployerConfig()
	deployer, _ := analyzer.NewDeployer(config)

	return &Controller{
		model:           &uiModel{},
		deployer:        deployer,
		activeOps:       make(map[string]OperationStatus),
		pipelineLogChan: make(chan PipelineLogMsg, 100),
		logChan:         make(chan string, 100),
		goatMode:        goatMode,
	}
}

func (c *Controller) GetProgressChan() <-chan PipelineLogMsg {
	return c.pipelineLogChan
}

func (c *Controller) IsServerReady() bool {
	return c.model.ServerReady
}

func (c *Controller) IsServerStarting() bool {
	return c.model.ServerStarting
}

func (c *Controller) GetAPIClient() *client.APIClient {
	return c.apiClient
}

func (c *Controller) GetActiveDevice() *analyzer.DeviceInfo {
	if c.deployer == nil {
		return nil
	}
	return c.deployer.GetActiveDevice()
}

func (c *Controller) GetLogChan() <-chan string {
	return c.logChan
}

func (c *Controller) GetPipelineLogChan() <-chan PipelineLogMsg {
	return c.pipelineLogChan
}

// PipelineStatus is the model-facing read-only view of the pipeline. It does
// not expose commands, paths, or process identifiers.
func (c *Controller) PipelineStatus() map[string]any {
	c.pipelineState.Mu.Lock()
	running := c.pipelineState.Running
	c.pipelineState.Mu.Unlock()
	stages := make([]map[string]string, 0, len(c.model.PipelineStages))
	for _, stage := range c.model.PipelineStages {
		stages = append(stages, map[string]string{"name": stage.Name, "description": stage.Desc})
	}
	return map[string]any{
		"running": running, "pipeline_running": c.model.PipelineRunning,
		"stage": c.model.PipelineStage, "type": c.model.PipelineType, "stages": stages,
	}
}

// PipelineLogs returns an oldest-to-newest bounded copy of in-memory log
// records. A stage filter is exact and is not interpreted as a file path.
func (c *Controller) PipelineLogs(stage string, limit int) []PipelineLogMsg {
	if limit < 0 {
		limit = 0
	}
	if limit > maxPipelineLogHistory {
		limit = maxPipelineLogHistory
	}
	c.logsMu.RLock()
	defer c.logsMu.RUnlock()
	out := make([]PipelineLogMsg, 0, limit)
	for i := len(c.pipelineLogs) - 1; i >= 0 && len(out) < limit; i-- {
		entry := c.pipelineLogs[i]
		if stage == "" || entry.Stage == stage {
			out = append(out, entry)
		}
	}
	for left, right := 0, len(out)-1; left < right; left, right = left+1, right-1 {
		out[left], out[right] = out[right], out[left]
	}
	return out
}

// ErrorHistory is a bounded projection of pipeline logs, not an unbounded
// process or filesystem log reader.
func (c *Controller) ErrorHistory(limit int) []PipelineLogMsg {
	if limit < 0 {
		limit = 0
	}
	if limit > 50 {
		limit = 50
	}
	c.logsMu.RLock()
	defer c.logsMu.RUnlock()
	out := make([]PipelineLogMsg, 0, limit)
	for i := len(c.pipelineLogs) - 1; i >= 0 && len(out) < limit; i-- {
		if c.pipelineLogs[i].Error {
			out = append(out, c.pipelineLogs[i])
		}
	}
	for left, right := 0, len(out)-1; left < right; left, right = left+1, right-1 {
		out[left], out[right] = out[right], out[left]
	}
	return out
}

// RecordError adds a bounded, redacted-by-caller error record for daemon paths
// outside the pipeline. Callers must pass an operation label, never a command
// line or filesystem path.
func (c *Controller) RecordError(operation, message string) {
	c.recordPipelineLog(PipelineLogMsg{Log: message, Stage: operation, Error: true, Complete: true})
}

func (c *Controller) recordPipelineLog(entry PipelineLogMsg) {
	c.logsMu.Lock()
	c.pipelineLogs = append(c.pipelineLogs, entry)
	if len(c.pipelineLogs) > maxPipelineLogHistory {
		c.pipelineLogs = append([]PipelineLogMsg(nil), c.pipelineLogs[len(c.pipelineLogs)-maxPipelineLogHistory:]...)
	}
	c.logsMu.Unlock()
}

func (c *Controller) StartDriver(ctx context.Context) error {
	// Loaded before the reuse check below so that check can confirm a
	// candidate already-running hasher-host is actually in the requested
	// mode, not just healthy - see findRunningHasherHost's doc comment.
	deviceConfig, _ := config.LoadDeviceConfig()
	wantDirect := deviceConfig != nil && deviceConfig.DirectMode
	wantJitter := wantDirect && deviceConfig.DirectJitter

	// Under KNIRVSERVER hasher-host listens only on Unix sockets, so reuse and
	// readiness are checked on the socket, never on the loopback TCP ports.
	deployed := underKNIRVServer()
	var sockDir string
	if deployed {
		dir, err := hasherHostSocketDir()
		if err != nil {
			return fmt.Errorf("failed to prepare hasher socket dir: %w", err)
		}
		sockDir = dir
		apiSock, _ := hasherHostSocketPaths(sockDir)
		if hasherHostSocketHealthy(apiSock, wantDirect, wantJitter) {
			c.model.ServerReady = true
			c.model.ServerStarting = false
			c.apiClient = client.NewAPIClientUnix(apiSock)
			return nil
		}
	} else if port := findRunningHasherHost(wantDirect, wantJitter); port > 0 {
		c.model.ServerReady = true
		c.model.ServerStarting = false
		c.apiClient = client.NewAPIClient(port)
		return nil
	}

	hostPath, err := embedded.GetHasherHostPathForce()
	if err != nil {
		return fmt.Errorf("failed to extract hasher-host: %w", err)
	}

	binDir, err := embedded.GetBinDir()
	if err != nil {
		return fmt.Errorf("failed to get binary directory: %w", err)
	}

	var args []string
	if deviceConfig != nil && deviceConfig.IP != "" {
		args = append(args, "--device="+deviceConfig.IP)
		args = append(args, "--discover=false")
		args = append(args, "--force-redeploy=true")
		if deviceConfig.Password != "" {
			args = append(args, "--server-ssh-password="+deviceConfig.Password)
		}
	} else {
		args = append(args, "--discover=true")
		args = append(args, "--auto-deploy=true")
	}

	if deviceConfig != nil && deviceConfig.FramesDir != "" {
		args = append(args, "--frames-dir="+deviceConfig.FramesDir)
	}

	if deviceConfig != nil && deviceConfig.CGMinerHost != "" {
		args = append(args, "--cgminer-host="+deviceConfig.CGMinerHost)
	}

	args = append(args, deviceConfig.DirectArgs()...)
	args = append(args, hasherHostTransportArgs(sockDir, deployed)...)

	cmd := exec.Command(hostPath, args...)
	cmd.Dir = binDir
	cmd.Env = os.Environ()
	if deviceConfig != nil {
		if deviceConfig.IP != "" {
			cmd.Env = append(cmd.Env, "DEVICE_IP="+deviceConfig.IP)
		}
		if deviceConfig.Password != "" {
			cmd.Env = append(cmd.Env, "DEVICE_PASSWORD="+deviceConfig.Password)
		}
		if deviceConfig.Username != "" {
			cmd.Env = append(cmd.Env, "DEVICE_USERNAME="+deviceConfig.Username)
		}
	}

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("failed to create stdout pipe: %w", err)
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return fmt.Errorf("failed to create stderr pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("failed to start hasher-host: %w", err)
	}

	c.serverCmd = cmd
	c.model.ServerCmd = cmd
	c.model.ServerStarting = true

	go c.streamOutput(stdoutPipe, stderrPipe)
	go c.waitForServerReady()

	return nil
}

func (c *Controller) streamOutput(stdout, stderr io.ReadCloser) {
	go func() {
		defer stdout.Close()
		buf := make([]byte, 1024)
		for {
			n, err := stdout.Read(buf)
			if err != nil {
				return
			}
			if n > 0 {
				select {
				case c.logChan <- string(buf[:n]):
				default:
				}
			}
		}
	}()

	go func() {
		defer stderr.Close()
		buf := make([]byte, 1024)
		for {
			n, err := stderr.Read(buf)
			if err != nil {
				return
			}
			if n > 0 {
				select {
				case c.logChan <- string(buf[:n]):
				default:
				}
			}
		}
	}()
}

func (c *Controller) waitForServerReady() {
	startTime := time.Now()
	timeout := 5 * time.Minute
	portFile := "/tmp/hasher-host.port"

	if underKNIRVServer() {
		sockDir, err := hasherHostSocketDir()
		if err != nil {
			return
		}
		apiSock, _ := hasherHostSocketPaths(sockDir)
		for time.Since(startTime) < timeout {
			if hasherHostSocketAlive(apiSock) {
				c.model.ServerReady = true
				c.model.ServerStarting = false
				c.apiClient = client.NewAPIClientUnix(apiSock)
				return
			}
			time.Sleep(500 * time.Millisecond)
		}
		return
	}

	for time.Since(startTime) < timeout {
		portBytes, err := os.ReadFile(portFile)
		if err == nil {
			port, err := strconv.Atoi(strings.TrimSpace(string(portBytes)))
			if err == nil && isHasherHostRunning(port) {
				c.model.ServerReady = true
				c.model.ServerStarting = false
				c.apiClient = client.NewAPIClient(port)
				return
			}
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func (c *Controller) StopDriver(ctx context.Context) error {
	if c.serverCmd == nil || c.serverCmd.Process == nil {
		return nil
	}

	fmt.Println("Shutting down hasher-host...")

	if c.apiClient != nil {
		shutdownURL := c.apiClient.BaseURL + "/api/v1/shutdown"
		if resp, err := c.apiClient.HTTPClient.Post(shutdownURL, "application/json", nil); err == nil {
			resp.Body.Close()
		}
	}

	done := make(chan error, 1)
	go func() {
		done <- c.serverCmd.Wait()
	}()

	select {
	case <-done:
		fmt.Println("hasher-host shut down successfully.")
	case <-time.After(15 * time.Second):
		fmt.Println("hasher-host shutdown timeout, force killing...")
		c.serverCmd.Process.Kill()
	}

	c.serverCmd = nil
	c.model.ServerCmd = nil
	c.model.ServerReady = false
	c.model.ServerStarting = false
	c.apiClient = nil

	return nil
}

func (c *Controller) GetDriverStatus() map[string]interface{} {
	status := map[string]interface{}{
		"running":  c.model.ServerReady,
		"starting": c.model.ServerStarting,
	}

	if c.model.ServerReady && c.apiClient != nil {
		if health, err := c.apiClient.GetHealth(); err == nil {
			status["health"] = health
		}
	}

	return status
}

func (c *Controller) DiscoverASIC(ctx context.Context) (*DiscoveryResult, error) {
	if c.deployer == nil {
		return nil, fmt.Errorf("deployer not initialized")
	}

	var logBuffer bytes.Buffer
	c.deployer.SetLogWriter(&logBuffer)

	result, err := c.deployer.RunDiscovery()
	if err != nil {
		return nil, err
	}

	devices := c.deployer.GetDevices()
	selectedIP := ""
	selectedType := ""

	if len(devices) > 0 {
		c.deployer.SelectDevice(0)
		selectedIP = devices[0].IPAddress
		selectedType = devices[0].DeviceType
	}

	return &DiscoveryResult{
		Devices:      devices,
		SelectedIP:   selectedIP,
		SelectedType: selectedType,
		Output:       result.Output,
		Duration:     result.Duration,
	}, nil
}

func (c *Controller) ProbeASIC(ctx context.Context) error {
	if c.deployer == nil {
		return fmt.Errorf("deployer not initialized")
	}

	device := c.deployer.GetActiveDevice()
	if device == nil {
		return fmt.Errorf("no device selected - run Discovery first")
	}

	_, err := c.deployer.RunProbe()
	return err
}

func (c *Controller) DetectProtocol(ctx context.Context) error {
	if c.deployer == nil {
		return fmt.Errorf("deployer not initialized")
	}

	device := c.deployer.GetActiveDevice()
	if device == nil {
		return fmt.Errorf("no device selected - run Discovery first")
	}

	_, err := c.deployer.RunProtocol()
	return err
}

func (c *Controller) ProvisionASIC(ctx context.Context, deviceIP string) error {
	if c.deployer == nil {
		return fmt.Errorf("deployer not initialized")
	}

	if deviceIP != "" {
		if err := c.deployer.SelectDeviceByIP(deviceIP); err != nil {
			return err
		}
	}

	_, err := c.deployer.RunProvision()
	return err
}

func (c *Controller) TroubleshootASIC(ctx context.Context) error {
	if c.deployer == nil {
		return fmt.Errorf("deployer not initialized")
	}

	device := c.deployer.GetActiveDevice()
	if device == nil {
		return fmt.Errorf("no device selected - run Discovery first")
	}

	_, err := c.deployer.RunTroubleshoot()
	return err
}

func (c *Controller) ConfigureASIC(ctx context.Context) (string, error) {
	if c.deployer == nil {
		return "", fmt.Errorf("deployer not initialized")
	}

	device := c.deployer.GetActiveDevice()
	if device == nil {
		return "", fmt.Errorf("no device selected")
	}

	var output strings.Builder
	output.WriteString("Current Configuration:\n")
	output.WriteString(strings.Repeat("-", 40) + "\n\n")
	output.WriteString(fmt.Sprintf("  Active Device: %s\n", device.IPAddress))
	output.WriteString(fmt.Sprintf("    Device Type:   %s\n", device.DeviceType))
	output.WriteString(fmt.Sprintf("    Protocol:      %s\n", device.Protocol.String()))
	output.WriteString(fmt.Sprintf("    Accessible:    %v\n", device.Accessible))

	return output.String(), nil
}

var rulesMu sync.Mutex

func rulesJournal() (*validation.RuleJournal, error) {
	dir, err := embedded.GetAppDataDir()
	if err != nil {
		return nil, fmt.Errorf("rules data dir: %w", err)
	}
	return &validation.RuleJournal{Path: filepath.Join(dir, "logical_rules.jsonl")}, nil
}

// ManageRules lists, adds and deletes logical rules. Mutations are journalled
// to <app data>/logical_rules.jsonl and replayed on every call, so they survive
// (Q4: they used to land in a throwaway validator).
func (c *Controller) ManageRules(ctx context.Context, action string, args ...string) (string, error) {
	rulesMu.Lock()
	defer rulesMu.Unlock()
	journal, err := rulesJournal()
	if err != nil {
		return "", err
	}
	validator, err := journal.Open()
	if err != nil {
		return "", fmt.Errorf("error opening rules: %w", err)
	}

	switch action {
	case "list":
		var output strings.Builder
		output.WriteString("Logical Validation Rules\n")
		output.WriteString("==========================\n\n")

		if len(args) > 0 {
			domain := args[0]
			rules, err := validator.KnowledgeBase.GetRules(domain)
			if err != nil {
				return "", err
			}
			output.WriteString(fmt.Sprintf("Domain: %s (%d rules)\n\n", domain, len(rules)))
			for i, rule := range rules {
				output.WriteString(fmt.Sprintf("[%d] %s\n", i, rule.String()))
			}
		} else {
			for domain, rules := range validator.KnowledgeBase.Domains {
				output.WriteString(fmt.Sprintf("Domain: %s (%d rules)\n", domain, len(rules)))
				for i, rule := range rules {
					output.WriteString(fmt.Sprintf("  [%d] %s\n", i, rule.String()))
				}
			}
		}
		return output.String(), nil

	case "add":
		if len(args) < 3 {
			return "", fmt.Errorf("usage: add <domain> <type> <conclusion>")
		}
		domain := args[0]
		ruleType := args[1]
		conclusion := strings.Join(args[2:], " ")

		rule, err := validation.NewLogicalRule(ruleType, []string{}, conclusion, "Added via API")
		if err != nil {
			return "", err
		}

		if err := journal.Add(validator, domain, rule); err != nil {
			return "", err
		}

		return fmt.Sprintf("Rule added to domain '%s'", domain), nil

	case "delete":
		if len(args) < 2 {
			return "", fmt.Errorf("usage: delete <domain> <index>")
		}
		domain := args[0]
		index, convErr := strconv.Atoi(args[1])
		if convErr != nil {
			return "", fmt.Errorf("invalid rule index %q", args[1])
		}

		if err := journal.Delete(validator, domain, index); err != nil {
			return "", err
		}

		return fmt.Sprintf("Rule %d deleted from domain '%s'", index, domain), nil

	default:
		return "", fmt.Errorf("unknown action: %s", action)
	}
}

func (c *Controller) TestASIC(ctx context.Context) error {
	if c.deployer == nil {
		return fmt.Errorf("deployer not initialized")
	}

	device := c.deployer.GetActiveDevice()
	if device == nil {
		return fmt.Errorf("no device selected - run Discovery first")
	}

	_, err := c.deployer.RunTest()
	return err
}

func (c *Controller) RunPipeline(ctx context.Context, pipelineType string) error {
	if err := c.startKNIRVBase(ctx); err != nil {
		return err
	}
	// Do not block pipeline startup on DEVICE_IP. The hashing client probes the
	// configured ASIC when a stage uses it and transparently selects software
	// hashing when the device is unavailable. A stale or powered-off ASIC must
	// therefore never prevent the software pipeline from starting.

	binDir, err := embedded.GetBinDir()
	if err != nil {
		return fmt.Errorf("failed to get binary directory: %w", err)
	}

	// When the CLI was started with -goat, enforce goat mode regardless of
	// the pipeline type sent over HTTP, so the flag always reaches data-mapper.
	if c.goatMode && pipelineType != "arxiv" && pipelineType != "demo" {
		pipelineType = "goat"
	}

	stages := buildPipelineStages(pipelineType)

	c.model.PipelineRunning = true
	c.model.PipelineStage = "initializing"
	c.model.PipelineStages = stages
	c.model.PipelineType = pipelineType

	c.pipelineState.Mu.Lock()
	c.pipelineState.StopRequested = false
	c.pipelineState.Mu.Unlock()

	// Each stage processes one batch (~100 records) and exits. Once every
	// stage has completed a batch, restart from the first stage so the next
	// batch flows through the whole pipeline again. This loops indefinitely
	// until a stage errors out or a stop is requested via Cleanup/StopPipeline.
	batchNum := 0
batchLoop:
	for {
		c.pipelineState.Mu.Lock()
		stopRequested := c.pipelineState.StopRequested
		c.pipelineState.Mu.Unlock()
		if stopRequested {
			break
		}

		batchNum++
		fmt.Printf("[pipeline] Starting batch %d (%s)\n", batchNum, pipelineType)

		for i, stage := range stages {
			c.model.PipelineStage = stage.Name

			binaryPath := filepath.Join(binDir, stage.BinName)

			if _, err := os.Stat(binaryPath); err != nil {
				binaryPath, err = embedded.GetBinaryPath(stage.BinName)
				if err != nil {
					c.model.PipelineRunning = false
					return fmt.Errorf("binary not found: %s (%w)", stage.BinName, err)
				}
			}

			var cmd *exec.Cmd
			if len(stage.Args) > 0 {
				cmd = exec.Command(binaryPath, stage.Args...)
			} else {
				cmd = exec.Command(binaryPath)
			}
			cmd.Dir = binDir

			if stage.BinName == "data-mapper" || stage.BinName == "data-seeder" {
				// Ensure spaCy shared lib and Python packages are findable.
				// Filter out any inherited PYTHONPATH/LD_LIBRARY_PATH first so our
				// values are not shadowed by duplicates when glibc does the lookup.
				existingPyPath := os.Getenv("PYTHONPATH")
				pyPath := pythonSitePackages()
				if existingPyPath != "" {
					pyPath = pyPath + ":" + existingPyPath
				}
				existingLd := os.Getenv("LD_LIBRARY_PATH")
				ldPath := binDir
				if existingLd != "" {
					ldPath += ":" + existingLd
				}
				baseEnv := filterEnv(os.Environ(), "PYTHONPATH", "LD_LIBRARY_PATH")
				cmd.Env = append(baseEnv,
					"LD_LIBRARY_PATH="+ldPath,
					"PYTHONPATH="+pyPath,
				)
			}

			// Children resolve the same pid record path as this CLI (see embedded.RecordPipelineStart).
			cmd.Env = embedded.WithAppDataDir(cmd.Env)

			stdout, err := cmd.StdoutPipe()
			if err != nil {
				return fmt.Errorf("failed to create stdout pipe: %w", err)
			}
			stderr, err := cmd.StderrPipe()
			if err != nil {
				return fmt.Errorf("failed to create stderr pipe: %w", err)
			}

			if err := cmd.Start(); err != nil {
				c.model.PipelineRunning = false
				return fmt.Errorf("failed to start %s: %w", stage.Name, err)
			}

			// Record the pid we started so a later stop signals only this process.
			// A missing record means a later stop signals nothing, so the error is not fatal.
			_ = embedded.RecordPipelineStart(stage.BinName, cmd)

			c.pipelineState.Mu.Lock()
			c.pipelineState.Cmd = cmd
			c.pipelineState.Running = true
			c.pipelineState.Mu.Unlock()

			go c.streamPipelineOutput(cmd, stdout, stderr, i, stage)

			err = cmd.Wait()
			embedded.ForgetPipelineStart(stage.BinName, cmd.Process.Pid)
			c.pipelineState.Mu.Lock()
			c.pipelineState.Running = false
			stopRequested = c.pipelineState.StopRequested
			c.pipelineState.Mu.Unlock()

			if err != nil {
				c.model.PipelineRunning = false
				c.model.PipelineStage = "failed: " + stage.Name
				entry := PipelineLogMsg{
					Log:        fmt.Sprintf("%s failed: %v", stage.Name, err),
					StageIndex: i,
					Stage:      stage.Name,
					Error:      true,
					Complete:   true,
				}
				c.recordPipelineLog(entry)
				select {
				case c.pipelineLogChan <- entry:
				default:
				}
				return fmt.Errorf("%s failed: %w", stage.Name, err)
			}

			if stopRequested {
				c.model.PipelineRunning = false
				c.model.PipelineStage = "stopped"
				return nil
			}

			// The Hugging Face GOAT API can hand back a batch that the encoder's
			// checkpoint has already fully deduplicated (or a genuine repeat, since
			// we don't control the ordering it serves us). When that happens the
			// encoder writes an empty training_frames.json, and the downstream
			// trainer/seeder stages would otherwise fail on it. Treat that as "nothing to train yet" and
			// restart the pipeline for the next batch instead of failing the whole run.
			if stage.BinName == "data-encoder" {
				empty, checkErr := encoderOutputIsEmpty()
				if checkErr != nil {
					fmt.Printf("[pipeline] Warning: could not inspect encoder output, continuing to downstream stages: %v\n", checkErr)
				} else if empty {
					fmt.Printf("[pipeline] Batch %d: encoder produced 0 training frames (likely a duplicate Hugging Face batch) - skipping trainer and seeder and starting over\n", batchNum)
					continue batchLoop
				}
			}
		}

		c.maybeAutoHEADCycle()
		fmt.Printf("[pipeline] Batch %d complete, restarting pipeline for next batch\n", batchNum)
	}

	c.model.PipelineRunning = false
	c.model.PipelineStage = "stopped"
	return nil
}

func (c *Controller) streamPipelineOutput(cmd *exec.Cmd, stdout, stderr io.ReadCloser, stageIndex int, stage PipelineStage) {
	go func() {
		defer stdout.Close()
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line != "" {
				if len(line) > 150 {
					line = line[:147] + "..."
				}
				prefixed := fmt.Sprintf("[%s] [%s] %s", time.Now().Format("15:04:05"), stage.Name, line)
				// Emit to the parent process stdout so backend_server's SubprocessWriter captures it
				fmt.Fprintln(os.Stdout, prefixed)
				logMsg := fmt.Sprintf("[%s] %s", time.Now().Format("15:04:05"), line)
				// Non-blocking send: the primary log path is os.Stdout above.
				// Blocking here would stall the pipe reader, fill the OS pipe buffer,
				// and deadlock the subprocess — causing data-encoder and data-seeder
				// logs to disappear entirely.
				entry := PipelineLogMsg{
					Log:        logMsg,
					StageIndex: stageIndex,
					Stage:      stage.Name,
				}
				c.recordPipelineLog(entry)
				select {
				case c.pipelineLogChan <- entry:
				default:
				}
			}
		}
	}()

	go func() {
		defer stderr.Close()
		scanner := bufio.NewScanner(stderr)
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line != "" {
				if len(line) > 150 {
					line = line[:147] + "..."
				}
				prefixed := fmt.Sprintf("[%s] [%s] [stderr] %s", time.Now().Format("15:04:05"), stage.Name, line)
				// Emit to the parent process stderr so backend_server's SubprocessWriter captures it
				fmt.Fprintln(os.Stderr, prefixed)
				logMsg := fmt.Sprintf("[%s] [stderr] %s", time.Now().Format("15:04:05"), line)
				entry := PipelineLogMsg{
					Log:        logMsg,
					StageIndex: stageIndex,
					Stage:      stage.Name,
				}
				c.recordPipelineLog(entry)
				select {
				case c.pipelineLogChan <- entry:
				default:
				}
			}
		}
	}()
}

func (c *Controller) RunMathVerifier(ctx context.Context) error {
	hostPath, err := embedded.GetHasherHostPathForce()
	if err != nil {
		return fmt.Errorf("failed to extract hasher-host: %w", err)
	}

	binDir, err := embedded.GetBinDir()
	if err != nil {
		return fmt.Errorf("failed to get binary directory: %w", err)
	}

	schemaPath := filepath.Join(binDir, "math_schema.yaml")
	if _, err := os.Stat(schemaPath); err != nil {
		cwd, _ := os.Getwd()
		schemaPath = filepath.Join(cwd, "pipeline", "2_DATA_ENCODER", "config", "math_schema.yaml")
		if _, err := os.Stat(schemaPath); err != nil {
			return fmt.Errorf("math_schema.yaml not found")
		}
	}

	args := []string{"--schema=" + schemaPath}

	deviceConfig, _ := config.LoadDeviceConfig()
	if deviceConfig != nil && deviceConfig.IP != "" {
		args = append(args, "--device="+deviceConfig.IP)
		args = append(args, "--discover=false")
		args = append(args, "--force-redeploy=true")
		if deviceConfig.Password != "" {
			args = append(args, "--server-ssh-password="+deviceConfig.Password)
		}
	} else {
		args = append(args, "--discover=true")
		args = append(args, "--auto-deploy=true")
	}

	if deviceConfig != nil && deviceConfig.FramesDir != "" {
		args = append(args, "--frames-dir="+deviceConfig.FramesDir)
	}

	cmd := exec.Command(hostPath, args...)
	cmd.Dir = binDir
	cmd.Env = os.Environ()

	if deviceConfig != nil {
		if deviceConfig.IP != "" {
			cmd.Env = append(cmd.Env, "DEVICE_IP="+deviceConfig.IP)
		}
		if deviceConfig.Password != "" {
			cmd.Env = append(cmd.Env, "DEVICE_PASSWORD="+deviceConfig.Password)
		}
		if deviceConfig.Username != "" {
			cmd.Env = append(cmd.Env, "DEVICE_USERNAME="+deviceConfig.Username)
		}
	}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("failed to create stdout pipe: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return fmt.Errorf("failed to create stderr pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("failed to start MATHASHER server: %w", err)
	}

	c.pipelineState.Mu.Lock()
	c.pipelineState.Cmd = cmd
	c.pipelineState.Running = true
	c.pipelineState.Mu.Unlock()

	go c.streamPipelineOutput(cmd, stdout, stderr, 0, PipelineStage{
		Name:    "MATHASHER",
		BinName: "hasher-host",
		Desc:    "Math verification server",
	})

	return nil
}

func (c *Controller) SendChat(ctx context.Context, message string) (string, error) {
	if !c.model.ServerReady || c.apiClient == nil {
		return "", fmt.Errorf("server not ready. Please start hasher-host first")
	}

	resp, err := c.apiClient.CallCryptoTransformer(message, nil)
	if err != nil {
		return "", err
	}

	return resp.Response, nil
}

func (c *Controller) GetStatus() map[string]interface{} {
	status := map[string]interface{}{
		"driver_running": c.model.ServerReady,
		"server_ready":   c.model.ServerReady,
		"device_ip":      c.model.DeviceIP,
		"device_type":    c.model.DeviceType,
		"uptime":         time.Since(time.Now()).String(),
	}

	if c.deployer != nil {
		devices := c.deployer.GetDevices()
		status["devices_discovered"] = len(devices)
	}

	return status
}

func (c *Controller) Cleanup() {
	c.stopKNIRVBase()
	if c.model.ServerCmd != nil {
		c.StopDriver(context.Background())
	}

	if c.deployer != nil {
		c.deployer.Cleanup()
	}

	c.pipelineState.Mu.Lock()
	c.pipelineState.StopRequested = true
	if c.pipelineState.Cmd != nil {
		c.pipelineState.Cmd.Process.Kill()
		c.pipelineState.Running = false
	}
	c.pipelineState.Mu.Unlock()

	fmt.Println("Controller cleanup complete")
}

func (c *Controller) startKNIRVBase(ctx context.Context) error {
	addr := os.Getenv("KNIRVBASE_ADDR")
	if addr == "" {
		addr = "127.0.0.1:50052"
		os.Setenv("KNIRVBASE_ADDR", addr)
	}
	if c.knirvbaseCmd != nil {
		return nil
	}
	if health, err := http.Get("http://" + addr + "/health"); err == nil {
		health.Body.Close()
		if health.StatusCode < 500 {
			return nil
		}
	}
	path, err := embedded.GetBinaryPath("knirvbase")
	if err != nil {
		if os.Getenv("KNIRVBASE_REQUIRED") == "1" {
			return fmt.Errorf("knirvbase binary unavailable: %w", err)
		}
		select {
		case c.logChan <- "WARN: KNIRVBASE binary unavailable; pipeline submission disabled\n":
		default:
		}
		return nil
	}
	args := []string{"--addr=" + addr, "--network-id=" + envOrDefault("KNIRVBASE_NETWORK_ID", "knirvbase-default")}
	if flightAddr := knirvbaseFlightAddr(); flightAddr != "" {
		args = append(args, "--flight-addr="+flightAddr)
	}
	// KNIRVBASE is a controller-owned service, not a child of the HTTP request
	// that started the pipeline. In particular, net/http cancels r.Context()
	// after the asynchronous start response is written. Tie this process to an
	// explicit controller lifecycle instead and stop it from Cleanup.
	serviceCtx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(serviceCtx, path, args...)
	cmd.Env = os.Environ()
	if err := cmd.Start(); err != nil {
		cancel()
		return fmt.Errorf("start knirvbase: %w", err)
	}
	c.knirvbaseCmd = cmd
	c.knirvbaseCancel = cancel
	startupCtx, startupCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer startupCancel()
	for i := 0; i < 100; i++ {
		select {
		case <-startupCtx.Done():
			c.stopKNIRVBase()
			return fmt.Errorf("knirvbase startup: %w", startupCtx.Err())
		case <-time.After(100 * time.Millisecond):
		}
		resp, err := http.Get("http://" + addr + "/health")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode < 500 {
				return nil
			}
		}
	}
	c.stopKNIRVBase()
	return fmt.Errorf("knirvbase did not become healthy")
}

// knirvbaseLoopbackFlightAddr is the standalone Arrow Flight address: loopback only.
const knirvbaseLoopbackFlightAddr = "127.0.0.1:8815"

// knirvbaseFlightAddr returns the --flight-addr value for the KNIRVBASE child.
// Under KNIRVSERVER, Flight is a Unix socket in <app data>/sockets/knirvbase/
// (directory 0700), so nothing listens on TCP. Standalone runs return "" and keep
// the KNIRVBASE binary default (loopback, or KNIRVBASE_FLIGHT_ADDR). If the socket
// path would exceed the 108-byte Unix limit, it falls back to loopback TCP.
func knirvbaseFlightAddr() string {
	if !underKNIRVServer() {
		return ""
	}
	app, err := embedded.GetAppDataDir()
	if err != nil {
		return knirvbaseLoopbackFlightAddr
	}
	dir := filepath.Join(app, "sockets", "knirvbase")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return knirvbaseLoopbackFlightAddr
	}
	if err := os.Chmod(dir, 0700); err != nil {
		return knirvbaseLoopbackFlightAddr
	}
	sock := filepath.Join(dir, "flight.sock")
	if len(sock) >= 108 {
		return knirvbaseLoopbackFlightAddr
	}
	return "unix:" + sock
}

func (c *Controller) stopKNIRVBase() {
	if c.knirvbaseCancel != nil {
		c.knirvbaseCancel()
		c.knirvbaseCancel = nil
	}
	if c.knirvbaseCmd != nil && c.knirvbaseCmd.Process != nil {
		_ = c.knirvbaseCmd.Process.Kill()
		_ = c.knirvbaseCmd.Wait()
		c.knirvbaseCmd = nil
	}
}
func envOrDefault(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func buildPipelineStages(pipelineType string) []PipelineStage {
	framesPath := "latest.json"
	checkpointDir := "trainer-checkpoints"
	if deviceConfig, err := config.LoadDeviceConfig(); err == nil && deviceConfig.FramesDir != "" {
		framesPath = filepath.Join(deviceConfig.FramesDir, "latest.json")
		checkpointDir = filepath.Join(filepath.Dir(deviceConfig.FramesDir), "trainer-checkpoints")
	}
	trainerStage := PipelineStage{
		Name:    "data-trainer",
		BinName: "data-trainer",
		// The mapper's single batch is approximately 100 records. Train exactly
		// that batch once before independent seed mining begins.
		Args: []string{"-input", framesPath, "-checkpoint-dir", checkpointDir, "-epochs", "1"},
		Desc: "Data Trainer - bounded semantic embedding memory",
	}
	seederStage := PipelineStage{
		Name:    "data-seeder",
		BinName: "data-seeder",
		Args:    []string{"-verbose", "-epochs", "1", "-sequential", "-hash-method", "auto"},
		Desc:    "Data Seeder - proof-of-work seed mining",
	}
	dataConnectorStage := PipelineStage{
		Name:    "data-connector",
		BinName: "data-connector",
		Args:    []string{},
		Desc:    "Data Connector - Priority source ingest and canonical RawRecord staging",
	}

	switch pipelineType {
	case "arxiv":
		return []PipelineStage{
			dataConnectorStage,
			{Name: "data-mapper", BinName: "data-mapper",
				Args: []string{"-single-batch"}, Desc: "Data Mapper - staged source records"},
			{Name: "data-encoder", BinName: "data-encoder",
				Args: []string{"-workers", "2"}, Desc: "Data Encoder - Tokenization and embeddings"},
			trainerStage,
			seederStage,
		}
	case "demo":
		return []PipelineStage{
			dataConnectorStage,
			{Name: "data-mapper", BinName: "data-mapper",
				Args: []string{"-demo"}, Desc: "Data Mapper - staged source records"},
			trainerStage,
			seederStage,
		}
	default: // all profiles begin with the source connector
		return []PipelineStage{
			dataConnectorStage,
			{Name: "data-mapper", BinName: "data-mapper",
				// -single-batch makes data-mapper process one batch (~100 records)
				// and exit, instead of looping forever inside its own process.
				// This lets the pipeline hand off to data-encoder / data-trainer /
				// data-seeder
				// after every batch, and lets RunPipeline restart the whole
				// pipeline for the next batch (see RunPipeline below).
				Args: []string{"-single-batch"}, Desc: "Data Mapper - staged source records"},
			{Name: "data-encoder", BinName: "data-encoder",
				Args: []string{"-workers", "2"}, Desc: "Data Encoder - Tokenization and embeddings"},
			trainerStage,
			seederStage,
		}
	}
}

// encoderOutputIsEmpty reports whether data-encoder's training_frames.json
// output (shared with data-seeder via the default frames directory) contains
// zero records. Used to decide whether to skip data-seeder for a batch
// rather than let it fatal out on an empty input file.
func encoderOutputIsEmpty() (bool, error) {
	cfg, err := config.LoadDeviceConfig()
	if err != nil {
		return false, fmt.Errorf("failed to resolve frames directory: %w", err)
	}

	manifestPath := filepath.Join(cfg.FramesDir, "latest.json")
	manifestData, err := os.ReadFile(manifestPath)
	if err != nil {
		return false, fmt.Errorf("failed to read encoder batch manifest %s: %w", manifestPath, err)
	}
	var manifest struct {
		Version   int               `json:"version"`
		BatchID   string            `json:"batch_id"`
		Artifacts map[string]string `json:"artifacts"`
	}
	if err := json.Unmarshal(manifestData, &manifest); err != nil || manifest.Version != 1 || manifest.BatchID == "" {
		if err == nil {
			err = fmt.Errorf("invalid manifest")
		}
		return false, fmt.Errorf("failed to parse encoder batch manifest %s: %w", manifestPath, err)
	}
	name := manifest.Artifacts["json"]
	if name == "" || filepath.Base(name) != name {
		return false, fmt.Errorf("invalid JSON artifact in %s", manifestPath)
	}
	data, err := os.ReadFile(filepath.Join(cfg.FramesDir, "batches", manifest.BatchID, name))
	if err != nil {
		return false, fmt.Errorf("failed to read encoder batch JSON: %w", err)
	}
	var frames []json.RawMessage
	if err := json.Unmarshal(data, &frames); err != nil {
		return false, fmt.Errorf("failed to parse encoder batch JSON: %w", err)
	}
	return len(frames) == 0, nil
}

func pythonSitePackages() string {
	cmd := exec.Command("python3", "-c", "import site; print(site.getusersitepackages(), end='')")
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// filterEnv returns env with any entries whose key matches one of the provided
// keys removed. Use this before appending new values for those keys so that
// duplicate entries don't shadow the intended values (glibc uses the first).
func filterEnv(env []string, keys ...string) []string {
	prefixes := make([]string, len(keys))
	for i, k := range keys {
		prefixes[i] = k + "="
	}
	out := make([]string, 0, len(env))
	for _, e := range env {
		skip := false
		for _, p := range prefixes {
			if strings.HasPrefix(e, p) {
				skip = true
				break
			}
		}
		if !skip {
			out = append(out, e)
		}
	}
	return out
}

// findRunningHasherHost looks for an already-running hasher-host that can be
// reused instead of starting a new one, but only if its mode actually
// matches the requested direct and jitter settings. Reusing a stale instance
// mean a hasher-host started in CGMiner mode before -direct was ever passed
// (or vice versa) would be silently kept running forever, with the newly
// requested mode's args never even constructed. A mode mismatch is treated
// the same as "not found," so StartDriver falls through to launching a
// fresh, correctly-configured instance. Old direct hosts without the jitter
// field cannot be safely reused because their hashing mode is unknown.
type hasherHostMode struct {
	DirectMode   *bool `json:"direct_mode"`
	DirectJitter *bool `json:"direct_jitter"`
}

func (h hasherHostMode) matches(wantDirect, wantJitter bool) bool {
	if h.DirectMode == nil {
		return false
	}
	if *h.DirectMode != wantDirect {
		return false
	}
	if !wantDirect {
		return true
	}
	return h.DirectJitter != nil && *h.DirectJitter == wantJitter
}

func findRunningHasherHost(wantDirect, wantJitter bool) int {
	ports := []int{8080, 8081, 8082, 8083, 8084, 8085, 8008, 9000}
	client := &http.Client{Timeout: 2 * time.Second}
	for _, port := range ports {
		resp, err := client.Get(fmt.Sprintf("http://localhost:%d/api/v1/health", port))
		if err != nil {
			continue
		}
		var health hasherHostMode
		decodeErr := json.NewDecoder(resp.Body).Decode(&health)
		statusCode := resp.StatusCode
		resp.Body.Close()
		if statusCode != 200 {
			continue
		}
		if decodeErr == nil && health.matches(wantDirect, wantJitter) {
			return port
		}
	}
	return 0
}

func isHasherHostRunning(port int) bool {
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(fmt.Sprintf("http://localhost:%d/api/v1/health", port))
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == 200
}

// modelsSocketEnv is set by KNIRVSERVER when it starts KNIRVMODELS. When it is set,
// hasher-host must listen only on Unix sockets in <app data>/sockets.
const modelsSocketEnv = "KNIRV_MODELS_SOCKET_PATH"

// underKNIRVServer reports whether KNIRVSERVER started this process.
func underKNIRVServer() bool {
	return strings.TrimSpace(os.Getenv(modelsSocketEnv)) != ""
}

// hasherHostSocketDir returns <app data>/sockets/hasher, created 0700 and kept 0700.
// It is a private subdirectory: KNIRVSERVER's shared sockets directory (which holds
// knirvmodels.sock, the one socket the gateway proxies) is never chmod'ed here, and
// the gateway never opens hasher-host sockets, so the gateway's access is unaffected.
func hasherHostSocketDir() (string, error) {
	app, err := embedded.GetAppDataDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(app, "sockets", "hasher")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", fmt.Errorf("create hasher socket dir %s: %w", dir, err)
	}
	if err := os.Chmod(dir, 0700); err != nil {
		return "", fmt.Errorf("chmod hasher socket dir %s: %w", dir, err)
	}
	return dir, nil
}

// DeployedHasherHostSocket returns the HTTP API socket that hasher-host listens on when
// KNIRVSERVER started this process, or "" when hasher-host runs as a standalone TCP
// service. CLI and UI callers use it to reach hasher-host without a TCP port.
func DeployedHasherHostSocket() string {
	if !underKNIRVServer() {
		return ""
	}
	dir, err := hasherHostSocketDir()
	if err != nil {
		return ""
	}
	api, _ := hasherHostSocketPaths(dir)
	return api
}

// hasherHostSocketPaths returns the HTTP API socket and the gRPC socket inside dir.
func hasherHostSocketPaths(dir string) (api, grpc string) {
	return filepath.Join(dir, "hasher-host.sock"), filepath.Join(dir, "hasher-host-grpc.sock")
}

// hasherHostTransportArgs returns the flags that keep hasher-host off TCP under
// KNIRVSERVER. Standalone runs get no extra flags.
func hasherHostTransportArgs(sockDir string, deployed bool) []string {
	if !deployed {
		return nil
	}
	api, grpc := hasherHostSocketPaths(sockDir)
	return []string{"--knirvserver-deployed", "--socket=" + api, "--grpc-socket=" + grpc}
}

// hasherHostSocketAlive reports whether hasher-host answers health on the socket.
func hasherHostSocketAlive(sock string) bool {
	hc := client.UnixHTTPClient(sock, 5*time.Second)
	resp, err := hc.Get(client.UnixBaseURL + "/api/v1/health")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == 200
}

// hasherHostSocketHealthy is hasherHostSocketAlive plus the same mode check that
// findRunningHasherHost applies on TCP.
func hasherHostSocketHealthy(sock string, wantDirect, wantJitter bool) bool {
	hc := client.UnixHTTPClient(sock, 2*time.Second)
	resp, err := hc.Get(client.UnixBaseURL + "/api/v1/health")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return false
	}
	var health hasherHostMode
	if err := json.NewDecoder(resp.Body).Decode(&health); err != nil {
		return false
	}
	return health.matches(wantDirect, wantJitter)
}
