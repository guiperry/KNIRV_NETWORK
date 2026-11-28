//go:build windows

package vlmserver

// diskFree returns 0 on Windows, which callers already treat as "free disk unknown".
// Statfs has no Windows equivalent in the standard library, and no new dependency is added.
func diskFree(path string) uint64 {
	return 0
}
