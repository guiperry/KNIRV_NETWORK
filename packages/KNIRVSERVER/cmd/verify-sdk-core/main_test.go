package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const goodDigest = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"

func TestMainExitCode(t *testing.T) {
	if os.Getenv("VERIFY_SDK_CORE_TEST_MAIN") == "1" {
		os.Args = []string{os.Args[0], "-server-dir", os.Getenv("VERIFY_SDK_CORE_TEST_SERVER"), "-sdk-dir", os.Getenv("VERIFY_SDK_CORE_TEST_SDK")}
		main()
		return
	}
	for _, test := range []struct {
		name   string
		mutate func(*testing.T, string, string)
		want   int
	}{{"clean", nil, 0}, {"drift", func(t *testing.T, server, _ string) {
		rewrite(t, filepath.Join(server, "pkg/embedded/knirvbao/embedded.go"), goodDigest, strings.Repeat("1", 64))
	}, 1}} {
		t.Run(test.name, func(t *testing.T) {
			server, sdk := fixture(t)
			if test.mutate != nil {
				test.mutate(t, server, sdk)
			}
			cmd := exec.Command(os.Args[0], "-test.run=^TestMainExitCode$")
			cmd.Env = append(os.Environ(), "VERIFY_SDK_CORE_TEST_MAIN=1", "VERIFY_SDK_CORE_TEST_SERVER="+server, "VERIFY_SDK_CORE_TEST_SDK="+sdk)
			err := cmd.Run()
			if exitErr, ok := err.(*exec.ExitError); ok && exitErr.ExitCode() == test.want {
				return
			}
			if test.want == 0 && err == nil {
				return
			}
			t.Fatalf("main exit = %v, want %d", err, test.want)
		})
	}
}

func TestVerifyDriftAndExitCodes(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(*testing.T, string, string)
		want   string
	}{{"all correct", nil, ""}, {"stamp version", func(t *testing.T, _, sdk string) {
		rewrite(t, filepath.Join(sdk, "go-package/internal/core/stamp.go"), `Version = "0.2.2"`, `Version = "0.2.3"`)
		write(t, filepath.Join(sdk, "dist/0.2.3/knirv_core.wasm"), "abc")
		writeSHA(t, sdk, "0.2.3")
	}, "launcher version"}, {"stamp digest", func(t *testing.T, _, sdk string) {
		rewrite(t, filepath.Join(sdk, "go-package/internal/core/stamp.go"), goodDigest, strings.Repeat("0", 64))
	}, "launcher digest"}, {"launcher pin", func(t *testing.T, server, _ string) {
		rewrite(t, filepath.Join(server, "pkg/embedded/knirvbao/embedded.go"), goodDigest, strings.Repeat("1", 64))
	}, "launcher digest"}, {"plugin pin", func(t *testing.T, server, _ string) {
		rewrite(t, filepath.Join(server, "pkg/embedded/knirvbao/plugin/core.go"), goodDigest, strings.Repeat("2", 64))
	}, "plugin digest"}, {"plugin version", func(t *testing.T, server, _ string) {
		rewrite(t, filepath.Join(server, "pkg/embedded/knirvbao/plugin/core.go"), `"0.2.2"`, `"0.2.3"`)
	}, "plugin version"}, {"launcher copy", func(t *testing.T, server, _ string) {
		write(t, filepath.Join(server, "pkg/embedded/knirvbao/assets/knirv_core.wasm"), "launcher")
	}, "launcher WASM digest"}, {"plugin copy", func(t *testing.T, server, _ string) {
		write(t, filepath.Join(server, "pkg/embedded/knirvbao/plugin/assets/knirv_core.wasm"), "plugin")
	}, "plugin WASM digest"}, {"source copy", func(t *testing.T, _, sdk string) {
		write(t, filepath.Join(sdk, "dist/0.2.2/knirv_core.wasm"), "source")
	}, "source WASM digest"}} {
		t.Run(test.name, func(t *testing.T) {
			server, sdk := fixture(t)
			if test.mutate != nil {
				test.mutate(t, server, sdk)
			}
			assertRun(t, server, sdk, test.want)
		})
	}
}
func TestParserRejectsDecoysAndInvalidPins(t *testing.T) {
	for _, test := range []struct{ name, old, new, want string }{{"comment before bad pin", "const (", "const (\n/* SDKCoreDigest = \"" + goodDigest + "\" */", "launcher digest"}, {"raw string before bad pin", "const (", "const _ = `SDKCoreDigest = \"" + goodDigest + "\"`\nconst (", "launcher digest"}, {"two pins one line", "SDKCoreDigest = \"" + goodDigest + "\"", "SDKCoreDigest = \"" + strings.Repeat("1", 64) + "\"; SDKCoreDigest = \"" + goodDigest + "\"", "declaration count"}, {"uppercase hex", goodDigest, strings.ToUpper(goodDigest), "launcher digest"}, {"truncated pin", goodDigest, goodDigest[:63], "launcher digest"}} {
		t.Run(test.name, func(t *testing.T) {
			server, sdk := fixture(t)
			path := filepath.Join(server, "pkg/embedded/knirvbao/embedded.go")
			rewrite(t, path, test.old, test.new)
			if strings.Contains(test.name, "before bad pin") {
				rewrite(t, path, "\nSDKCoreDigest = \""+goodDigest+"\"\n)", "\nSDKCoreDigest = \""+strings.Repeat("1", 64)+"\"\n)")
			}
			assertRun(t, server, sdk, test.want)
		})
	}
}
func TestStrictSHARecord(t *testing.T) {
	for _, test := range []struct{ name, record, want string }{{"CRLF", goodDigest + "  knirv_core.wasm\r\n", ""}, {"wrong digest", strings.Repeat("0", 64) + "  knirv_core.wasm\n", "source SHA-256 record"}, {"trailing space", goodDigest + "  knirv_core.wasm \n", "invalid SHA-256 record"}, {"uppercase", strings.ToUpper(goodDigest) + "  knirv_core.wasm\n", "invalid SHA-256 record"}, {"truncated", goodDigest[:63] + "  knirv_core.wasm\n", "invalid SHA-256 record"}} {
		t.Run(test.name, func(t *testing.T) {
			server, sdk := fixture(t)
			write(t, filepath.Join(sdk, "dist/0.2.2/knirv_core.wasm.sha256"), test.record)
			assertRun(t, server, sdk, test.want)
		})
	}
}
func TestReadFailuresAndMissingConstant(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(*testing.T, string, string)
		want   string
	}{{"missing sha", func(t *testing.T, _, sdk string) { os.Remove(filepath.Join(sdk, "dist/0.2.2/knirv_core.wasm.sha256")) }, "read"}, {"missing wasm", func(t *testing.T, server, _ string) {
		os.Remove(filepath.Join(server, "pkg/embedded/knirvbao/assets/knirv_core.wasm"))
	}, "read"}, {"missing constant", func(t *testing.T, server, _ string) {
		rewrite(t, filepath.Join(server, "pkg/embedded/knirvbao/embedded.go"), "SDKCoreDigest", "OtherDigest")
	}, "declaration count"}} {
		t.Run(test.name, func(t *testing.T) {
			server, sdk := fixture(t)
			test.mutate(t, server, sdk)
			assertRun(t, server, sdk, test.want)
		})
	}
}
func TestWarnMode(t *testing.T) {
	server, sdk := fixture(t)
	rewrite(t, filepath.Join(server, "pkg/embedded/knirvbao/embedded.go"), goodDigest, strings.Repeat("1", 64))
	var out, err bytes.Buffer
	if got := run([]string{"-warn", "-server-dir", server, "-sdk-dir", sdk}, &out, &err); got != 0 || !strings.Contains(err.String(), "sync will repair: launcher digest") {
		t.Fatalf("warn run = %d, stderr = %q", got, err.String())
	}
}
func TestWarnModeCannotRepairSource(t *testing.T) {
	server, sdk := fixture(t)
	write(t, filepath.Join(sdk, "dist/0.2.2/knirv_core.wasm.sha256"), strings.Repeat("0", 64)+"  knirv_core.wasm\n")
	var out, err bytes.Buffer
	if got := run([]string{"-warn", "-server-dir", server, "-sdk-dir", sdk}, &out, &err); got != 0 || !strings.Contains(err.String(), "sync cannot repair: source SHA-256 record") {
		t.Fatalf("warn run = %d, stderr = %q", got, err.String())
	}
}
func TestWarnModeCannotRepairWASM(t *testing.T) {
	server, sdk := fixture(t)
	write(t, filepath.Join(sdk, "dist/0.2.2/knirv_core.wasm"), "different wasm bytes")
	var out, err bytes.Buffer
	if got := run([]string{"-warn", "-server-dir", server, "-sdk-dir", sdk}, &out, &err); got != 0 || !strings.Contains(err.String(), "sync cannot repair: source WASM digest") {
		t.Fatalf("warn run = %d, stderr = %q", got, err.String())
	}
}

func TestSyncSucceedsOnCleanFixture(t *testing.T) {
	server, sdk := fixture(t)
	copySyncScript(t, server)
	out, err := runSync(t, server, sdk)
	if err != nil {
		t.Fatalf("clean sync: %v\n%s", err, out)
	}
	if !strings.Contains(out, "verified plugin and launcher cores") {
		t.Fatalf("clean sync output = %q", out)
	}
	for _, dir := range []string{
		filepath.Join(server, "pkg/embedded/knirvbao/plugin"),
		filepath.Join(server, "pkg/embedded/knirvbao"),
	} {
		matches, err := filepath.Glob(filepath.Join(dir, ".*.go.*"))
		if err != nil {
			t.Fatal(err)
		}
		if len(matches) != 0 {
			t.Fatalf("temp files left in %s: %v", dir, matches)
		}
	}
}

func TestSyncRefusesSymlinkedDestinations(t *testing.T) {
	coreGo := "package main\nconst embeddedCoreVersion = \"0.2.2\"\nconst embeddedCoreDigest = \"" + goodDigest + "\"\n"
	embeddedGo := "package knirvbao\nconst (\nSDKCoreVersion = \"0.2.2\"\nSDKCoreDigest = \"" + goodDigest + "\"\n)\n"
	for _, test := range []struct {
		name  string
		setup func(*testing.T, string, string) (string, string)
	}{
		{"plugin_wasm_dangling", func(t *testing.T, server, root string) (string, string) {
			decoy := filepath.Join(root, "decoy-dangling")
			write(t, filepath.Join(decoy, "keep.txt"), "keep")
			dest := filepath.Join(server, "pkg/embedded/knirvbao/plugin/assets/knirv_core.wasm")
			if err := os.Remove(dest); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(decoy, "missing.wasm"), dest); err != nil {
				t.Fatal(err)
			}
			return dest, decoy
		}},
		{"plugin_core_go", func(t *testing.T, server, root string) (string, string) {
			return symlinkFileDest(t, filepath.Join(server, "pkg/embedded/knirvbao/plugin/core.go"), root, "core-go")
		}},
		{"launcher_embedded_go", func(t *testing.T, server, root string) (string, string) {
			return symlinkFileDest(t, filepath.Join(server, "pkg/embedded/knirvbao/embedded.go"), root, "embedded-go")
		}},
		{"plugin_wasm_asset", func(t *testing.T, server, root string) (string, string) {
			return symlinkFileDest(t, filepath.Join(server, "pkg/embedded/knirvbao/plugin/assets/knirv_core.wasm"), root, "plugin-wasm")
		}},
		{"launcher_wasm_asset", func(t *testing.T, server, root string) (string, string) {
			return symlinkFileDest(t, filepath.Join(server, "pkg/embedded/knirvbao/assets/knirv_core.wasm"), root, "launcher-wasm")
		}},
		{"plugin_dir", func(t *testing.T, server, root string) (string, string) {
			return symlinkDirDest(t, filepath.Join(server, "pkg/embedded/knirvbao/plugin"), root, "plugin-dir", map[string]string{
				"core.go": coreGo,
			})
		}},
		{"launcher_dir", func(t *testing.T, server, root string) (string, string) {
			return symlinkDirDest(t, filepath.Join(server, "pkg/embedded/knirvbao"), root, "launcher-dir", map[string]string{
				"embedded.go": embeddedGo, "plugin/core.go": coreGo,
				"assets/knirv_core.wasm": "decoy-launcher-dir", "plugin/assets/knirv_core.wasm": "decoy-plugin-under-launcher",
			})
		}},
		{"plugin_assets_dir", func(t *testing.T, server, root string) (string, string) {
			return symlinkDirDest(t, filepath.Join(server, "pkg/embedded/knirvbao/plugin/assets"), root, "plugin-assets-dir", map[string]string{
				"knirv_core.wasm": "decoy-plugin-assets",
			})
		}},
		{"launcher_assets_dir", func(t *testing.T, server, root string) (string, string) {
			return symlinkDirDest(t, filepath.Join(server, "pkg/embedded/knirvbao/assets"), root, "launcher-assets-dir", map[string]string{
				"knirv_core.wasm": "decoy-launcher-assets",
			})
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			server, sdk := fixture(t)
			link, decoy := test.setup(t, server, filepath.Dir(server))
			copySyncScript(t, server)
			target, err := os.Readlink(link)
			if err != nil {
				t.Fatal(err)
			}
			decoyBefore, serverBefore := snapshotTree(t, decoy), snapshotTree(t, server)
			out, err := runSync(t, server, sdk)
			if err == nil {
				t.Fatalf("sync accepted symlink %s: %s", link, out)
			}
			if !strings.Contains(out, "refusing symlink") {
				t.Fatalf("sync output = %q, want refusal", out)
			}
			if got, err := os.Readlink(link); err != nil || got != target {
				t.Fatalf("link %s = %q (%v), want %q", link, got, err, target)
			}
			if got := snapshotTree(t, decoy); got != decoyBefore {
				t.Fatalf("decoy %s changed: %q -> %q", decoy, decoyBefore, got)
			}
			if got := snapshotTree(t, server); got != serverBefore {
				t.Fatalf("sync wrote before refusing symlink %s:\n%s\n--- after ---\n%s", link, serverBefore, got)
			}
		})
	}
}

func copySyncScript(t *testing.T, server string) {
	t.Helper()
	src := os.Getenv("VERIFY_SDK_CORE_SYNC_SCRIPT")
	if src == "" {
		src = filepath.Join("..", "..", "scripts", "sync-knirvbao-core.sh")
	}
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(server, "scripts", "sync-knirvbao-core.sh"), string(data))
}

func runSync(t *testing.T, server, sdk string) (string, error) {
	t.Helper()
	cmd := exec.Command("bash", filepath.Join(server, "scripts", "sync-knirvbao-core.sh"))
	cmd.Env = append(os.Environ(), "KNIRVSDK_DIR="+sdk)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func symlinkFileDest(t *testing.T, dest, root, name string) (string, string) {
	t.Helper()
	decoy := filepath.Join(root, "decoy-"+name)
	write(t, decoy, "decoy-"+name)
	if err := os.Remove(dest); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(decoy, dest); err != nil {
		t.Fatal(err)
	}
	return dest, decoy
}

func symlinkDirDest(t *testing.T, dest, root, name string, seed map[string]string) (string, string) {
	t.Helper()
	decoy := filepath.Join(root, "decoy-"+name)
	for rel, data := range seed {
		write(t, filepath.Join(decoy, rel), data)
	}
	if err := os.RemoveAll(dest); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(decoy, dest); err != nil {
		t.Fatal(err)
	}
	return dest, decoy
}

func snapshotTree(t *testing.T, path string) string {
	t.Helper()
	var entries []string
	err := filepath.Walk(path, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(path, p)
		if err != nil {
			return err
		}
		switch {
		case info.IsDir():
			entries = append(entries, "d "+rel)
		case info.Mode()&os.ModeSymlink != 0:
			entries = append(entries, "l "+rel)
		default:
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			entries = append(entries, "f "+rel+" "+string(data))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(entries, "\n")
}

func TestMakeDatabaseRequiresSDKStampAndBackendGeneration(t *testing.T) {
	serverDir, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("make", "-p", "-n", "MAKE=echo", "backend")
	cmd.Dir = serverDir
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("make database: %v\n%s", err, output)
	}
	for target, prerequisites := range map[string][]string{
		"backend":                 {"build/.sdk-core-verified", "proto", "ebpf-generate"},
		"all":                     {"build/.sdk-core-verified"},
		"proto":                   {"build/.sdk-core-verified"},
		"ebpf-generate":           {"build/.sdk-core-verified"},
		"frontend":                {"build/.sdk-core-verified"},
		"ulora-build":             {"build/.sdk-core-verified"},
		"transaction-chain-build": {"build/.sdk-core-verified"},
		"validation-chain-build":  {"build/.sdk-core-verified"},
		"llama-build":             {"build/.sdk-core-verified"},
		"arena-build":             {"build/.sdk-core-verified"},
		"knirvbao-build":          {"build/.sdk-core-verified"},
		"embedded-build":          {"build/.sdk-core-verified"},
		"binary":                  {"build/.sdk-core-verified"},
		"relink":                  {"build/.sdk-core-verified", "|", "binary"},
	} {
		rule := makeRule(t, string(output), target)
		for _, prerequisite := range prerequisites {
			if !hasMakePrerequisite(rule, prerequisite) {
				t.Fatalf("make database rule %q does not contain prerequisite %q: %s", target, prerequisite, rule)
			}
		}
	}
	if !strings.Contains(makeRule(t, string(output), "relink"), " | binary") {
		t.Fatalf("make database relink rule is missing order-only binary prerequisite")
	}
}

func TestMakeDryRunOrdersSDKAndGenerationBeforeBackend(t *testing.T) {
	serverDir, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("make", "-n", "-j8", "MAKE=echo", "binary", "relink", "embedded-build")
	cmd.Dir = serverDir
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("make dry run: %v\n%s", err, output)
	}
	text := string(output)
	// MAKE=echo turns the recursive stamp invocation into this marker.
	sdkStamp := strings.Index(text, "echo sdk-core-stamp")
	stamp := strings.Index(text, "go run ./cmd/verify-sdk-core -warn")
	proto := strings.Index(text, "internal/proto && go generate")
	ebpf := strings.Index(text, "internal/ebpf && go generate")
	backend := strings.Index(text, "-o backend_server ./cmd/backend_server")
	if sdkStamp < 0 || stamp < 0 || proto < 0 || ebpf < 0 || backend < 0 {
		t.Fatalf("missing dry-run recipe: sdkStamp=%d stamp=%d proto=%d ebpf=%d backend=%d\n%s", sdkStamp, stamp, proto, ebpf, backend, text)
	}
	if sdkStamp > stamp || stamp > proto || stamp > ebpf || stamp > backend || proto > backend || ebpf > backend {
		t.Fatalf("unexpected dry-run order: sdkStamp=%d stamp=%d proto=%d ebpf=%d backend=%d", sdkStamp, stamp, proto, ebpf, backend)
	}
}

func makeRule(t *testing.T, database, target string) string {
	t.Helper()
	prefix := target + ":"
	for _, line := range strings.Split(database, "\n") {
		if strings.HasPrefix(line, prefix) {
			return line
		}
	}
	t.Fatalf("make database has no rule for %q", target)
	return ""
}

func hasMakePrerequisite(rule, prerequisite string) bool {
	for _, field := range strings.Fields(rule) {
		if field == prerequisite || prerequisite == "build/.sdk-core-verified" && strings.HasSuffix(field, "/build/.sdk-core-verified") {
			return true
		}
	}
	return false
}
func assertRun(t *testing.T, server, sdk, want string) {
	t.Helper()
	var out, err bytes.Buffer
	got := run([]string{"-server-dir", server, "-sdk-dir", sdk}, &out, &err)
	if want == "" {
		if got != 0 {
			t.Fatalf("run = %d, stderr = %q", got, err.String())
		}
		return
	}
	if got == 0 || !strings.Contains(err.String(), want) {
		t.Fatalf("run = %d, stderr = %q, want %q", got, err.String(), want)
	}
}
func fixture(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()
	server, sdk := filepath.Join(root, "server"), filepath.Join(root, "sdk")
	write(t, filepath.Join(sdk, "go-package/internal/core/stamp.go"), "package core\nconst (\nVersion = \"0.2.2\"\nDigest = \""+goodDigest+"\"\n)\n")
	write(t, filepath.Join(server, "pkg/embedded/knirvbao/embedded.go"), "package knirvbao\nconst (\nSDKCoreVersion = \"0.2.2\"\nSDKCoreDigest = \""+goodDigest+"\"\n)\n")
	write(t, filepath.Join(server, "pkg/embedded/knirvbao/plugin/core.go"), "package main\nconst embeddedCoreVersion = \"0.2.2\"\nconst embeddedCoreDigest = \""+goodDigest+"\"\n")
	for _, path := range []string{filepath.Join(sdk, "dist/0.2.2/knirv_core.wasm"), filepath.Join(server, "pkg/embedded/knirvbao/assets/knirv_core.wasm"), filepath.Join(server, "pkg/embedded/knirvbao/plugin/assets/knirv_core.wasm")} {
		write(t, path, "abc")
	}
	writeSHA(t, sdk, "0.2.2")
	return server, sdk
}
func writeSHA(t *testing.T, sdk, version string) {
	t.Helper()
	write(t, filepath.Join(sdk, "dist", version, "knirv_core.wasm.sha256"), goodDigest+"  knirv_core.wasm\n")
}
func rewrite(t *testing.T, path, old, new string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(data), old) != 1 {
		t.Fatalf("%s occurrence count is not one", old)
	}
	write(t, path, strings.Replace(string(data), old, new, 1))
}
func write(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}
