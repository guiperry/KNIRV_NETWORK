//go:build !unix

package main

// setUmask is a no-op off Unix, where unix sockets are not used.
func setUmask(mask int) int { return 0 }

// connRefused is conservative off Unix: no dial failure is treated as stale, so
// an existing path is never removed.
func connRefused(err error) bool { return false }
