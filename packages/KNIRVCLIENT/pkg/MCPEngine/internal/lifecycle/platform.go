package lifecycle

import (
	"os"
	"runtime"
	"syscall"
)

func terminateProcess(pid int, force bool) error {
	process, err := os.FindProcess(pid)
	if err != nil {
		return err
	}

	if force {
		return process.Signal(os.Kill)
	}

	if runtime.GOOS == "windows" {
		return process.Signal(os.Kill)
	}
	return process.Signal(syscall.SIGTERM)
}

func isProcessAlive(pid int) bool {
	process, err := os.FindProcess(pid)
	if err != nil {
		return false
	}

	if runtime.GOOS == "windows" {
		return true
	}

	return process.Signal(syscall.Signal(0)) == nil
}
