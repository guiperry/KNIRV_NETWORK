package app

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"data-mapper/internal/pidstop"
)

// ScriptCommands maps script names to their Go implementations
var ScriptCommands = map[string]func() error{
	"run-workflow":  RunProductionMode,
	"test-workflow": RunTestMode,
	"run-optimized": RunOptimizedMode,
	"run-hybrid":    RunHybridMode,
	"run":           RunDefaultMode,
	"help":          ShowUsage,
	"list-modes":    func() error { ListAvailableModes(); return nil },
	"build":         BuildProject,
	"deps":          CheckDependencies,
	"clean":         CleanProject,
	"kill":          KillDataminer,
	"kill-servers":  KillServers,
}

// RunScriptCommand executes a script command based on the provided name
func RunScriptCommand(command string) error {
	if handler, exists := ScriptCommands[command]; exists {
		return handler()
	}

	// Check if it's a valid execution mode
	if isValidMode(command) {
		return RunScriptMode(command, nil)
	}

	return fmt.Errorf("unknown command or mode: %s", command)
}

// RunDefaultMode runs the default neural processing mode (equivalent to run.sh)
func RunDefaultMode() error {
	fmt.Println("📊 Data Mapper - Document Structuring Engine")
	fmt.Println("===========================================")

	// Set environment for default mode
	os.Setenv("DATAMINER_MODE", "neural")

	config := ParseFlags()

	// Validate dependencies
	if err := ValidateDependencies(); err != nil {
		return err
	}

	// Check if input directory exists
	if _, err := os.Stat(config.InputDir); os.IsNotExist(err) {
		fmt.Printf("❌ Input directory '%s' does not exist\n", config.InputDir)
		fmt.Printf("   Creating directory for you...\n")
		if err := os.MkdirAll(config.InputDir, 0755); err != nil {
			return fmt.Errorf("failed to create input directory: %w", err)
		}
		fmt.Printf("💡 Place PDF files in '%s' and run again\n", config.InputDir)
		return nil
	}

	// Count PDF files
	pdfCount, err := CountFiles(config.InputDir)
	if err != nil {
		return fmt.Errorf("failed to count PDF files: %w", err)
	}

	if pdfCount == 0 {
		fmt.Printf("❌ No PDF files found in '%s'\n", config.InputDir)
		fmt.Printf("   Please add some PDF files to process\n")
		return nil
	}

	fmt.Printf("📄 Found %d PDF files to process\n", pdfCount)
	printRunConfiguration(config)

	// Get project root for build check
	projectRoot, err := getProjectRoot()
	if err != nil {
		return fmt.Errorf("failed to determine project root: %w", err)
	}

	// Build if necessary
	if err := ensureBuilt(projectRoot); err != nil {
		return err
	}

	return RunApplication(config)
}

// BuildProject builds the Go project
func BuildProject() error {
	projectRoot, err := getProjectRoot()
	if err != nil {
		return fmt.Errorf("failed to determine project root: %w", err)
	}

	fmt.Println("🔨 Building Data Mapper...")

	cmd := exec.Command("go", "build", "-o", filepath.Join(projectRoot, "data-mapper"), "./cmd/data-mapper")
	cmd.Dir = projectRoot
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	if err := cmd.Run(); err != nil {
		return fmt.Errorf("build failed: %w", err)
	}

	fmt.Println("✅ Build completed successfully!")
	return nil
}

// CheckDependencies validates all required dependencies
func CheckDependencies() error {
	fmt.Println("🔍 Checking dependencies...")

	if err := ValidateDependencies(); err != nil {
		fmt.Printf("❌ %v\n", err)
		return err
	}

	// Check if project has necessary directories
	projectRoot, err := getProjectRoot()
	if err != nil {
		return fmt.Errorf("failed to determine project root: %w", err)
	}

	dirs := []string{
		filepath.Join(projectRoot, "data", "documents"),
		filepath.Join(projectRoot, "data", "json"),
		filepath.Join(projectRoot, "data", "checkpoints"),
	}

	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return fmt.Errorf("failed to create directory %s: %w", dir, err)
		}
	}

	fmt.Println("✅ Dependencies checked - Ollama check will be handled by the application")
	return nil
}

// CleanProject cleans build artifacts and temporary files
func CleanProject() error {
	fmt.Println("🧹 Cleaning project...")

	projectRoot, err := getProjectRoot()
	if err != nil {
		return fmt.Errorf("failed to determine project root: %w", err)
	}

	// Remove binary
	binaryPath := filepath.Join(projectRoot, "data-mapper")
	if _, err := os.Stat(binaryPath); err == nil {
		if err := os.Remove(binaryPath); err != nil {
			return fmt.Errorf("failed to remove binary: %w", err)
		}
		fmt.Println("🗑️  Removed binary")
	}

	// Remove temporary files
	tempFiles := []string{
		"/tmp/ollama_start.log",
		"/tmp/ollama_optimized.log",
		"/tmp/ollama_hybrid.log",
	}

	for _, tempFile := range tempFiles {
		if _, err := os.Stat(tempFile); err == nil {
			if err := os.Remove(tempFile); err != nil {
				fmt.Printf("Warning: failed to remove %s: %v\n", tempFile, err)
			} else {
				fmt.Printf("🗑️  Removed %s\n", tempFile)
			}
		}
	}

	fmt.Println("✅ Clean completed!")
	return nil
}

// ShowUsage displays usage information
func ShowUsage() error {
	fmt.Println("Data Mapper - Document Structuring Engine")
	fmt.Println("=========================================")
	fmt.Println("")
	fmt.Println("Usage:")
	fmt.Println("  data-mapper [command|mode] [flags]")
	fmt.Println("")
	fmt.Println("Commands:")
	fmt.Println("  run-workflow    Run production workflow")
	fmt.Println("  test-workflow   Run test workflow")
	fmt.Println("  run-optimized   Run with optimizations")
	fmt.Println("  run-hybrid      Run with hybrid embeddings")
	fmt.Println("  run             Run default neural processing")
	fmt.Println("  build           Build the project")
	fmt.Println("  deps            Check dependencies")
	fmt.Println("  clean           Clean build artifacts")
	fmt.Println("  kill            Kill all running data-mapper processes")
	fmt.Println("  help            Show this help")
	fmt.Println("  list-modes      List available modes")
	fmt.Println("")
	fmt.Println("Execution Modes:")
	fmt.Println("  production      Production workflow mode")
	fmt.Println("  test            Test mode with limited scope")
	fmt.Println("  optimized       CPU/GPU optimized mode")
	fmt.Println("  hybrid          Hybrid embeddings mode")
	fmt.Println("  neural          Neural processing only")
	fmt.Println("  arxiv           ArXiv mining only")
	fmt.Println("  workflow        Integrated workflow")
	fmt.Println("")
	fmt.Println("Flags:")
	fmt.Println("  -input <dir>              Input directory (default: ./data/documents)")
	fmt.Println("  -output <file>            JSON backup file (default: ./data/backup/json/ai_knowledge_base.json)")
	fmt.Println("  -workers <num>            Number of workers (default: auto-detect)")
	fmt.Println("  -chunk-size <num>         Text chunk size (default: 150)")
	fmt.Println("  -chunk-overlap <num>      Chunk overlap (default: 25)")
	fmt.Println("  -model <name>             Ollama model (default: nomic-embed-text)")
	fmt.Println("  -host <url>               Ollama host (default: http://localhost:11434)")
	fmt.Println("  -batch-size <num>         Embedding batch size (default: workers)")
	fmt.Println("")
	fmt.Println("ArXiv Flags:")
	fmt.Println("  -arxiv-enable             Enable arXiv mining")
	fmt.Println("  -arxiv-categories <list>   Comma-separated categories")
	fmt.Println("  -arxiv-max-papers <num>   Max papers per category")
	fmt.Println("  -arxiv-delay <seconds>    Download delay")
	fmt.Println("  -arxiv-background         Run in background mode")
	fmt.Println("")
	fmt.Println("Script Mode Flags:")
	fmt.Println("  -production                Production mode")
	fmt.Println("  -test                      Test mode")
	fmt.Println("  -optimized                 Optimized mode")
	fmt.Println("  -hybrid                    Hybrid mode")
	fmt.Println("  -no-arxiv                  Skip arXiv mining")
	fmt.Println("  -dry-run                   Show configuration only")
	fmt.Println("")
	fmt.Println("Environment Variables:")
	fmt.Println("  DATAMINER_MODE             Set execution mode")
	fmt.Println("  CLOUDFLARE_EMBEDDINGS_URL  Cloudflare embeddings URL")
	fmt.Println("  CLOUDFLARE_DAILY_LIMIT     Cloudflare daily request limit")
	fmt.Println("")
	fmt.Println("Examples:")
	fmt.Println("  data-mapper run-workflow                    # Production workflow")
	fmt.Println("  data-mapper test-workflow                   # Test workflow")
	fmt.Println("  data-mapper -production -arxiv-enable      # Production with arXiv")
	fmt.Println("  data-mapper -input /path/to/pdfs -output out.json  # Custom paths")
	fmt.Println("  DATAMINER_MODE=production data-mapper      # Environment mode")

	return nil
}

// Helper functions

func getProjectRoot() (string, error) {
	exePath, err := os.Executable()
	if err != nil {
		return ".", err
	}

	exeDir := filepath.Dir(exePath)
	// If running from cmd/data-mapper directory, project root is parent
	if filepath.Base(exeDir) == "data-mapper" && filepath.Base(filepath.Dir(exeDir)) == "cmd" {
		return filepath.Dir(filepath.Dir(exeDir)), nil
	}
	return exeDir, nil
}

func getDefaultWorkers() int {
	if runtime.GOOS != "windows" {
		if cmd := exec.Command("nproc"); cmd != nil {
			if output, err := cmd.Output(); err == nil {
				var workers int
				if n, err := fmt.Sscanf(strings.TrimSpace(string(output)), "%d", &workers); err == nil && n > 0 {
					// Cap at reasonable limit
					if workers > 16 {
						workers = 16
					}
					return workers
				}
			}
		}
	}
	return 4 // fallback
}

func ensureBuilt(projectRoot string) error {
	binaryPath := filepath.Join(projectRoot, "data-mapper")
	if _, err := os.Stat(binaryPath); os.IsNotExist(err) {
		fmt.Println("🔨 Dataminer binary not found, building...")
		return BuildProject()
	}
	return nil
}

func printRunConfiguration(config *Config) {
	fmt.Println("🔧 Configuration:")
	fmt.Printf("   Input Directory: %s\n", config.InputDir)
	fmt.Printf("   JSON Output: %s\n", config.OutputFile)
	fmt.Printf("   Workers: %d\n", config.NumWorkers)
	fmt.Printf("   Chunk Size: %d words\n", config.ChunkSize)
	fmt.Printf("   Chunk Overlap: %d words\n", config.ChunkOverlap)
	fmt.Printf("   Model: %s\n", config.OllamaModel)
	fmt.Printf("   Host: %s\n", config.OllamaHost)
	fmt.Printf("   Batch Size: %d\n", config.BatchSize)
	fmt.Println("")
}

func isValidMode(mode string) bool {
	validModes := []string{
		"production", "test", "optimized", "hybrid",
		"neural", "arxiv", "workflow", "default",
	}
	for _, m := range validModes {
		if m == mode {
			return true
		}
	}
	return false
}

// KillDataminer stops the data-mapper process this CLI recorded when it started it.
// Nothing is matched by name, so other processes on the host are not signalled.
func KillDataminer() error {
	fmt.Println("🛑 Stopping the data-mapper process recorded at start...")

	// The CLI records the pid of each pipeline process it starts under
	// <app data>/run/data-mapper.pid and passes the app data dir as KNIRV_APP_DATA_DIR.
	appDataDir := strings.TrimSpace(os.Getenv("KNIRV_APP_DATA_DIR"))
	if appDataDir == "" {
		fmt.Println("⚠️  KNIRV_APP_DATA_DIR is not set, so the pid record cannot be located. Nothing was signalled.")
		return nil
	}
	return stopRecordedDataminer(appDataDir)
}

// stopRecordedDataminer stops the data-mapper pid recorded under appDataDir/run,
// but only if that pid is still the process the CLI started.
func stopRecordedDataminer(appDataDir string) error {
	path, err := pidstop.PathFor(filepath.Join(appDataDir, "run"), "data-mapper")
	if err != nil {
		return err
	}
	outcome, err := pidstop.StopRecorded(path, pidstop.DefaultOps())
	switch {
	case err != nil:
		fmt.Printf("data-mapper: pid record was unusable and has been removed (%v)\n", err)
	case outcome == pidstop.NotRecorded:
		fmt.Println("No data-mapper process is recorded; nothing to stop.")
	case outcome == pidstop.Stale:
		fmt.Println("data-mapper: recorded pid is no longer this binary; not signalled")
	case outcome == pidstop.Stopped:
		fmt.Println("data-mapper: stopped")
	case outcome == pidstop.Killed:
		fmt.Println("data-mapper: ignored SIGTERM, killed")
	}
	return nil
}

// KillServers stops the opencode server this program started. Its pid is recorded
// under <app data>/run/opencode.pid. No process is matched by name, so an ollama or
// opencode server started by someone else is not signalled.
func KillServers() error {
	fmt.Println("🛑 Stopping the opencode server recorded at start...")

	appDataDir := strings.TrimSpace(os.Getenv("KNIRV_APP_DATA_DIR"))
	if appDataDir == "" {
		fmt.Println("⚠️  KNIRV_APP_DATA_DIR is not set, so the pid record cannot be located. Nothing was signalled.")
		return nil
	}
	return stopRecordedServer(appDataDir, openCodeRecord)
}

// openCodeRecord is the pid record name for the opencode server this program starts.
const openCodeRecord = "opencode"

// stopRecordedServer stops the process recorded as appDataDir/run/<name>.pid, if it is
// still the process that was started. A missing or stale record signals nothing.
func stopRecordedServer(appDataDir, name string) error {
	outcome, err := pidstop.StopNamed(filepath.Join(appDataDir, "run"), name)
	switch {
	case err != nil:
		fmt.Printf("%s: pid record was unusable and has been removed (%v)\n", name, err)
	case outcome == pidstop.NotRecorded:
		fmt.Printf("No %s process is recorded; nothing to stop.\n", name)
	case outcome == pidstop.Stale:
		fmt.Printf("%s: recorded pid is no longer this process; not signalled\n", name)
	case outcome == pidstop.Stopped:
		fmt.Printf("%s: stopped\n", name)
	case outcome == pidstop.Killed:
		fmt.Printf("%s: ignored SIGTERM, killed\n", name)
	}
	return nil
}
