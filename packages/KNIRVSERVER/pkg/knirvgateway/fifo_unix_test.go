//go:build !windows

package knirvgateway

import "syscall"

// makeFIFO creates a named pipe at path (mkfifo). Tests that need one skip when it fails.
func makeFIFO(path string) error {
	return syscall.Mkfifo(path, 0600)
}
