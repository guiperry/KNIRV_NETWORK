// verify-sdk-core checks every server copy and pin for the SDK WASM core.
package main

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

var sha256Record = regexp.MustCompile(`^[0-9a-f]{64}  knirv_core\.wasm$`)

type location struct {
	path string
	line int
}

func (l location) String() string { return fmt.Sprintf("%s:%d", l.path, l.line) }

type value struct {
	location location
	text     string
}
type coreValues struct{ stampVersion, stampDigest, launcherVersion, launcherDigest, pluginVersion, pluginDigest, launcherWASM, pluginWASM, sourceWASM, sourceSHA value }
type invariantError struct{ mismatches []string }

func (e *invariantError) Error() string {
	return "verify-sdk-core: SDK core invariant failed\n" + strings.Join(e.mismatches, "\n")
}

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }
func run(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("verify-sdk-core", flag.ContinueOnError)
	flags.SetOutput(stderr)
	serverDir := flags.String("server-dir", ".", "KNIRVSERVER directory")
	sdkDir := flags.String("sdk-dir", "", "KNIRVSDK directory (defaults to ../KNIRVSDK from server-dir)")
	warn := flags.Bool("warn", false, "report repairable drift without failing")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	err := verify(*serverDir, *sdkDir)
	if err == nil {
		fmt.Fprintln(stdout, "verify-sdk-core: all SDK core pins and embedded copies match")
		return 0
	}
	if *warn {
		var invariant *invariantError
		if errors.As(err, &invariant) {
			for _, mismatch := range invariant.mismatches {
				if strings.HasPrefix(mismatch, "source WASM digest") || strings.HasPrefix(mismatch, "source SHA-256 record") {
					fmt.Fprintf(stderr, "verify-sdk-core: sync cannot repair: %s\n", mismatch)
				} else {
					fmt.Fprintf(stderr, "verify-sdk-core: sync will repair: %s\n", mismatch)
				}
			}
			return 0
		}
	}
	fmt.Fprintln(stderr, err)
	return 1
}
func verify(serverDir, sdkDir string) error {
	if sdkDir == "" {
		sdkDir = filepath.Join(serverDir, "..", "KNIRVSDK")
	}
	values, err := readValues(serverDir, sdkDir)
	if err != nil {
		return err
	}
	var mismatches []string
	compare := func(name string, got, want value) {
		if got.text != want.text {
			mismatches = append(mismatches, fmt.Sprintf("%-25s %s = %q; stamp %s = %q", name, got.location, got.text, want.location, want.text))
		}
	}
	compare("launcher version", values.launcherVersion, values.stampVersion)
	compare("launcher digest", values.launcherDigest, values.stampDigest)
	compare("plugin version", values.pluginVersion, values.stampVersion)
	compare("plugin digest", values.pluginDigest, values.stampDigest)
	compare("launcher WASM digest", values.launcherWASM, values.stampDigest)
	compare("plugin WASM digest", values.pluginWASM, values.stampDigest)
	compare("source WASM digest", values.sourceWASM, values.stampDigest)
	compare("source SHA-256 record", values.sourceSHA, values.stampDigest)
	if len(mismatches) == 0 {
		return nil
	}
	return &invariantError{mismatches: mismatches}
}
func readValues(serverDir, sdkDir string) (coreValues, error) {
	stamp := filepath.Join(sdkDir, "go-package", "internal", "core", "stamp.go")
	launcher := filepath.Join(serverDir, "pkg", "embedded", "knirvbao", "embedded.go")
	plugin := filepath.Join(serverDir, "pkg", "embedded", "knirvbao", "plugin", "core.go")
	launcherWASM := filepath.Join(serverDir, "pkg", "embedded", "knirvbao", "assets", "knirv_core.wasm")
	pluginWASM := filepath.Join(serverDir, "pkg", "embedded", "knirvbao", "plugin", "assets", "knirv_core.wasm")
	stampVersion, err := goValue(stamp, "Version")
	if err != nil {
		return coreValues{}, err
	}
	stampDigest, err := goValue(stamp, "Digest")
	if err != nil {
		return coreValues{}, err
	}
	launcherVersion, err := goValue(launcher, "SDKCoreVersion")
	if err != nil {
		return coreValues{}, err
	}
	launcherDigest, err := goValue(launcher, "SDKCoreDigest")
	if err != nil {
		return coreValues{}, err
	}
	pluginVersion, err := goValue(plugin, "embeddedCoreVersion")
	if err != nil {
		return coreValues{}, err
	}
	pluginDigest, err := goValue(plugin, "embeddedCoreDigest")
	if err != nil {
		return coreValues{}, err
	}
	launcherDigestValue, err := wasmDigest(launcherWASM)
	if err != nil {
		return coreValues{}, err
	}
	pluginDigestValue, err := wasmDigest(pluginWASM)
	if err != nil {
		return coreValues{}, err
	}
	sourceWASM := filepath.Join(sdkDir, "dist", stampVersion.text, "knirv_core.wasm")
	sourceDigestValue, err := wasmDigest(sourceWASM)
	if err != nil {
		return coreValues{}, err
	}
	sourceSHA, err := shaRecord(sourceWASM + ".sha256")
	if err != nil {
		return coreValues{}, err
	}
	return coreValues{stampVersion, stampDigest, launcherVersion, launcherDigest, pluginVersion, pluginDigest, launcherDigestValue, pluginDigestValue, sourceDigestValue, sourceSHA}, nil
}
func goValue(path, name string) (value, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		return value{}, fmt.Errorf("verify-sdk-core: parse %s: %w", path, err)
	}
	var matches []*ast.ValueSpec
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || (gen.Tok != token.CONST && gen.Tok != token.VAR) {
			continue
		}
		for _, spec := range gen.Specs {
			valueSpec := spec.(*ast.ValueSpec)
			for _, ident := range valueSpec.Names {
				if ident.Name == name {
					matches = append(matches, valueSpec)
				}
			}
		}
	}
	if len(matches) != 1 {
		return value{}, fmt.Errorf("verify-sdk-core: required %s declaration count in %s is %d, want 1", name, path, len(matches))
	}
	spec := matches[0]
	if len(spec.Names) != 1 || len(spec.Values) != 1 {
		return value{}, fmt.Errorf("verify-sdk-core: required %s in %s must be one string literal", name, path)
	}
	literal, ok := spec.Values[0].(*ast.BasicLit)
	if !ok || literal.Kind != token.STRING {
		return value{}, fmt.Errorf("verify-sdk-core: required %s in %s must be one string literal", name, path)
	}
	text, err := strconv.Unquote(literal.Value)
	if err != nil || text == "" {
		return value{}, fmt.Errorf("verify-sdk-core: required %s in %s must be a non-empty string literal", name, path)
	}
	return value{location{path, fset.Position(spec.Pos()).Line}, text}, nil
}
func shaRecord(path string) (value, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return value{}, fmt.Errorf("verify-sdk-core: read %s: %w", path, err)
	}
	lines := bytes.Split(data, []byte("\n"))
	if len(lines) == 2 && len(lines[1]) == 0 {
		lines = lines[:1]
	}
	if len(lines) != 1 {
		return value{}, fmt.Errorf("verify-sdk-core: invalid SHA-256 record in %s: expected exactly one line", path)
	}
	line := strings.TrimSuffix(string(lines[0]), "\r")
	if !sha256Record.MatchString(line) {
		return value{}, fmt.Errorf("verify-sdk-core: invalid SHA-256 record in %s: expected lowercase digest and two spaces before knirv_core.wasm", path)
	}
	return value{location{path, 1}, line[:64]}, nil
}
func wasmDigest(path string) (value, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return value{}, fmt.Errorf("verify-sdk-core: read %s: %w", path, err)
	}
	digest := sha256.Sum256(data)
	return value{location{path, 1}, fmt.Sprintf("%x", digest)}, nil
}
