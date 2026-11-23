package installation

import (
	"strings"
	"testing"
)

// The stop commands are only inspected here; no command is run. None may match a process
// by name or command line, and each stops the node's own unit by unit name.
func TestStopCommandsNeverMatchProcessesByName(t *testing.T) {
	const unit = "KNIRVCHAIN-bootnode"
	for _, goos := range []string{"linux", "windows", "darwin", "freebsd"} {
		for _, c := range stopCommands(goos, unit) {
			joined := strings.Join(c, " ")
			switch c[0] {
			case "pkill", "killall", "taskkill":
				t.Fatalf("%s: host-wide name kill %q", goos, joined)
			}
			for _, a := range c {
				if a == "-f" || a == "/IM" {
					t.Fatalf("%s: command %q matches by name or command line", goos, joined)
				}
			}
		}
	}
	got := stopCommands("linux", unit)
	if len(got) != 1 || strings.Join(got[0], " ") != "systemctl stop "+unit {
		t.Fatalf("linux stop = %v, want systemctl stop %s", got, unit)
	}
	if got := stopCommands("windows", unit); len(got) != 1 || strings.Join(got[0], " ") != "sc stop "+unit {
		t.Fatalf("windows stop = %v, want sc stop %s", got, unit)
	}
}
