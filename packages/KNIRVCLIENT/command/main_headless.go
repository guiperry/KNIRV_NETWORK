//go:build headless
// +build headless

package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"Agentic_Engine/agent/migration"
	"Agentic_Engine/agentify"
	"Agentic_Engine/database"
	"Agentic_Engine/inference"
	"Agentic_Engine/testnet"
	"Agentic_Engine/utils"

	"github.com/joho/godotenv"
)

var pluginServerCmd *exec.Cmd // To manage the plugin server process

// InferenceServiceAdapter adapts the inference service to the Agent Inferencer interface
type InferenceServiceAdapter struct {
	service      *inference.InferenceService
	defaultModel string
}

func (a *InferenceServiceAdapter) GenerateText(promptText string, instructionText string) (string, error) {
	return a.service.GenerateText(a.defaultModel, promptText, instructionText)
}

func (a *InferenceServiceAdapter) GenerateTextWithCoT(promptText string) (string, error) {
	return a.service.GenerateTextWithCoT(promptText)
}

func (a *InferenceServiceAdapter) GenerateStructuredOutput(content string, schema string) (string, error) {
	// The inference service doesn't have this method, so we'll use regular generation
	prompt := fmt.Sprintf("Generate structured output for: %s\nSchema: %s", content, schema)
	return a.service.GenerateText(a.defaultModel, prompt, "")
}

// startPluginServer starts the plugin server
func startPluginServer(port int) error {
	pluginServerPath := "./plugin-server/plugin-server"

	// Check if plugin server binary exists
	if _, err := os.Stat(pluginServerPath); os.IsNotExist(err) {
		log.Printf("⚠️  Plugin server binary not found at %s", pluginServerPath)
		return fmt.Errorf("plugin server binary not found")
	}

	// Create agents directory if it doesn't exist
	agentsDir := filepath.Join("plugin-server", "agents")
	if err := os.MkdirAll(agentsDir, 0755); err != nil {
		return fmt.Errorf("failed to create agents directory: %v", err)
	}

	// Start the plugin server
	pluginServerCmd = exec.Command(pluginServerPath,
		"--port", fmt.Sprintf("%d", port),
		"--agents", agentsDir,
		"--name", "KNIRV CORTEX Command Plugin Server",
		"--cors")

	// Set up logging for plugin server
	pluginServerCmd.Stdout = os.Stdout
	pluginServerCmd.Stderr = os.Stderr

	if err := pluginServerCmd.Start(); err != nil {
		return fmt.Errorf("failed to start plugin server: %v", err)
	}

	log.Printf("🔌 Plugin server started on port %d", port)
	return nil
}

func main() {
	// Command line flags
	var cleanDB = flag.Bool("clean-db", false, "Clean the database directory before starting")
	var migrateDB = flag.Bool("migrate", false, "Run agent data migration")
	var testnetMode = flag.Bool("testnet", false, "Run in testnet mode with TEE simulation")
	var teeSimulation = flag.Bool("tee-simulation", false, "Enable TEE simulation mode")
	var mockValidation = flag.Bool("mock-validation", false, "Enable mock validation responses")
	var apiPort = flag.Int("api-port", 8084, "Port for API server")
	var helpFlag = flag.Bool("help", false, "Show help")

	flag.Parse()

	if *helpFlag {
		fmt.Println("KNIRV CORTEX Command - Headless Mode")
		fmt.Println("Usage:")
		flag.PrintDefaults()
		return
	}

	// Handle migration command
	if *migrateDB {
		migration.MigrateAgentData()
		return
	}

	// Load environment variables from .env file
	envLocations := []string{".env"}

	// Add app data directory if available
	if appDataDir, err := utils.GetAppDataDir(); err == nil {
		envLocations = append(envLocations, filepath.Join(appDataDir, ".env"))
	}

	// Try to get executable path for additional locations
	if execPath, err := os.Executable(); err == nil {
		execDir := filepath.Dir(execPath)
		envLocations = append(envLocations,
			filepath.Join(execDir, ".env"),
			filepath.Join(filepath.Dir(execDir), ".env"))
	}

	var envLoaded bool
	for _, envPath := range envLocations {
		if _, err := os.Stat(envPath); err == nil {
			log.Printf("Found .env file at: %s", envPath)
			if err := godotenv.Load(envPath); err != nil {
				log.Printf("Warning: Could not load .env file from %s: %v", envPath, err)
			} else {
				log.Printf("Successfully loaded environment variables from %s", envPath)
				envLoaded = true
				break
			}
		}
	}

	if !envLoaded {
		log.Println("No .env file found, using system environment variables")
	}

	// Read port configuration from ports.config file
	portConfig, err := utils.ReadPortConfig("ports.config")
	if err != nil {
		log.Printf("⚠️  Warning: Failed to read ports.config: %v. Using defaults.", err)
		portConfig = &utils.PortConfig{APIPort: 8084, GUIPort: 8083}
	}

	// Use API port from config if not set via command line
	if *apiPort == 8084 {
		*apiPort = portConfig.APIPort
	}

	log.Println("🚀 Starting KNIRV CORTEX Command in HEADLESS mode...")

	// Ensure all application data directories exist
	if err := utils.EnsureAppDataDirs(); err != nil {
		log.Fatalf("Failed to create application data directories: %v", err)
	}

	// Clean database if requested
	if *cleanDB {
		dbDir, err := utils.GetAppDataDir()
		if err != nil {
			log.Printf("⚠️  Warning: Could not get app data directory: %v", err)
		} else {
			dbPath := filepath.Join(dbDir, "data")
			log.Printf("🧹 Attempting to clean database directory: %s", dbPath)
			if err := os.RemoveAll(dbPath); err != nil {
				log.Printf("⚠️  Warning: Could not clean database directory: %v", err)
			} else {
				log.Printf("✅ Database directory %s cleaned successfully.", dbPath)
			}
		}
	}

	// Get database paths
	appDataDir, err := utils.GetAppDataDir()
	if err != nil {
		log.Fatalf("Failed to get app data directory: %v", err)
	}

	authDBPath := filepath.Join(appDataDir, "auth.db")
	domainDBPath := filepath.Join(appDataDir, "domain.db")

	// Initialize auth database
	authDB, err := database.NewAuthDB(authDBPath)
	if err != nil {
		log.Fatalf("Failed to initialize auth database: %v", err)
	}
	defer authDB.Close()

	// Initialize domain database
	domainDB, err := database.NewSimpleDomainDB(domainDBPath)
	if err != nil {
		log.Fatalf("Failed to initialize domain database: %v", err)
	}
	defer domainDB.Close()

	// Initialize inference service
	inferenceService, err := inference.NewInferenceService(domainDB)
	if err != nil {
		log.Fatalf("Failed to initialize inference service: %v", err)
	}

	// Start the inference service
	log.Println("Starting inference service...")
	if err := inferenceService.Start(); err != nil {
		log.Fatalf("Failed to start inference service: %v", err)
	}
	log.Println("Inference service started successfully")

	// Create Agent Inferencer service
	pluginsDir := "./plugins"
	agentInferencerService := agentify.NewAgentInferencerService(pluginsDir)
	if err := agentInferencerService.Start(); err != nil {
		log.Fatalf("Failed to start Agent Inferencer service: %v", err)
	}
	defer agentInferencerService.Stop()

	// Initialize agent discovery
	log.Println("Agent discovery will be handled by unified database system...")

	// For headless mode, we'll create a simple HTTP server with basic endpoints
	// instead of the full API server which requires GUI components

	// Initialize testnet TEE simulator if enabled
	if *testnetMode || *teeSimulation {
		log.Println("🧪 Initializing TEE Simulator for testnet...")

		testnetConfig := testnet.GetDefaultConfig()
		testnetConfig.TEE.SimulationMode = *teeSimulation || *testnetMode
		testnetConfig.TEE.MockValidation = *mockValidation || *testnetMode
		testnetConfig.Enabled = true

		teeSimulator := testnet.NewTEESimulator(testnetConfig)

		// Start TEE simulator API on a different port
		teePort := *apiPort + 100 // Use API port + 100 for TEE simulator
		go func() {
			log.Printf("🔧 Starting TEE Simulator API on port %d", teePort)
			if err := teeSimulator.StartTestnetAPI(teePort); err != nil {
				log.Printf("⚠️  TEE Simulator API failed: %v", err)
			}
		}()

		log.Printf("✅ TEE Simulator initialized on port %d", teePort)
		log.Printf("   - Simulation mode: %v", testnetConfig.TEE.SimulationMode)
		log.Printf("   - Mock validation: %v", testnetConfig.TEE.MockValidation)
		log.Printf("   - Endpoints: http://localhost:%d/testnet/status", teePort)
	}

	// Start the plugin server
	pluginServerPort := 8082 // Use a different port from API server
	if err := startPluginServer(pluginServerPort); err != nil {
		log.Printf("⚠️  Warning: Failed to start plugin server: %v", err)
		log.Printf("   Plugin server functionality will be limited")
	}

	// Create a simple HTTP server for headless mode
	log.Printf("📡 Starting headless API server on :%d", *apiPort)
	go func() {
		http.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{"status":"healthy","mode":"headless"}`))
		})

		http.HandleFunc("/api/v1/agents", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{"success":true,"data":[],"count":0,"message":"Headless mode - limited functionality"}`))
		})

		if err := http.ListenAndServe(fmt.Sprintf(":%d", *apiPort), nil); err != nil {
			log.Fatalf("Failed to start headless API server: %v", err)
		}
	}()

	log.Printf("✅ KNIRV CORTEX Command headless mode started successfully")
	log.Printf("   - API Server: http://localhost:%d", *apiPort)
	if *testnetMode || *teeSimulation {
		log.Printf("   - TEE Simulator: http://localhost:%d", *apiPort+100)
	}

	// Handle graceful shutdown
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)

	// Wait for shutdown signal
	<-sigChan

	log.Println("🛑 Shutting down servers...")
	_, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if pluginServerCmd != nil && pluginServerCmd.Process != nil {
		log.Println("Shutting down plugin server...")
		if err := pluginServerCmd.Process.Kill(); err != nil {
			log.Printf("Error stopping plugin server: %v", err)
		} else {
			pluginServerCmd.Wait() // Wait for the process to exit
		}
	}

	log.Println("✅ Shutdown complete")
}
