package proctor

import (
	"go/parser"
	"go/token"
	"sort"
	"strconv"
	"testing"
)

// disallowedImports returns the imports of one source text that are not in the allow-list.
func disallowedImports(t *testing.T, src string, allowed map[string]bool) []string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "synthetic.go", src, parser.ImportsOnly)
	if err != nil {
		t.Fatal(err)
	}
	var bad []string
	for _, imp := range f.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			t.Fatal(err)
		}
		if !allowed[path] {
			bad = append(bad, path)
		}
	}
	sort.Strings(bad)
	return bad
}

// NEGATIVE CONTROL (Q506 T2 FIX): widening the allow-list by math/big must not open
// the door to crypto, signing or key-holding code. The same list the package guard
// uses still rejects each of these, and still accepts math/big.
func TestPackageImportGuardStillForbidsCryptoAndSigning(t *testing.T) {
	for _, path := range []string{
		"crypto/sha256", "crypto/ed25519", "crypto/ecdsa", "crypto/rand", "crypto/hmac",
		"crypto/x509", "crypto/sha512", "crypto/subtle", "golang.org/x/crypto/sha3", "golang.org/x/crypto/ed25519",
		"math/rand", "math/rand/v2", "math/bits", "math/cmplx", "hash/fnv", "crypto",
		"github.com/guiperry/knirv-sdk-go/signing", "github.com/ethereum/go-ethereum/crypto",
		"github.com/knirvcorp/knirvserver/internal/cortex/connection",
	} {
		src := "package x\nimport _ " + strconv.Quote(path) + "\n"
		if got := disallowedImports(t, src, packageImportAllowList); len(got) != 1 || got[0] != path {
			t.Errorf("the guard did not reject %q (flagged %v)", path, got)
		}
	}
	if got := disallowedImports(t, "package x\nimport (\n\t\"errors\"\n\t\"math/big\"\n\t\"fmt\"\n)\n", packageImportAllowList); len(got) != 0 {
		t.Errorf("the guard rejects allowed imports: %v", got)
	}
	// The list is exactly the audited one: a stray extra entry fails here.
	if len(packageImportAllowList) != 6 {
		t.Errorf("allow-list has %d entries, want the 6 audited ones", len(packageImportAllowList))
	}
}
