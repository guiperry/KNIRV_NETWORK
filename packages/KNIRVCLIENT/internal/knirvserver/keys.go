package knirvserver

import (
	"os"
	"path/filepath"
	"strings"
)

// KeyLogger is the output surface StageBootKeys reports through. The caller
// (the installer root package) supplies its own terminal printers so this
// package stays free of installer globals.
type KeyLogger struct {
	Info func(format string, a ...any)
	Warn func(format string, a ...any)
}

// StagedKeys reports what StageBootKeys copied. Dir is set only when at least
// one key was staged.
type StagedKeys struct {
	Dir  string
	Root bool
	Boot bool
}

// DefaultKeysDir returns the host directory the installer copies discovered
// key material into before starting the container. dataDir is the installer's
// --data-dir flag ("" when unset).
func DefaultKeysDir(dataDir string) string {
	if dataDir != "" {
		return filepath.Join(dataDir, "config")
	}
	home, _ := os.UserHomeDir()
	if home != "" {
		return filepath.Join(home, ".knirvserver", "keys")
	}
	return filepath.Join(os.TempDir(), "knirvserver", "config")
}

// StageBootKeys looks for root.key and/or boot.key on the host and copies
// whichever are found into the persistent config directory under the mounted
// data tree. Missing keys are non-fatal: a node without root.key simply runs
// without the oracle service, and one without boot.key runs as a root node
// instead of a bootnode, matching how the application already degrades
// gracefully.
func StageBootKeys(dataDir string, log KeyLogger) StagedKeys {
	var out StagedKeys
	rootSrc, rootFound := FindHostKey("root.key", "KNIRV_ROOT_KEY_PATH", "ORACLE_ROOT_KEY_PATH")
	bootSrc, bootFound := FindHostKey("boot.key", "KNIRV_BOOT_KEY_PATH")

	if !rootFound && !bootFound {
		log.Info("No root.key or boot.key found — server will run without oracle/bootnode credentials")
		return out
	}

	keysDir := DefaultKeysDir(dataDir)
	if err := os.MkdirAll(keysDir, 0o700); err != nil {
		log.Warn("Could not create keys directory %s: %v", keysDir, err)
		return out
	}

	if rootFound {
		if err := copyFile(rootSrc, filepath.Join(keysDir, "root.key"), 0o600); err != nil {
			log.Warn("Could not stage root.key from %s: %v", rootSrc, err)
		} else {
			log.Info("Staged root.key from %s", rootSrc)
			out.Root = true
		}
	}
	if bootFound {
		if err := copyFile(bootSrc, filepath.Join(keysDir, "boot.key"), 0o600); err != nil {
			log.Warn("Could not stage boot.key from %s: %v", bootSrc, err)
		} else {
			log.Info("Staged boot.key from %s", bootSrc)
			out.Boot = true
		}
	}

	if out.Root || out.Boot {
		out.Dir = keysDir
	}
	return out
}

// FindHostKey searches for filename (root.key or boot.key) on the local
// host: an explicit env var override first, then beside the installer's own
// executable, then the installer's invocation cwd. This is the same search
// order ensureNodeKey uses for the local install flow, so a key dropped next
// to the installer binary is found consistently whether the operator runs a
// local install or a cloud deploy.
func FindHostKey(filename string, envKeys ...string) (string, bool) {
	var candidates []string

	for _, envKey := range envKeys {
		if v := strings.TrimSpace(os.Getenv(envKey)); v != "" {
			candidates = append(candidates, v)
		}
	}

	if exe, err := os.Executable(); err == nil {
		if real, err := filepath.EvalSymlinks(exe); err == nil {
			exe = real
		}
		candidates = append(candidates, filepath.Join(filepath.Dir(exe), filename))
	}
	if cwd, err := os.Getwd(); err == nil {
		candidates = append(candidates, filepath.Join(cwd, filename))
	}

	for _, c := range candidates {
		if info, err := os.Stat(c); err == nil && !info.IsDir() {
			return c, true
		}
	}
	return "", false
}

func copyFile(src, dst string, perm os.FileMode) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, data, perm)
}
