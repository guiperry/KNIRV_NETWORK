package main

import (
	"os"
	"path/filepath"
	"strings"
)

// stagedKeysDir, rootKeyStaged, and bootKeyStaged are populated by
// stageBootKeys and consumed by startContainer.
var (
	stagedKeysDir string
	rootKeyStaged bool
	bootKeyStaged bool
)

// defaultKeysDir returns the host directory the installer copies discovered
// key material into before starting the container.
func defaultKeysDir() string {
	if flagDataDir != "" {
		return filepath.Join(flagDataDir, "config")
	}
	home, _ := os.UserHomeDir()
	if home != "" {
		return filepath.Join(home, ".knirvserver", "keys")
	}
	return filepath.Join(os.TempDir(), "knirvserver", "config")
}

// stageBootKeys looks for root.key and/or boot.key on the host and copies
// whichever are found into the persistent config directory under the mounted
// data tree. Missing keys are non-fatal: a node without root.key simply runs
// without the oracle service, and one without boot.key runs as a root node
// instead of a bootnode, matching how the application already degrades
// gracefully.
func stageBootKeys() {
	rootSrc, rootFound := findHostKey("root.key", "KNIRV_ROOT_KEY_PATH", "ORACLE_ROOT_KEY_PATH")
	bootSrc, bootFound := findHostKey("boot.key", "KNIRV_BOOT_KEY_PATH")

	if !rootFound && !bootFound {
		info("No root.key or boot.key found — server will run without oracle/bootnode credentials")
		return
	}

	keysDir := defaultKeysDir()
	if err := os.MkdirAll(keysDir, 0o700); err != nil {
		warn("Could not create keys directory %s: %v", keysDir, err)
		return
	}

	if rootFound {
		if err := copyFile(rootSrc, filepath.Join(keysDir, "root.key"), 0o600); err != nil {
			warn("Could not stage root.key from %s: %v", rootSrc, err)
		} else {
			info("Staged root.key from %s", rootSrc)
			rootKeyStaged = true
		}
	}
	if bootFound {
		if err := copyFile(bootSrc, filepath.Join(keysDir, "boot.key"), 0o600); err != nil {
			warn("Could not stage boot.key from %s: %v", bootSrc, err)
		} else {
			info("Staged boot.key from %s", bootSrc)
			bootKeyStaged = true
		}
	}

	if rootKeyStaged || bootKeyStaged {
		stagedKeysDir = keysDir
	}
}

// findHostKey searches for filename (root.key or boot.key) on the local
// host: an explicit env var override first, then beside the installer's own
// executable, then the installer's invocation cwd. This is the same search
// order ensureNodeKey uses for the local install flow (see main.go), so a
// key dropped next to the installer binary is found consistently whether
// the operator runs a local install or a cloud deploy — there is no longer
// a broader scan of legacy XDG/system locations.
func findHostKey(filename string, envKeys ...string) (string, bool) {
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
