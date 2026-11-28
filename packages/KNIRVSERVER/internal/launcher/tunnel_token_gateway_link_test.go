package launcher

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/scanner"
	"go/token"
	"hash"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// This file links the launcher's duplicated tunnel-token predicates to their sources by a
// mechanical fingerprint. Two predicates are linked:
//
//   - the gateway reader, KNIRVGATEWAY internal/cloudflare (tunnel_token_file.go, tunnel_token_owner.go,
//     tunnel_token_owner_unix.go): the rules that decide whether a token file is read at all;
//   - the writer, KNIRVSERVER pkg/knirvgateway tunnel_token_file.go (validateTunnelTokenValue):
//     the rules that decide whether the launcher writes a token the gateway will accept.
//
// Coverage of the gateway fingerprint: the full body of readTunnelTokenFile and
// readTunnelTokenFileChecked (every statement, including the final return, the owner and mode checks,
// the size and newline handling, and the blank and NUL checks); checkTunnelTokenFileMode and errKindOnly;
// checkTunnelTokenOwner and checkOwner (the ownership rule); tunnelTokenEffectiveUID (the gateway's
// effective uid, the second input to the ownership rule: a stand-in value here changes who is accepted);
// tunnelTokenFileUID and tunnelTokenOwnerCheckSupported (the unix uid source); the size constant
// maxTunnelTokenFileBytes.
//
// Every gateway function on the acceptance and refusal path of readTunnelTokenFile is in gatewayRules.
// The fingerprint hashes each covered item's body (or the var spec's value), so an edit to any of them
// moves it.
//
// NOT covered: describeTokenFileMode (message text only), the non-unix owner stub
// (tunnel_token_owner_other.go: a build-tagged file this test does not parse), and any function the
// predicate does not call. A change in those is not detected here.
//
// Coverage of the writer fingerprint: validateTunnelTokenValue and maxTunnelTokenBytes.
//
// Hashing rules, for both: comments and layout are ignored; every string literal in the code is
// hashed by its value, except the message of an error constructor (fmt.Errorf, errors.New), which
// is ignored. So a message-only change does not move the fingerprint, but a changed rule, constant,
// check, or helper does.
//
// Missing sources: a standalone checkout has no KNIRVGATEWAY, so the gateway tests skip. Set
// KNIRV_REQUIRE_GATEWAY_LINK=1 (CI does) to make a missing source a FAILURE instead. The writer
// source is always present in KNIRV_NETWORK and is never skipped.

// requireGatewayLinkEnv turns a missing gateway source from a skip into a failure when set to "1".
const requireGatewayLinkEnv = "KNIRV_REQUIRE_GATEWAY_LINK"

// gatewayTunnelTokenReaderPath is the gateway's reader, relative to this package directory
// (packages/KNIRVSERVER/internal/launcher). It exists only in a full KNIRV_NETWORK checkout.
var gatewayTunnelTokenReaderPath = filepath.Join("..", "..", "..", "KNIRVGATEWAY", "internal", "cloudflare", "tunnel_token_file.go")

// gatewayTunnelTokenOwnerPath and gatewayTunnelTokenOwnerUnixPath hold the owner rule and uid source.
var gatewayTunnelTokenOwnerPath = filepath.Join("..", "..", "..", "KNIRVGATEWAY", "internal", "cloudflare", "tunnel_token_owner.go")
var gatewayTunnelTokenOwnerUnixPath = filepath.Join("..", "..", "..", "KNIRVGATEWAY", "internal", "cloudflare", "tunnel_token_owner_unix.go")

// writerTunnelTokenPath is the KNIRVSERVER pkg/knirvgateway writer predicate (validateTunnelTokenValue).
var writerTunnelTokenPath = filepath.Join("..", "..", "pkg", "knirvgateway", "tunnel_token_file.go")

// gatewayPredicateFingerprintPinned is the fingerprint of the gateway's tunnel-token rules at the time
// the launcher's duplicated predicate (gatewayRefusesTunnelToken in tunnel_token_relation_test.go) was
// last verified against them. A change to a covered rule fails TestGatewayPredicateFingerprintPinned
// until the duplicate is re-verified and this constant is updated.
const gatewayPredicateFingerprintPinned = "4edd547198ab02877659427e9353bdc570668b3e32683ce85c05917d6e9bf6b9"

// writerPredicateFingerprintPinned is the same link for the writer predicate (validateTunnelTokenValue
// in pkg/knirvgateway), which must refuse everything the gateway refuses.
const writerPredicateFingerprintPinned = "3f00bae9d03de84f108694b8c4489e786d204160a9a3e2642d545b83bebbe838"

// ruleRef names one top-level function or constant that the fingerprint covers. file is a key of the
// source map passed to fingerprintRules.
type ruleRef struct {
	file string
	name string
}

// gatewayRules is the covered set of the gateway fingerprint (see the coverage note above).
func gatewayRules() []ruleRef {
	return []ruleRef{
		{file: "gateway", name: "maxTunnelTokenFileBytes"},
		{file: "gateway", name: "readTunnelTokenFile"},
		{file: "gateway", name: "readTunnelTokenFileChecked"},
		{file: "gateway", name: "checkTunnelTokenFileMode"},
		{file: "gateway", name: "errKindOnly"},
		{file: "owner", name: "checkTunnelTokenOwner"},
		{file: "owner", name: "checkOwner"},
		{file: "owner", name: "tunnelTokenEffectiveUID"},
		{file: "ownerUnix", name: "tunnelTokenFileUID"},
		{file: "ownerUnix", name: "tunnelTokenOwnerCheckSupported"},
	}
}

// writerRules is the covered set of the writer fingerprint.
func writerRules() []ruleRef {
	return []ruleRef{
		{file: "writer", name: "maxTunnelTokenBytes"},
		{file: "writer", name: "validateTunnelTokenValue"},
	}
}

// fingerprintRules hashes the covered items. Each item is parsed from its source, located by name,
// and hashed as its token stream (comments and layout dropped, string literals written as "S") plus
// the value of each string literal outside error constructors.
func fingerprintRules(srcs map[string][]byte, refs []ruleRef) (string, error) {
	h := sha256.New()
	for _, r := range refs {
		src, ok := srcs[r.file]
		if !ok {
			return "", fmt.Errorf("no source for %s", r.file)
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, r.file, src, 0)
		if err != nil {
			return "", err
		}
		node, err := findTopLevel(file, r.name)
		if err != nil {
			return "", fmt.Errorf("%s: %w", r.file, err)
		}
		fmt.Fprintf(h, "rule|%s\n", r.name)
		writeNormalisedTokens(h, fset, src, node.Pos(), node.End())
		writeLiterals(h, node)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// findTopLevel returns the top-level function (non-method) or value spec called name.
func findTopLevel(file *ast.File, name string) (ast.Node, error) {
	for _, d := range file.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if d.Recv == nil && d.Name.Name == name {
				return d, nil
			}
		case *ast.GenDecl:
			for _, s := range d.Specs {
				vs, ok := s.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for _, n := range vs.Names {
					if n.Name == name {
						return vs, nil
					}
				}
			}
		}
	}
	return nil, fmt.Errorf("%s not found", name)
}

// writeLiterals hashes the value of every string literal under n, except the message of an error
// constructor. Those literals carry rule values, such as the rejected bytes in strings.ContainsAny,
// so they are hashed; the wording of a refusal is not.
func writeLiterals(h hash.Hash, n ast.Node) {
	ast.Inspect(n, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok && isErrorConstructor(call) {
			return false
		}
		if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
			fmt.Fprintf(h, "lit|%s\n", lit.Value)
		}
		return true
	})
}

// isErrorConstructor reports whether call is fmt.Errorf or errors.New.
func isErrorConstructor(call *ast.CallExpr) bool {
	se, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := se.X.(*ast.Ident)
	return ok && ((pkg.Name == "fmt" && se.Sel.Name == "Errorf") || (pkg.Name == "errors" && se.Sel.Name == "New"))
}

// writeNormalisedTokens writes the scanned tokens of the source between from and to. Comments and
// automatic semicolons are skipped; every string literal is written as "S" so its text is ignored.
func writeNormalisedTokens(h hash.Hash, fset *token.FileSet, src []byte, from, to token.Pos) {
	f := fset.File(from)
	sub := src[f.Offset(from):f.Offset(to)]
	tf := fset.AddFile("", -1, len(sub))
	var s scanner.Scanner
	s.Init(tf, sub, nil, 0)
	for {
		_, tok, lit := s.Scan()
		if tok == token.EOF {
			break
		}
		if tok == token.SEMICOLON && lit == "\n" {
			continue
		}
		if tok == token.STRING {
			lit = "S"
		}
		fmt.Fprintf(h, "%s|%s\n", tok.String(), lit)
	}
}

// resolveLinkSources reads every path. A missing file returns an error when flag is "1" (CI), and
// otherwise a skip reason. It is pure apart from the reads, so the decision is testable directly.
func resolveLinkSources(paths map[string]string, flag string) (map[string][]byte, string, error) {
	out := make(map[string][]byte, len(paths))
	for key, p := range paths {
		src, err := os.ReadFile(p)
		if os.IsNotExist(err) {
			msg := fmt.Sprintf("source not found at %s: standalone checkout, the launcher predicate is not linked to KNIRVGATEWAY (set %s=1 to fail instead)", p, requireGatewayLinkEnv)
			if flag == "1" {
				return nil, "", errors.New(msg)
			}
			return nil, msg, nil
		}
		if err != nil {
			return nil, "", fmt.Errorf("read %s: %w", p, err)
		}
		out[key] = src
	}
	return out, "", nil
}

// loadLinkSources resolves the sources for a test, skipping or failing when one is missing.
func loadLinkSources(t *testing.T, paths map[string]string) map[string][]byte {
	t.Helper()
	srcs, skip, err := resolveLinkSources(paths, os.Getenv(requireGatewayLinkEnv))
	if err != nil {
		t.Fatal(err)
	}
	if skip != "" {
		t.Skip(skip)
	}
	return srcs
}

// gatewayLinkPaths are the sources of the gateway fingerprint.
func gatewayLinkPaths() map[string]string {
	return map[string]string{
		"gateway":   gatewayTunnelTokenReaderPath,
		"owner":     gatewayTunnelTokenOwnerPath,
		"ownerUnix": gatewayTunnelTokenOwnerUnixPath,
	}
}

// checkLinkPin compares a computed fingerprint with its pinned value and returns the instruction
// message on drift.
func checkLinkPin(name, got, pinned string, paths ...string) error {
	if got == pinned {
		return nil
	}
	return fmt.Errorf("the %s value rules changed (fingerprint %s, pinned %s). "+
		"Re-verify the duplicated launcher predicate against %s, then update the pinned constant to %s.",
		name, got, pinned, strings.Join(paths, ", "), got)
}

// fpEdit is one semantic change applied to a copy of a source. moves says whether the fingerprint
// must change for it (a rule, constant, or check change) or must stay the same (a message or comment).
type fpEdit struct {
	name  string
	file  string
	old   string
	new   string
	moves bool
}

// checkFingerprintEdits applies each edit to an in-memory copy of its source and returns one line
// for every edit whose fingerprint behaviour is not what it declares. A fixture that does not occur
// exactly once is also a failure. The source map itself is not changed.
func checkFingerprintEdits(srcs map[string][]byte, refs []ruleRef, base string, edits []fpEdit) []string {
	var failures []string
	for _, e := range edits {
		src, ok := srcs[e.file]
		if !ok {
			failures = append(failures, e.name+": no source "+e.file)
			continue
		}
		s := string(src)
		if n := strings.Count(s, e.old); n != 1 {
			failures = append(failures, fmt.Sprintf("%s: fixture text occurs %d times, want 1", e.name, n))
			continue
		}
		mutated := make(map[string][]byte, len(srcs))
		for k, v := range srcs {
			mutated[k] = v
		}
		mutated[e.file] = []byte(strings.Replace(s, e.old, e.new, 1))
		fp, err := fingerprintRules(mutated, refs)
		if err != nil {
			failures = append(failures, fmt.Sprintf("%s: fingerprint of mutated source: %v", e.name, err))
			continue
		}
		if moved := fp != base; moved != e.moves {
			failures = append(failures, fmt.Sprintf("%s: fingerprint moved=%v, want %v", e.name, moved, e.moves))
		}
	}
	return failures
}

// gatewaySensitivityEdits are the semantic and cosmetic changes to the gateway source. The six named
// rule changes must move the fingerprint; the message and comment edits must not.
func gatewaySensitivityEdits() []fpEdit {
	const gw, owner = "gateway", "owner"
	return []fpEdit{
		{"message-only edit", gw, `must hold one line; refusing`, `must hold one line; refusing.`, false},
		{"comment-only edit", gw, `returns the tunnel token stored at path. It is fail`, `returns the tunnel token stored at path; It is fail`, false},
		{"rule: rejected byte added (tab)", gw, `strings.ContainsAny(token, "\r\n\x00")`, `strings.ContainsAny(token, "\r\n\x00\t")`, true},
		{"rule: NUL refusal dropped", gw, `strings.ContainsAny(token, "\r\n\x00")`, `strings.ContainsAny(token, "\r\n")`, true},
		{"rule: whitespace check loosened", gw, `strings.TrimSpace(token) == ""`, `token == ""`, true},
		{"rule: trailing-newline trim changed", gw, `strings.TrimSuffix(string(data), "\n")`, `strings.TrimSuffix(string(data), "\r\n")`, true},
		{"constant: size cap changed", gw, `maxTunnelTokenFileBytes = 4 << 10`, `maxTunnelTokenFileBytes = 4 << 11`, true},
		{"final return value changed", gw, `return token, nil`, `return strings.TrimSpace(token), nil`, true},
		{"check: owner check dropped", gw, `if err := checkTunnelTokenOwner(path, st); err != nil {`, `if err := error(nil); err != nil {`, true},
		{"check: mode check dropped", gw, `if err := checkTunnelTokenFileMode(path, st); err != nil {`, `if err := error(nil); err != nil {`, true},
		{"check: mode mask widened to 0644", gw, `mode.Perm()&^0o600 != 0`, `mode.Perm()&^0o644 != 0`, true},
		{"helper: owner rule loosened", owner, `if uid == 0 || uid == euid {`, `if uid == 0 {`, true},
		{"uid source: effective uid replaced by a constant", owner, `var tunnelTokenEffectiveUID = os.Geteuid`, `var tunnelTokenEffectiveUID = func() int { return 0 }`, true},
		{"check: owner check passes a shifted effective uid", owner, `return checkOwner(path, uid, tunnelTokenEffectiveUID())`, `return checkOwner(path, uid, tunnelTokenEffectiveUID()+1)`, true},
	}
}

// writerSensitivityEdits are the same kinds of edit for the writer predicate.
func writerSensitivityEdits() []fpEdit {
	const w = "writer"
	return []fpEdit{
		{"message-only edit", w, `gateway tunnel token is empty; refusing`, `gateway tunnel token is empty; refusing.`, false},
		{"constant: length cap changed", w, `maxTunnelTokenBytes = 4 << 10`, `maxTunnelTokenBytes = 4 << 11`, true},
		{"rule: control-byte check loosened", w, `b < 0x20 || b == 0x7f`, `b < 0x20`, true},
		{"check: leading/trailing whitespace check dropped", w, `if strings.TrimSpace(token) != token {`, `if false {`, true},
	}
}

// TestGatewayPredicateFingerprintPinned is the mechanical link between the launcher's duplicated
// gateway predicate and the gateway source. Skips when the gateway source is absent, unless
// KNIRV_REQUIRE_GATEWAY_LINK=1, in which case it fails.
func TestGatewayPredicateFingerprintPinned(t *testing.T) {
	srcs := loadLinkSources(t, gatewayLinkPaths())
	got, err := fingerprintRules(srcs, gatewayRules())
	if err != nil {
		t.Fatalf("fingerprint the gateway reader: %v", err)
	}
	if err := checkLinkPin("gateway tunnel-token", got, gatewayPredicateFingerprintPinned, gatewayTunnelTokenReaderPath, gatewayTunnelTokenOwnerPath); err != nil {
		t.Fatal(err)
	}
}

// TestGatewayPredicateFingerprintSensitivity checks the fingerprint itself on the real gateway
// source: each semantic edit moves it, each cosmetic edit does not. Skips like the test above.
func TestGatewayPredicateFingerprintSensitivity(t *testing.T) {
	srcs := loadLinkSources(t, gatewayLinkPaths())
	base, err := fingerprintRules(srcs, gatewayRules())
	if err != nil {
		t.Fatalf("fingerprint: %v", err)
	}
	if failures := checkFingerprintEdits(srcs, gatewayRules(), base, gatewaySensitivityEdits()); len(failures) > 0 {
		t.Fatalf("gateway fingerprint sensitivity:\n%s", strings.Join(failures, "\n"))
	}
}

// TestWriterPredicateFingerprintPinned is the same link for the writer predicate in pkg/knirvgateway.
// The writer source is always present in KNIRV_NETWORK, so this test does not skip.
func TestWriterPredicateFingerprintPinned(t *testing.T) {
	srcs := loadLinkSources(t, map[string]string{"writer": writerTunnelTokenPath})
	got, err := fingerprintRules(srcs, writerRules())
	if err != nil {
		t.Fatalf("fingerprint the writer predicate: %v", err)
	}
	if err := checkLinkPin("writer tunnel-token", got, writerPredicateFingerprintPinned, writerTunnelTokenPath); err != nil {
		t.Fatal(err)
	}
}

// TestWriterPredicateFingerprintSensitivity checks the writer fingerprint on the real source.
func TestWriterPredicateFingerprintSensitivity(t *testing.T) {
	srcs := loadLinkSources(t, map[string]string{"writer": writerTunnelTokenPath})
	base, err := fingerprintRules(srcs, writerRules())
	if err != nil {
		t.Fatalf("fingerprint: %v", err)
	}
	if failures := checkFingerprintEdits(srcs, writerRules(), base, writerSensitivityEdits()); len(failures) > 0 {
		t.Fatalf("writer fingerprint sensitivity:\n%s", strings.Join(failures, "\n"))
	}
}

// TestGatewayLinkMetaChecks tests the decision helpers the link tests rely on. Each mutation of a
// decision point must make one of these fail.
func TestGatewayLinkMetaChecks(t *testing.T) {
	// The pin comparison: equal values pass, a wrong pin must fail.
	if err := checkLinkPin("x", "a", "a", "p"); err != nil {
		t.Errorf("equal pin rejected: %v", err)
	}
	if err := checkLinkPin("x", "a", "b", "p"); err == nil {
		t.Error("a wrong pin was accepted: the pin comparison is not enforced")
	}

	// The missing-source decision: with the flag a missing file fails; without it, it skips.
	missing := map[string]string{"k": filepath.Join(t.TempDir(), "absent.go")}
	if _, _, err := resolveLinkSources(missing, "1"); err == nil {
		t.Errorf("%s=1 with a missing source did not fail", requireGatewayLinkEnv)
	}
	for _, flag := range []string{"", "0", "true"} {
		if _, skip, err := resolveLinkSources(missing, flag); err != nil || skip == "" {
			t.Errorf("flag %q with a missing source: skip=%q err=%v, want a skip", flag, skip, err)
		}
	}
	present := map[string]string{"k": filepath.Join(t.TempDir(), "present.go")}
	if err := os.WriteFile(present["k"], []byte("package x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if srcs, skip, err := resolveLinkSources(present, "1"); err != nil || skip != "" || string(srcs["k"]) != "package x\n" {
		t.Errorf("a present source with the flag: skip=%q err=%v", skip, err)
	}

	// The sensitivity check itself: a no-op edit that declares it must move is a failure, a cap
	// change that declares it must not move is a failure, and a real move that is declared is not.
	srcs := loadLinkSources(t, gatewayLinkPaths())
	base, err := fingerprintRules(srcs, gatewayRules())
	if err != nil {
		t.Fatalf("fingerprint: %v", err)
	}
	if f := checkFingerprintEdits(srcs, gatewayRules(), base, []fpEdit{
		{"noop declared as a move", "gateway", `return token, nil`, `return token, nil`, true},
	}); len(f) != 1 {
		t.Errorf("a no-op edit declared as a move was not reported: %v", f)
	}
	if f := checkFingerprintEdits(srcs, gatewayRules(), base, []fpEdit{
		{"cap change declared as no move", "gateway", `maxTunnelTokenFileBytes = 4 << 10`, `maxTunnelTokenFileBytes = 4 << 11`, false},
	}); len(f) != 1 {
		t.Errorf("a cap change declared as no move was not reported: %v", f)
	}
	if f := checkFingerprintEdits(srcs, gatewayRules(), base, []fpEdit{
		{"cap change declared as a move", "gateway", `maxTunnelTokenFileBytes = 4 << 10`, `maxTunnelTokenFileBytes = 4 << 11`, true},
	}); len(f) != 0 {
		t.Errorf("a declared cap move was reported as a failure: %v", f)
	}
}
