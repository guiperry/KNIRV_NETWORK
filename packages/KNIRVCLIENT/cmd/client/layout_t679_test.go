package main

// T-679 layout and wiring tests (t2f, scratch). They pin the acceptance the brief
// names: no package-main files at the client root, the main package in cmd/client,
// gui.go's embed at internal/ui/assets, Makefile build lines on ./cmd/client, and
// the -X ldflags still on package main. Paths are relative to cmd/client (../..).

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const t679Root = "../.."

func t679Read(t *testing.T, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(t679Root, rel))
	if err != nil {
		t.Fatalf("read %s: %v", rel, err)
	}
	return string(b)
}

// t679BadBuildLine reports a go build line whose -o target is followed by a bare
// "." package (the pre-move form). Used on Makefile lines and as a failure-path probe.
var t679BadBuildLine = regexp.MustCompile(`-o \S+ \.(;)?( *\\)?$`)

func TestT679RootHasNoGoFiles(t *testing.T) {
	got, err := filepath.Glob(filepath.Join(t679Root, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("client root must hold no .go files after the move, found %v", got)
	}
}

func TestT679MovedFilesPresent(t *testing.T) {
	for _, f := range []string{
		"main.go", "main_test.go", "client_mode.go", "cloud.go", "gui_bridge.go", "keys.go",
		"prompt.go", "installer_runtime_t808_test.go", "ports_conflict_test.go",
	} {
		if _, err := os.Stat(filepath.Join(t679Root, "cmd", "client", f)); err != nil {
			t.Errorf("cmd/client/%s missing: %v", f, err)
		}
	}
}

func TestT679AssetsEmbedInInternalUI(t *testing.T) {
	if _, err := os.Stat(filepath.Join(t679Root, "internal", "ui", "assets", "icon.png")); err != nil {
		t.Fatalf("internal/ui/assets/icon.png missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(t679Root, "assets")); err == nil {
		t.Errorf("root assets/ must be gone (duplicate of internal/ui/assets)")
	}
	if !strings.Contains(t679Read(t, "internal/ui/gui.go"), "//go:embed assets/icon.png") {
		t.Errorf("gui.go lost its go:embed assets/icon.png")
	}
}

func TestT679MakefileBuildLinesTargetCmdClient(t *testing.T) {
	mk := t679Read(t, "Makefile")
	var targets int
	for i, line := range strings.Split(mk, "\n") {
		if t679BadBuildLine.MatchString(line) {
			t.Errorf("Makefile:%d still builds the root package: %q", i+1, line)
		}
		if strings.Contains(line, "$(GO) build") || strings.Contains(line, "-o $(BUILD_DIR)/") {
			if strings.Contains(line, "./cmd/client") {
				targets++
			}
		}
	}
	// build + linux amd64/arm64 + darwin amd64/arm64 + windows amd64/arm64 (one per line)
	// is 7 build lines (the -o lines); the count below is exact for the patch of record.
	if targets < 7 {
		t.Errorf("want >= 7 build lines on ./cmd/client, got %d", targets)
	}
}

func TestT679LDFlagsStayOnPackageMain(t *testing.T) {
	mk := t679Read(t, "Makefile")
	for _, sym := range []string{"-X main.Version=", "-X main.GitCommit=", "-X main.BuildTime="} {
		if !strings.Contains(mk, sym) {
			t.Errorf("Makefile lost %q; ldflags must stay on package main", sym)
		}
	}
}

// Failure-path probe: the checker must flag the pre-move form and pass the new form.
func TestT679BadBuildLineProbe(t *testing.T) {
	bad := []string{
		"\t$(GO) build -trimpath -ldflags \"$(LDFLAGS)\" -o $(BUILD_DIR)/$(BINARY) .",
		"\t  -o $(BUILD_DIR)/$(BINARY)-windows-arm64.exe .; \\",
	}
	good := []string{
		"\t$(GO) build -trimpath -ldflags \"$(LDFLAGS)\" -o $(BUILD_DIR)/$(BINARY) ./cmd/client",
		"\t    -o $(BUILD_DIR)/$(BINARY)-windows-arm64.exe ./cmd/client; \\",
	}
	for _, l := range bad {
		if !t679BadBuildLine.MatchString(l) {
			t.Errorf("probe missed pre-move line %q", l)
		}
	}
	for _, l := range good {
		if t679BadBuildLine.MatchString(l) {
			t.Errorf("probe flagged post-move line %q", l)
		}
	}
}
