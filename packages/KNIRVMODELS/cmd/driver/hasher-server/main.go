// Hasher: Neural Inference Engine Powered by SHA-256 ASICs
// Copyright (C) 2026  Guillermo Perry
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/reflection"
	"google.golang.org/grpc/status"

	"knirvmodels/internal/driver/device"
	"knirvmodels/internal/pidstop"
	pb "knirvmodels/proto/models/v1"
)

var (
	port          = flag.Int("port", 8888, "gRPC server port")
	enableTracing = flag.Bool("trace", true, "enable eBPF tracing")
	runDir        = flag.String("run-dir", defaultRunDir, "directory for the pid records of processes this server started")
	stopRecorded  = flag.Bool("stop", false, "stop the hasher-server recorded in -run-dir, then exit")
	enableTLS     = flag.Bool("tls", false, "enable TLS")
	certFile      = flag.String("cert", "", "TLS certificate file")
	keyFile       = flag.String("key", "", "TLS key file")
	autoReboot    = flag.Bool("auto-reboot", true, "automatically reboot on fatal device errors")
	directMode    = flag.Bool("direct", false, "skip CGMiner and drive the ASIC directly over raw USB (no stratum pool, no CGMiner); mutually exclusive in effect with CGMiner mode")
	directJitter  = flag.Bool("direct-jitter", false, "allow 80-byte ComputeHash requests to use ASIC nonce search (requires -direct)")
	bindAddr      = flag.String("bind", "", "LAN IPv4 address to listen on (env "+device.LANBindEnv+"; unset = the single private IPv4 of this host; wildcard and public addresses are refused)")
)

// recoveryUnaryInterceptor recovers a panic inside any unary RPC handler and
// turns it into a normal Internal error response instead of letting it
// crash the whole process. See its installation site in main() for why.
func recoveryUnaryInterceptor(ctx context.Context, req interface{}, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (resp interface{}, err error) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("PANIC recovered in gRPC handler %s: %v\n%s", info.FullMethod, r, debug.Stack())
			err = status.Errorf(codes.Internal, "internal error: %v", r)
		}
	}()
	return handler(ctx, req)
}

// ensureCGMinerRunning checks if CGMiner is running and restarts it if needed
func ensureCGMinerRunning() error {
	log.Printf("Checking CGMiner status...")

	// REVERTED: an earlier version of this function always killed and
	// restarted CGMiner via a raw `cgminer ... &` invocation instead of
	// reusing an already-running instance, to work around that instance
	// (the device's own /etc/init.d/cgminer service) denying our
	// addpool/switchpool RPCs write access ("Access denied to 'addpool'
	// command", CGMiner error code 45). That made things worse, not
	// better: a freshly, directly-invoked cgminer process reliably never
	// came back up within the 20s API-availability retry below, on every
	// attempt, while the init.d-managed instance reliably does. Whatever
	// the init.d script does beyond a bare `cgminer ...` invocation
	// (loading a required kernel module first, some other environment
	// setup) isn't reproduced here, so bypassing it is a dead end.
	//
	// So: reuse an already-running, API-responding CGMiner as before. The
	// access-denied problem on write commands is real but needs to be
	// fixed at the device's own CGMiner configuration (its --api-allow
	// privilege group, wherever /etc/init.d/cgminer or /etc/config/cgminer
	// sources it from) - not by us fighting the process supervisor.
	// ComputeBatch/MineWork will report a clear "access denied" error from
	// addpool until that's addressed on the device side.

	// Check if CGMiner process is running
	cmd := exec.Command("sh", "-c", "ps | grep cgminer | grep -v grep")
	if output, err := cmd.Output(); err == nil && len(output) > 0 {
		log.Printf("CGMiner process found, checking API...")

		// Check if API is responding
		if cmd := exec.Command("sh", "-c", "echo '{\"command\":\"version\"}' | nc 127.0.0.1 4028"); cmd.Run() == nil {
			log.Printf("✓ CGMiner is running and API is responding")
			return nil
		}

		log.Printf("CGMiner running but API not responding, will restart...")
	} else {
		log.Printf("CGMiner not found, starting...")
	}

	// Kill any existing CGMiner processes
	// Stop only a CGMiner this server started (its pid record). A CGMiner it did not
	// start is never killed by name; if one is still holding the device, the start
	// below fails and the caller gets that error.
	outcome, err := stopStaleDeviceChild(*runDir, cgminerRecord)
	if outcome == pidstop.Refused {
		return err
	}
	if err != nil {
		log.Printf("Warning: CGMiner pid record not usable: %v", err)
	} else if outcome != pidstop.NotRecorded {
		log.Printf("Stopped the CGMiner this server started earlier (%v)", outcome)
	}
	time.Sleep(2 * time.Second)

	// Start CGMiner with proper options.
	//
	// IMPORTANT: no --benchmark here. CGMiner's own docs describe
	// --benchmark as hashing a single fixed work item over and over and
	// never submitting shares to any pool - which would make ComputeBatch/
	// MineWork's real stratum pool (registered later, once device.OpenDevice
	// runs - see internal/driver/device/stratum_server.go) unreachable no
	// matter how many addpool/switchpool RPCs it issues: CGMiner simply
	// wouldn't be talking to any pool at all. The placeholder pool below
	// exists only because CGMiner requires at least one -o at startup; it's
	// expected to sit dead until OpenDevice's CGMiner strategy calls
	// addpool+switchpool to redirect CGMiner at our real local pool.
	//
	// IMPORTANT: the placeholder pool is a literal loopback IP (127.0.0.1),
	// not a hostname. An unresolvable hostname like "dummy.pool" forces a
	// real DNS lookup during CGMiner's startup sequence, and on a device
	// with no working/reachable DNS server that lookup can stall for many
	// seconds before failing - blocking CGMiner from ever reaching the
	// point where it binds its API socket, which reads as CGMiner "not
	// responding" even though it never actually crashed. A literal IP on
	// an unused port fails instantly with connection-refused, no DNS
	// involved.
	logFile, err := os.Create("/tmp/cgminer.log")
	if err != nil {
		return fmt.Errorf("failed to open CGMiner log: %w", err)
	}
	startCmd := exec.Command("cgminer", "--api-allow", "W:127.0.0.1", "--api-listen", "--bitmain-options", "115200:32:8:16:250:0982", "-o", "http://127.0.0.1:1", "-u", "dummyuser", "-p", "dummypass")
	startCmd.Stdout = logFile
	startCmd.Stderr = logFile
	if err := startCmd.Start(); err != nil {
		_ = logFile.Close()
		return fmt.Errorf("failed to start CGMiner: %w", err)
	}
	_ = logFile.Close() // the child holds its own copy of the descriptor
	if err := pidstop.RecordCmd(*runDir, cgminerRecord, startCmd); err != nil {
		log.Printf("Warning: could not record CGMiner pid: %v", err)
	}
	go func() { _ = startCmd.Wait() }() // this server owns the child: reap it when it exits

	// Wait for CGMiner to initialize and API to become available
	for i := 0; i < 10; i++ {
		time.Sleep(2 * time.Second)
		if cmd := exec.Command("sh", "-c", "echo '{\"command\":\"version\"}' | nc 127.0.0.1 4028"); cmd.Run() == nil {
			log.Printf("✓ CGMiner API is responding after restart")
			return nil
		}
		log.Printf("Waiting for CGMiner API... (attempt %d/10)", i+1)
	}

	return fmt.Errorf("CGMiner failed to start or API not responding after 20 seconds")
}

// attemptDeviceRecovery attempts to open the ASIC device with CGMiner priority.
// When directMode is true, CGMiner is never started or probed - the method
// calls device.OpenDevice directly (which itself skips Strategy 0).
func attemptDeviceRecovery(enableTracing bool, directMode bool) (*device.Device, error) {
	if directMode {
		log.Printf("Direct ASIC mode: skipping CGMiner entirely")
		return device.OpenDevice(enableTracing, true)
	}

	log.Printf("Attempting device recovery with CGMiner-first strategy...")

	// Primary Strategy: Ensure CGMiner is running and use it
	log.Printf("Primary Strategy: Ensuring CGMiner is available...")
	cgminerErr := ensureCGMinerRunning()
	if cgminerErr == nil {
		log.Printf("✓ CGMiner is available, attempting to open device...")
		// Try to open device (CGMiner should be detected and prioritized)
		dev, err := device.OpenDevice(enableTracing, false)
		if err == nil {
			log.Printf("✓ Device opened successfully with CGMiner mode")
			return dev, nil
		}
		log.Printf("Failed to open device even with CGMiner running: %v", err)
		return nil, fmt.Errorf("CGMiner available but device open failed: %w", err)
	}

	// If CGMiner setup failed, log and return error
	return nil, fmt.Errorf("failed to ensure CGMiner availability: %w", cgminerErr)
}

// isRecoverableError checks if the error is recoverable through retry/reboot
func isRecoverableError(err error) bool {
	if err == nil {
		return false
	}
	errStr := err.Error()
	return strings.Contains(errStr, "device or resource busy") ||
		strings.Contains(errStr, "Device or resource busy") ||
		strings.Contains(errStr, "operation not permitted") ||
		strings.Contains(errStr, "Operation not permitted") ||
		strings.Contains(errStr, "permission denied") ||
		strings.Contains(errStr, "Permission denied") ||
		strings.Contains(errStr, "resource temporarily unavailable") ||
		strings.Contains(errStr, "Resource temporarily unavailable") ||
		strings.Contains(errStr, "device not found") ||
		strings.Contains(errStr, "no such device") ||
		strings.Contains(errStr, "input/output error") ||
		strings.Contains(errStr, "I/O error")
}

// unloadKernelModule attempts to unload the bitmain_asic kernel module
func unloadKernelModule() error {
	log.Printf("Checking if kernel module is loaded...")

	cmd := exec.Command("lsmod")
	output, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("failed to list modules: %w", err)
	}

	if !strings.Contains(string(output), "bitmain_asic") {
		log.Printf("Kernel module bitmain_asic not loaded")
		return nil
	}

	log.Printf("Unloading bitmain_asic kernel module...")

	// Try graceful removal first
	cmd = exec.Command("rmmod", "bitmain_asic")
	output, err = cmd.CombinedOutput()
	if err == nil {
		log.Printf("Successfully unloaded kernel module")
		return nil
	}

	// Try forced removal
	log.Printf("Graceful unload failed, trying forced removal...")
	cmd = exec.Command("rmmod", "-f", "bitmain_asic")
	output, err = cmd.CombinedOutput()
	if err == nil {
		log.Printf("Successfully forced unload of kernel module")
		return nil
	}

	return fmt.Errorf("failed to unload kernel module: %v (output: %s)", err, string(output))
}

// reloadKernelModule attempts to reload the bitmain_asic kernel module
func reloadKernelModule() error {
	log.Printf("Reloading bitmain_asic kernel module...")

	// Try modprobe first
	cmd := exec.Command("modprobe", "bitmain_asic")
	output, err := cmd.CombinedOutput()
	if err == nil {
		log.Printf("Successfully reloaded kernel module via modprobe")
		return nil
	}

	// Try insmod with common path
	cmd = exec.Command("insmod", "/lib/modules/$(uname -r)/kernel/drivers/usb/bitmain_asic.ko")
	output, err = cmd.CombinedOutput()
	if err == nil {
		log.Printf("Successfully reloaded kernel module via insmod")
		return nil
	}

	return fmt.Errorf("failed to reload kernel module: %v (output: %s)", err, string(output))
}

func configureFirewall(port int) error {
	// Check if iptables is available
	if _, err := exec.LookPath("iptables"); err != nil {
		log.Printf("iptables not found, skipping firewall configuration")
		return nil
	}

	// Check if rule already exists
	cmd := exec.Command("iptables", "-L", "INPUT", "-n")
	output, err := cmd.Output()
	if err == nil && len(output) > 0 {
		// Check if port is already open
		rule := fmt.Sprintf("dpt:%d", port)
		if len(output) > 0 {
			for _, line := range strings.Split(string(output), "\n") {
				if strings.Contains(line, rule) && strings.Contains(line, "ACCEPT") {
					log.Printf("Firewall rule for port %d already exists", port)
					return nil
				}
			}
		}
	}

	// Add rule to accept incoming connections on the port
	cmd = exec.Command("iptables", "-I", "INPUT", "-p", "tcp", "--dport", fmt.Sprintf("%d", port), "-j", "ACCEPT")
	if output, err := cmd.CombinedOutput(); err != nil {
		// Don't fail if we can't configure firewall - might not have permissions
		log.Printf("Warning: Failed to configure firewall rule: %v (output: %s)", err, output)
		return nil
	}

	log.Printf("Configured firewall to accept connections on port %d", port)
	return nil
}

// Pid record names and the default directory for them on the device.
const (
	defaultRunDir = "/var/run/knirv-hasher"
	cgminerRecord = "cgminer"
	hasherRecord  = "hasher-server"
)

// stopRecordedChild and exitFn are variables so the tests can stub the stop and the exit.
var (
	stopRecordedChild = pidstop.StopNamed
	exitFn            = os.Exit
)

// stopStaleDeviceChild stops the child recorded under name in runDir. A refused record is
// returned as an error wrapping the cause, with outcome Refused. For any other outcome the
// caller logs the result with its own wording.
func stopStaleDeviceChild(runDir, name string) (pidstop.Outcome, error) {
	outcome, err := stopRecordedChild(runDir, name)
	if outcome == pidstop.Refused {
		return outcome, fmt.Errorf("%s pid record in %s was refused: %w", name, runDir, err)
	}
	return outcome, err
}

// claimHasherRecord stops the previous hasher-server recorded in runDir, then records this
// process in its place so a later -stop can find it. It returns false when the previous
// record is refused; the caller must then exit without taking the device. Any other outcome
// is logged and the claim continues.
func claimHasherRecord(runDir string) bool {
	outcome, err := stopStaleDeviceChild(runDir, hasherRecord)
	if outcome == pidstop.Refused {
		log.Printf("ERROR: hasher-server not started: %v", err)
		return false
	}
	if err != nil {
		log.Printf("Warning: previous hasher-server record not usable: %v", err)
	} else if outcome != pidstop.NotRecorded {
		log.Printf("Stopped the previous recorded hasher-server (%v)", outcome)
	}
	if err := pidstop.RecordSelf(runDir, hasherRecord); err != nil {
		log.Printf("Warning: could not record hasher-server pid: %v", err)
	}
	return true
}

func main() {
	flag.Parse()

	if *stopRecorded {
		// Used by hasher-host before a redeploy: stop only the instance this binary
		// recorded when it started. Nothing else is signalled.
		out, err := pidstop.StopNamed(*runDir, hasherRecord)
		log.Printf("hasher-server stop: %v (err=%v)", out, err)
		if err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}

	// Resolve the LAN bind address before anything touches the device or stops a
	// previous instance, so a refused configuration changes nothing.
	lanBind, err := device.ResolveLANBind(*bindAddr)
	if err != nil {
		log.Printf("hasher-server: %v", err)
		exitFn(1)
		return
	}
	if err := device.SetLANBindAddr(lanBind); err != nil {
		log.Printf("hasher-server: %v", err)
		exitFn(1)
		return
	}

	// A previous instance recorded by this server is stopped before this one takes the
	// device. Then this process records itself, so a later -stop can find it.
	if !claimHasherRecord(*runDir) {
		exitFn(1)
		return
	}

	log.Printf("Hasher Server starting on port %d...", *port)
	log.Printf("eBPF tracing: %v", *enableTracing)
	log.Printf("Auto-reboot: %v", *autoReboot)
	log.Printf("Direct ASIC mode: %v (jitter hardware path: %v)", *directMode, *directJitter)

	// Configure firewall to allow incoming connections
	if err := configureFirewall(*port); err != nil {
		log.Printf("Warning: Firewall configuration failed: %v", err)
	}

	// Create gRPC server
	var opts []grpc.ServerOption

	if *enableTLS {
		if *certFile == "" || *keyFile == "" {
			log.Fatal("TLS enabled but cert/key files not provided")
		}
		// Add TLS credentials here
		// creds, err := credentials.NewServerTLSFromFile(*certFile, *keyFile)
		// opts = append(opts, grpc.Creds(creds))
	}

	// grpc-go does not recover panics in handlers by default - an
	// unrecovered one crashes the whole process, taking every other RPC
	// (and the ASIC/CGMiner connection state built up to reach this point)
	// down with it. ComputeBatch/ComputeHash now round-trip through real
	// CGMiner hardware (see internal/driver/device/stratum_server.go),
	// which is far less predictable than synthetic test input, so this is
	// cheap, worthwhile insurance regardless of where a given panic
	// actually originates.
	opts = append(opts, grpc.UnaryInterceptor(recoveryUnaryInterceptor))

	grpcServer := grpc.NewServer(opts...)

	// Create Hasher server using device package with recovery
	hasherServer, err := NewHasherServerWithRecovery(*enableTracing, *directMode, *directJitter)
	if err != nil {
		// If we get here and auto-reboot was enabled, the reboot failed
		log.Fatalf("Failed to create Hasher server: %v", err)
	}
	defer hasherServer.Close()

	// Register service
	pb.RegisterHasherServiceServer(grpcServer, hasherServer)

	// Rolling-upgrade alias: pre-rename clients dial hasher.v1.HasherService
	// (the package was renamed hasher.v1 -> models.v1). Same handlers, same
	// field numbers, so the alias serves them without a second implementation.
	{
		desc := pb.HasherService_ServiceDesc
		desc.ServiceName = "hasher.v1.HasherService"
		grpcServer.RegisterService(&desc, hasherServer)
	}

	// Enable reflection for debugging
	reflection.Register(grpcServer)

	// Listen on the resolved LAN address only (never a wildcard or public address)
	addr, err := listenAddrFor(lanBind, *port)
	if err != nil {
		log.Fatalf("Failed to resolve listen address: %v", err)
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		log.Fatalf("Failed to listen: %v", err)
	}

	log.Printf("Hasher gRPC server starting on %s", addr)
	log.Printf("eBPF tracing: %v", *enableTracing)

	// Handle graceful shutdown
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)

	go func() {
		<-sigCh
		log.Println("Shutting down server...")
		grpcServer.GracefulStop()
	}()

	// Start serving
	if err := grpcServer.Serve(listener); err != nil {
		log.Fatalf("Failed to serve: %v", err)
	}
}

// NewHasherServerWithRecovery creates a new Hasher gRPC server with automatic device recovery
func NewHasherServerWithRecovery(enableTracing bool, directMode bool, directJitter bool) (*device.HasherServer, error) {
	dev, err := attemptDeviceRecovery(enableTracing, directMode)
	if err != nil {
		return nil, fmt.Errorf("device recovery failed: %w", err)
	}

	dev.EnableDirectJitter(directMode && directJitter)

	return device.NewHasherServerWithDevice(dev), nil
}
