package identity

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"testing"
)

type producer struct {
	name, path, want, migration string
}

// expectedMismatches are temporary and intentionally make completed migration
// visible: removing a stale producer or changing its literal requires removing
// the corresponding entry in the named migration unit.
var expectedMismatches = []producer{
	{"oracle default network", "KNIRVORACLE/internal/oracle/oracle.go", "NetworkID: \"knirv-testnet\"", "7c"},
}

var requiredMismatchNames = map[string]string{
	"oracle default network": "7c",
}

var canonicalProducers = []producer{
	{"server enroll testnet chain", "KNIRVSERVER/internal/cli/cli.go", "\"knirv-testnet-1\"", ""},
	{"server p2p port", "KNIRVSERVER/pkg/knirvchain/manager.go", "P2PPort:       4001", ""},
	{"server manager testnet chain", "KNIRVSERVER/pkg/knirvchain/manager.go", "ChainID:       \"knirv-testnet-1\"", ""},
	{"server testnet gateway", "KNIRVSERVER/pkg/knirvarena/runtime_config.go", "https://testnet-gateway.knirv.com", ""},
	{"server production gateway", "KNIRVSERVER/pkg/knirvarena/runtime_config.go", "https://gateway.knirv.com", ""},
	{"gateway testnet chain", "KNIRVGATEWAY/internal/config/config.go", "ChainIDTestnet = \"knirv-testnet-1\"", ""},
	{"gateway production chain", "KNIRVGATEWAY/internal/config/config.go", "ChainIDMainnet = \"knirv-mainnet\"", ""},
	{"gateway p2p port", "KNIRVGATEWAY/internal/config/config.go", "getEnvInt(\"CHAIN_P2P_PORT\", 4001)", ""},
	{"gateway root role rule", "KNIRVGATEWAY/internal/config/config.go", "CHAIN_NODE_ROLE=Root cannot be combined with CHAIN_CLIENT_ONLY=true", ""},
	{"oracle chain id", "KNIRVORACLE/internal/oracle/oracle.go", "ChainID:   \"knirvoracle-1\"", ""},
	{"oracle production network", "KNIRVORACLE/internal/oracle/config.go", "config.NetworkID = \"knirv-mainnet\"", ""},
	{"chain testnet chain", "KNIRVCHAIN/config/config.go", "cfg.Testnet.ChainID = \"knirv-testnet-1\"", ""},
	{"server development chain", "KNIRVSERVER/config/development.yaml", "chain_id: knirv-1", ""},
	{"server production chain", "KNIRVSERVER/config/production.yaml", "chain_id: knirv-mainnet", ""},
	{"server testnet chain", "KNIRVSERVER/config/testnet.yaml", "chain_id: knirv-testnet-1", ""},
}

var canonicalLiteralCounts = []struct {
	name, path, literal string
	want                int
}{
	{"manager testnet chain", "KNIRVSERVER/pkg/knirvchain/manager.go", "ChainID:       \"knirv-testnet-1\"", 1},
	{"development top-level chain", "KNIRVSERVER/config/development.yaml", "chain_id: knirv-1", 1},
	{"development network chain", "KNIRVSERVER/config/development.yaml", "chain_id: \"knirv-1\"", 1},
	{"production top-level chain", "KNIRVSERVER/config/production.yaml", "chain_id: knirv-mainnet", 1},
	{"production nested chains", "KNIRVSERVER/config/production.yaml", "chain_id: \"knirv-mainnet\"", 2},
	{"testnet top-level chain", "KNIRVSERVER/config/testnet.yaml", "chain_id: knirv-testnet-1", 1},
	{"testnet network chain", "KNIRVSERVER/config/testnet.yaml", "chain_id: \"knirv-testnet-1\"", 1},
	// Stray additive lines: the canonical value is already present, so these
	// must stay at zero. A line appended without replacing the original is
	// otherwise invisible to the counts above.
	{"production stray top-level development chain", "KNIRVSERVER/config/production.yaml", "chain_id: knirv-1", 0},
	{"production stray nested development chain", "KNIRVSERVER/config/production.yaml", "chain_id: \"knirv-1\"", 0},
}

func repositoryRoot(t *testing.T) string {
	t.Helper()
	if root := os.Getenv("KNIRV_IDENTITY_TEST_ROOT"); root != "" {
		return root
	}
	_, here, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate consistency test")
	}
	// internal/identity -> KNIRVSERVER -> packages
	return filepath.Clean(filepath.Join(filepath.Dir(here), "..", "..", ".."))
}

func TestProducerConsistency(t *testing.T) {
	root := repositoryRoot(t)
	for _, p := range append(append([]producer{}, canonicalProducers...), expectedMismatches...) {
		contents, err := os.ReadFile(filepath.Join(root, p.path))
		if err != nil {
			t.Fatalf("%s: read %s: %v", p.name, p.path, err)
		}
		if !strings.Contains(string(contents), p.want) {
			if p.migration != "" {
				t.Fatalf("%s changed; remove its expected mismatch entry when migration %s lands", p.name, p.migration)
			}
			t.Fatalf("%s no longer contains canonical producer %q", p.name, p.want)
		}
	}
}

func TestExpectedMismatchInventory(t *testing.T) {
	got := make(map[string]string, len(expectedMismatches))
	for _, p := range expectedMismatches {
		if p.migration == "" {
			t.Fatalf("%s has no owning migration unit", p.name)
		}
		if _, duplicate := got[p.name]; duplicate {
			t.Fatalf("duplicate expected mismatch %q", p.name)
		}
		got[p.name] = p.migration
	}
	if len(got) != len(requiredMismatchNames) {
		t.Fatalf("expected mismatch inventory has %d entries, want %d", len(got), len(requiredMismatchNames))
	}
	for name, migration := range requiredMismatchNames {
		if got[name] != migration {
			t.Fatalf("expected mismatch %q migration = %q, want %q", name, got[name], migration)
		}
	}
}

func TestCanonicalProducerLiteralCounts(t *testing.T) {
	root := repositoryRoot(t)
	for _, check := range canonicalLiteralCounts {
		contents, err := os.ReadFile(filepath.Join(root, check.path))
		if err != nil {
			t.Fatalf("%s: read %s: %v", check.name, check.path, err)
		}
		if got := strings.Count(string(contents), check.literal); got != check.want {
			t.Fatalf("%s occurrences = %d, want %d", check.name, got, check.want)
		}
	}
}

var identityLiteralPattern = regexp.MustCompile(`(NetworkID|ChainID):\s*\\?"([^"\\]+)\\?"`)

// yamlChainLiteralPattern matches knirv-* chain_id values in producer YAML,
// bare or quoted, at any indentation. Non-knirv chain_id keys (validation-*,
// transaction-*, testnet, test-chain) belong to other subsystems and are skipped.
var yamlChainLiteralPattern = regexp.MustCompile(`(?m)^\s*chain_id:\s*["']?(knirv-[^"'\s#]+)`)

// TestProducerYAMLChainLiteralsSingleValue fails when any knirv-* chain_id value
// other than the file's canonical one appears, including an additive line that
// leaves the canonical line intact.
func TestProducerYAMLChainLiteralsSingleValue(t *testing.T) {
	root := repositoryRoot(t)
	canonical := map[string]string{
		"KNIRVSERVER/config/development.yaml": "knirv-1",
		"KNIRVSERVER/config/production.yaml":  "knirv-mainnet",
		"KNIRVSERVER/config/testnet.yaml":     "knirv-testnet-1",
	}
	for path, want := range canonical {
		contents, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		found := make(map[string]bool)
		for _, match := range yamlChainLiteralPattern.FindAllStringSubmatch(string(contents), -1) {
			found[match[1]] = true
		}
		if len(found) != 1 || !found[want] {
			values := make([]string, 0, len(found))
			for value := range found {
				values = append(values, value)
			}
			sort.Strings(values)
			t.Fatalf("%s knirv-* chain_id values = %v, want only %q", path, values, want)
		}
	}
}

var chainAssignPattern = regexp.MustCompile(`(?:NetworkID|ChainID\w*)\s*[:=]\s*\\?"(knirv[^"\\]*)\\?"`)

var canonicalChainValuePattern = regexp.MustCompile(`knirv[a-z]*-[a-z0-9-]+`)

// TestProducerChainAssignmentsWithinCanonicalSet fails when a Go producer assigns
// a NetworkID/ChainID value that its own canonical producer entries do not name.
// The conflict check above needs two distinct values under one field, so a
// stray single literal (e.g. an appended ChainID "knirv-1" in a file whose only
// other chain literal uses "=") would otherwise pass.
func TestProducerChainAssignmentsWithinCanonicalSet(t *testing.T) {
	root := repositoryRoot(t)
	allowed := make(map[string]map[string]bool)
	for _, p := range append(append([]producer{}, canonicalProducers...), expectedMismatches...) {
		if allowed[p.path] == nil {
			allowed[p.path] = make(map[string]bool)
		}
		for _, value := range canonicalChainValuePattern.FindAllString(p.want, -1) {
			allowed[p.path][value] = true
		}
	}
	for path, values := range allowed {
		if !strings.HasSuffix(path, ".go") {
			continue
		}
		contents, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		for _, match := range chainAssignPattern.FindAllStringSubmatch(string(contents), -1) {
			if !values[match[1]] {
				t.Fatalf("%s assigns chain literal %q, which its canonical producer entries do not name", path, match[1])
			}
		}
	}
}

func TestProducerIdentityLiterals(t *testing.T) {
	root := repositoryRoot(t)
	for _, p := range append(append([]producer{}, canonicalProducers...), expectedMismatches...) {
		contents, err := os.ReadFile(filepath.Join(root, p.path))
		if err != nil {
			t.Fatalf("%s: read %s: %v", p.name, p.path, err)
		}
		for _, field := range []string{"NetworkID", "ChainID"} {
			found := make(map[string]bool)
			for _, match := range identityLiteralPattern.FindAllStringSubmatch(string(contents), -1) {
				if match[1] == field {
					found[match[2]] = true
				}
			}
			if len(found) <= 1 {
				continue
			}
			values := make([]string, 0, len(found))
			for value := range found {
				values = append(values, value)
			}
			sort.Strings(values)
			t.Fatalf("%s has conflicting %s literals %v", p.name, field, values)
		}
	}
}
