package knirvagent

import (
	"fmt"
	"os"
	"testing"
)

// TestMain points KNIRV_APP_DATA_DIR at a temp dir for the whole package, so no test writes
// /var/lib/knirvserver (the default app data dir) or a real pid record.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "kvagent")
	if err != nil {
		fmt.Fprintln(os.Stderr, "knirvagent tests: cannot create app data dir:", err)
		os.Exit(1)
	}
	if err := os.Setenv("KNIRV_APP_DATA_DIR", dir); err != nil {
		fmt.Fprintln(os.Stderr, "knirvagent tests: cannot set KNIRV_APP_DATA_DIR:", err)
		_ = os.RemoveAll(dir)
		os.Exit(1)
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}
