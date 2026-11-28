//go:build !windows

package bridge

import "syscall"

// newProcessGroupAttr starts a child in its own process group, detached from the
// gateway's group so a Ctrl-C to the gateway does not reach it directly.
func newProcessGroupAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}
