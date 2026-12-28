package main

import (
	"bufio"
	"io"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// portHolderEnv marks a child test process that acts as a port holder.
const portHolderEnv = "KNIRV_C2_PORT_HOLDER"

// TestPortHolderHelper is not a real test. Run as a child process (see
// TestPublishedPortConflictsLeavesHolderRunning), it listens on a loopback port,
// prints it on a PORT= line, and exits when its stdin closes.
func TestPortHolderHelper(t *testing.T) {
	if os.Getenv(portHolderEnv) != "1" {
		t.Skip("helper process only")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		os.Stderr.WriteString("listen: " + err.Error() + "\n")
		os.Exit(2)
	}
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	os.Stdout.WriteString("PORT=" + port + "\n")
	_, _ = io.Copy(io.Discard, os.Stdin)
	ln.Close()
	os.Exit(0)
}

// TestPublishedPortConflictsLeavesHolderRunning pins S-1 C2.4. A port held by
// another process is reported with that process's PID, and the check does not
// stop the holder: the child is still running and still accepting connections
// after the check. Only then is the holder released, and the port reads free.
func TestPublishedPortConflictsLeavesHolderRunning(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("port inspection is exercised on unix hosts only")
	}
	if _, err := exec.LookPath("lsof"); err != nil {
		t.Skip("lsof not available; cannot inspect listening sockets")
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestPortHolderHelper$")
	cmd.Env = append(os.Environ(), portHolderEnv+"=1")
	cmd.Stderr = os.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("stdin pipe: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start holder: %v", err)
	}
	released := false
	defer func() {
		if !released {
			stdin.Close()
			_ = cmd.Wait()
		}
	}()

	port := ""
	scanner := bufio.NewScanner(stdout)
	for scanner.Scan() {
		if p, ok := strings.CutPrefix(scanner.Text(), "PORT="); ok {
			port = p
			break
		}
	}
	if _, err := strconv.Atoi(port); err != nil {
		t.Fatalf("holder did not report a port (got %q)", port)
	}

	conflicts, err := publishedPortConflicts([]string{port, port})
	if err != nil {
		t.Fatalf("publishedPortConflicts: %v", err)
	}
	if len(conflicts) != 1 {
		t.Fatalf("want 1 conflict for port %s, got %v", port, conflicts)
	}
	if conflicts[0].Port != port || !containsPID(conflicts[0].PIDs, cmd.Process.Pid) {
		t.Fatalf("conflict %v does not name holder PID %d on port %s", conflicts[0], cmd.Process.Pid, port)
	}

	// The check must not have stopped the holder: the process is alive...
	if err := cmd.Process.Signal(syscall.Signal(0)); err != nil {
		t.Fatalf("holder process gone after the check: %v", err)
	}
	// ...and still accepts connections on the port it reported.
	conn, err := net.DialTimeout("tcp", "127.0.0.1:"+port, 2*time.Second)
	if err != nil {
		t.Fatalf("holder no longer accepts on port %s after the check: %v", port, err)
	}
	conn.Close()

	// Release the holder; the port must then read as free.
	stdin.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("holder exit: %v", err)
	}
	released = true
	deadline := time.Now().Add(5 * time.Second)
	for {
		conflicts, err = publishedPortConflicts([]string{port})
		if err != nil {
			t.Fatalf("publishedPortConflicts after release: %v", err)
		}
		if len(conflicts) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("port %s still reported after the holder exited: %v", port, conflicts)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// TestPortConflictMessage pins the wording rule for C2.4: --port moves only
// the gateway port, so a fixed-port conflict must not suggest it.
func TestPortConflictMessage(t *testing.T) {
	gateway := portConflict{Port: "8090", PIDs: []int{11}}
	fixed := portConflict{Port: "8082", PIDs: []int{22}}

	onlyFixed := portConflictMessage([]portConflict{fixed}, "8090")
	if strings.Contains(onlyFixed, "moved with --port") {
		t.Fatalf("fixed-port conflict must not suggest --port: %q", onlyFixed)
	}
	if !strings.Contains(onlyFixed, "--port does not change port(s) 8082") {
		t.Fatalf("fixed-port conflict must say --port does not change it: %q", onlyFixed)
	}
	if !strings.Contains(onlyFixed, "port 8082 (PID(s) 22)") {
		t.Fatalf("message must name the holder: %q", onlyFixed)
	}

	gatewayOnly := portConflictMessage([]portConflict{gateway}, "8090")
	if !strings.Contains(gatewayOnly, "gateway port 8090 can also be moved with --port") {
		t.Fatalf("gateway conflict must suggest --port: %q", gatewayOnly)
	}
	if strings.Contains(gatewayOnly, "does not change") {
		t.Fatalf("gateway-only conflict must not list fixed ports: %q", gatewayOnly)
	}
}

func containsPID(pids []int, pid int) bool {
	for _, p := range pids {
		if p == pid {
			return true
		}
	}
	return false
}
