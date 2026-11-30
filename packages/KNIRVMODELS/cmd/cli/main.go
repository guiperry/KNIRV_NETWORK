// Hasher: Neural Inference Engine Powered by SHA-256 ASICs
// Copyright (C) 2026  Guillermo Perry
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
package main

import (
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"sync"
	"syscall"
	"time"

	"knirvmodels/internal/analyzer"
	"knirvmodels/internal/cli/controller"
	"knirvmodels/internal/cli/embedded"
	"knirvmodels/internal/cli/headless"
	"knirvmodels/internal/cli/ui"
	"knirvmodels/internal/client"
	"knirvmodels/internal/pidstop"

	tea "github.com/charmbracelet/bubbletea"
)

var pipelineState struct {
	Cmd     *exec.Cmd
	Running bool
	Mu      sync.Mutex
}

var (
	monitorLogs         = flag.Bool("monitor-logs", true, "enable server log monitoring")
	headlessMode        = flag.Bool("headless", false, "run in headless mode with HTTP API server over Unix socket")
	socketPath          = flag.String("socket-path", "/var/run/knirvmodels.sock", "Unix socket path for headless API server")
	socketPerm          = flag.String("socket-perm", "0660", "Unix socket permissions (octal)")
	goatMode            = flag.Bool("goat", false, "Compatibility profile selector; source selection is handled by data-connector")
	knirvserverDeployed = flag.Bool("knirvserver-deployed", false, "run as the KNIRVSERVER-managed hasher service")
	inferenceMode       = flag.Bool("inference", false, "serve the pre-trained models: Colibri as the primary harness with llama.cpp as its fallback, behind one Unix socket")
	inferenceSocket     = flag.String("inference-socket", "/var/lib/knirvserver/sockets/llama.sock", "Unix socket the inference endpoint listens on (used with -inference)")
	directMode          = flag.Bool("direct", false, "skip CGMiner and drive the ASIC directly over raw USB (no stratum pool, no CGMiner)")
	directJitter        = flag.Bool("direct-jitter", false, "allow ASIC jitter hashing when -direct is enabled")
)

func applyDirectFlags(direct, jitter bool) {
	if direct {
		os.Setenv("DIRECT_MODE", "true")
		if jitter {
			os.Setenv("DIRECT_JITTER", "true")
		}
	}
}

func main() {
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(os.Stderr, "PANIC: %v\n", r)
		}
	}()

	flag.Parse()

	// internal/config.LoadDeviceConfig (consumed by internal/cli/controller
	// and internal/cli/ui, which decide whether to pass --direct on to
	// hasher-host) reads direct mode from the DIRECT_MODE env var, not from
	// a CLI flag - that's the existing, established mechanism (see
	// internal/config/config.go). -direct here exists so this binary
	// doesn't reject the flag when KNIRVSERVER's own manager forwards it
	// (pkg/knirvmodels/manager.go); bridge it into the env var the rest of
	// the codebase already knows how to read, before anything downstream
	// calls LoadDeviceConfig (which caches its result on first call).
	applyDirectFlags(*directMode, *directJitter)

	if *inferenceMode {
		runInference(*inferenceSocket)
		return
	}

	initEmbeddedBinaries()

	if *headlessMode {
		runHeadlessMode(*goatMode, *knirvserverDeployed)
		return
	}
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)

	model := ui.NewModel()

	model.CheckExistingHasherHost()

	p := tea.NewProgram(model, tea.WithAltScreen(), tea.WithMouseAllMotion(), tea.WithInputTTY())

	go func() {
		<-sigChan
		fmt.Println("\nReceived shutdown signal.")
		cleanupASICDevice(model.Deployer)
		if model.ServerCmd != nil && model.ServerCmd.Process != nil {
			shutdownHasherHost(model.ServerCmd, true, 8080)
		}
		pipelineState.Mu.Lock()
		shutdownPipelineProcess(pipelineState.Cmd)
		pipelineState.Running = false
		pipelineState.Mu.Unlock()
		os.Exit(0)
	}()

	if _, err := p.Run(); err != nil {
		fmt.Printf("Error: %v\n", err)
		cleanupASICDevice(model.Deployer)
		pipelineState.Mu.Lock()
		shutdownPipelineProcess(pipelineState.Cmd)
		pipelineState.Running = false
		pipelineState.Mu.Unlock()
		os.Exit(1)
	}

	cleanupASICDevice(model.Deployer)
	pipelineState.Mu.Lock()
	shutdownPipelineProcess(pipelineState.Cmd)
	pipelineState.Running = false
	pipelineState.Mu.Unlock()
}

func initEmbeddedBinaries() {
	binaries := embedded.CheckEmbeddedBinaries()
	embeddedCount := 0
	for _, b := range binaries {
		if b.Embedded {
			embeddedCount++
		}
	}

	if embeddedCount > 0 {
		if err := embedded.EnsureExtracted(); err != nil {
			fmt.Fprintf(os.Stderr, "warning: failed to extract embedded binaries (pipelines and native libraries may not start): %v\n", err)
		}
	}
}

func cleanupASICDevice(deployer *analyzer.Deployer) {
	if deployer == nil {
		return
	}

	device := deployer.GetActiveDevice()
	if device == nil {
		return
	}

	fmt.Printf("Cleaning up binaries from ASIC device %s...\n", device.IPAddress)

	if err := deployer.Connect(); err != nil {
		fmt.Printf("Could not connect to device for cleanup: %v\n", err)
		return
	}
	defer deployer.Disconnect()

	if err := deployer.Cleanup(); err != nil {
		fmt.Printf("Cleanup warning: %v\n", err)
	} else {
		fmt.Println("ASIC device cleanup complete.")
	}
}

// postHasherHostShutdown asks hasher-host to shut down: over the KNIRVSERVER-deployed Unix
// socket when KNIRVSERVER started it, otherwise over localhost TCP on port.
func postHasherHostShutdown(port int) (*http.Response, error) {
	if sock := controller.DeployedHasherHostSocket(); sock != "" {
		hc := client.UnixHTTPClient(sock, 10*time.Second)
		return hc.Post(client.UnixBaseURL+"/api/v1/shutdown", "application/json", nil)
	}
	return http.Post(fmt.Sprintf("http://localhost:%d/api/v1/shutdown", port), "application/json", nil)
}

func shutdownHasherHost(cmd *exec.Cmd, started bool, port int) {
	if !started {
		return
	}

	fmt.Println("Shutting down hasher-host...")

	if cmd != nil && cmd.Process != nil {
		if resp, err := postHasherHostShutdown(port); err == nil {
			resp.Body.Close()
		}

		done := make(chan error, 1)
		go func() {
			done <- cmd.Wait()
		}()

		select {
		case <-done:
			fmt.Println("hasher-host shut down successfully.")
		case <-time.After(15 * time.Second):
			fmt.Println("hasher-host shutdown timeout, force killing...")
			cmd.Process.Kill()
		}
	} else if port > 0 || controller.DeployedHasherHostSocket() != "" {
		resp, err := postHasherHostShutdown(port)
		if err == nil {
			resp.Body.Close()
			fmt.Println("Shutdown request sent to pre-existing hasher-host.")
		}
	}
}

func shutdownPipelineProcess(cmd *exec.Cmd) {
	if cmd != nil && cmd.Process != nil {
		fmt.Println("Shutting down pipeline process...")

		if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
			fmt.Println("Pipeline process SIGTERM failed, force killing...")
			cmd.Process.Kill()
		} else {
			done := make(chan error, 1)
			go func() {
				done <- cmd.Wait()
			}()

			select {
			case <-done:
				fmt.Println("Pipeline process shut down successfully.")
				return
			case <-time.After(5 * time.Second):
				fmt.Println("Pipeline process shutdown timeout, force killing...")
				cmd.Process.Kill()
			}
		}
	}

	// Stop only the pipeline processes this CLI recorded when it started them.
	// Nothing is matched by name, so other processes on the host are not touched.
	for _, bin := range []string{"data-mapper", "data-encoder", "data-seeder"} {
		stopRecordedPipeline(bin)
	}
}

// stopRecordedPipeline stops the process recorded for bin, if it is still ours.
func stopRecordedPipeline(bin string) {
	path, err := embedded.PipelinePIDPath(bin)
	if err != nil {
		fmt.Printf("%s: app data dir unavailable (%v); no pid record to stop\n", bin, err)
		return
	}
	outcome, err := pidstop.StopRecorded(path, pidstop.DefaultOps())
	if msg := pipelineStopMessage(bin, outcome, err); msg != "" {
		fmt.Println(msg)
	}
}

// pipelineStopMessage describes the result of stopRecordedPipeline. A refused stop
// leaves the record and the process untouched, so it is never reported as removed.
func pipelineStopMessage(bin string, outcome pidstop.Outcome, err error) string {
	switch {
	case outcome == pidstop.Refused:
		return fmt.Sprintf("%s: stop refused on this platform (%v); pid record left in place, nothing signalled", bin, err)
	case err != nil:
		return fmt.Sprintf("%s: pid record was unusable and has been removed (%v)", bin, err)
	case outcome == pidstop.Stale:
		return fmt.Sprintf("%s: recorded pid is no longer this binary; not signalled", bin)
	case outcome == pidstop.Stopped:
		return fmt.Sprintf("%s: stopped", bin)
	case outcome == pidstop.Killed:
		return fmt.Sprintf("%s: ignored SIGTERM, killed", bin)
	}
	return ""
}

func runHeadlessMode(goat, managedByKNIRVSERVER bool) {
	perm, err := strconv.ParseUint(*socketPerm, 8, 32)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Invalid socket permissions '%s': %v\n", *socketPerm, err)
		os.Exit(1)
	}

	fmt.Printf("Starting headless mode with socket: %s (perm: %s)\n", *socketPath, *socketPerm)

	if err := headless.RunHeadless(*socketPath, uint32(perm), goat, managedByKNIRVSERVER); err != nil {
		fmt.Fprintf(os.Stderr, "Headless mode error: %v\n", err)
		os.Exit(1)
	}
}
