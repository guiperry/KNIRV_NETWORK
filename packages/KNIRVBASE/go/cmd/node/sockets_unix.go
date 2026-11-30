//go:build unix

package main

import (
	"errors"
	"syscall"
)

// setUmask sets the process umask and returns the previous value.
func setUmask(mask int) int { return syscall.Umask(mask) }

// connRefused reports whether a unix dial failed because nothing is listening.
func connRefused(err error) bool { return errors.Is(err, syscall.ECONNREFUSED) }
