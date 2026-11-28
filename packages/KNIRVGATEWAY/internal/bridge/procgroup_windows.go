//go:build windows

package bridge

import "syscall"

// newProcessGroupAttr returns empty attributes on Windows, which has no Setpgid. Tuwunel
// is still stopped through Stop(), which signals the process directly.
func newProcessGroupAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{}
}
