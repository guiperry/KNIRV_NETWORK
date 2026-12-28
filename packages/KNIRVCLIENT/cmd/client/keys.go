package main

import "knirv-installer/internal/knirvserver"

// stagedKeysDir, rootKeyStaged, and bootKeyStaged are populated by
// stageBootKeys and consumed by startContainer. The key search and copy live
// in internal/knirvserver; these wrappers keep the installer's call sites.
var (
	stagedKeysDir string
	rootKeyStaged bool
	bootKeyStaged bool
)

// stageBootKeys looks for root.key and/or boot.key on the host and stages
// whichever are found (see knirvserver.StageBootKeys).
func stageBootKeys() {
	r := knirvserver.StageBootKeys(flagDataDir, knirvserver.KeyLogger{Info: info, Warn: warn})
	if r.Root {
		rootKeyStaged = true
	}
	if r.Boot {
		bootKeyStaged = true
	}
	if r.Dir != "" {
		stagedKeysDir = r.Dir
	}
}

// findHostKey searches for filename on the local host (see knirvserver.FindHostKey).
func findHostKey(filename string, envKeys ...string) (string, bool) {
	return knirvserver.FindHostKey(filename, envKeys...)
}
