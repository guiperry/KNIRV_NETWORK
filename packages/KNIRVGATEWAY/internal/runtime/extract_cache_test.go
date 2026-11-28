package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"go.uber.org/zap"
)

var fixtureMtime = time.Unix(1000000000, 0)

func fixtureFiles() []embeddedFile {
	return []embeddedFile{
		{rel: "index.html", data: []byte("<html>v1</html>")},
		{rel: "assets/app.js", data: []byte("console.log('v1')")},
	}
}

func setFixtureMtimes(t *testing.T, targetDir string, files []embeddedFile) {
	t.Helper()
	for _, f := range files {
		path := filepath.Join(targetDir, filepath.FromSlash(f.rel))
		if err := os.Chtimes(path, fixtureMtime, fixtureMtime); err != nil {
			t.Fatalf("Chtimes(%s): %v", path, err)
		}
	}
}

func assertFileContents(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", path, err)
	}
	if string(got) != string(want) {
		t.Fatalf("contents of %s = %q, want %q", path, got, want)
	}
}

func assertDigestFile(t *testing.T, targetDir, want string) {
	t.Helper()
	stored, ok := readExtractDigest(targetDir)
	if !ok {
		t.Fatalf("digest sidecar missing in %s", targetDir)
	}
	if stored != want {
		t.Fatalf("stored digest = %q, want %q", stored, want)
	}
}

func TestExtractCachedFilesDigestMatchSkipsWrite(t *testing.T) {
	target := t.TempDir()
	files := fixtureFiles()
	skipped, err := extractCachedFiles(files, target)
	if err != nil {
		t.Fatalf("first extraction: %v", err)
	}
	if skipped {
		t.Fatal("first extraction unexpectedly skipped")
	}
	assertFileContents(t, filepath.Join(target, "index.html"), files[0].data)
	setFixtureMtimes(t, target, files)

	skipped, err = extractCachedFiles(files, target)
	if err != nil {
		t.Fatalf("cached extraction: %v", err)
	}
	if !skipped {
		t.Fatal("unchanged files were rewritten")
	}
	for _, f := range files {
		info, err := os.Stat(filepath.Join(target, filepath.FromSlash(f.rel)))
		if err != nil {
			t.Fatalf("Stat(%s): %v", f.rel, err)
		}
		if !info.ModTime().Equal(fixtureMtime) {
			t.Fatalf("mtime of %s changed on cache hit: got %v, want %v", f.rel, info.ModTime(), fixtureMtime)
		}
	}
}

func TestExtractCachedFilesDigestMismatchRewrites(t *testing.T) {
	target := t.TempDir()
	files := fixtureFiles()
	if _, err := extractCachedFiles(files, target); err != nil {
		t.Fatalf("first extraction: %v", err)
	}
	setFixtureMtimes(t, target, files)

	changed := fixtureFiles()
	changed[0].data = []byte("<html>v2</html>")
	skipped, err := extractCachedFiles(changed, target)
	if err != nil {
		t.Fatalf("changed extraction: %v", err)
	}
	if skipped {
		t.Fatal("changed files were not rewritten")
	}
	assertFileContents(t, filepath.Join(target, "index.html"), changed[0].data)
	info, err := os.Stat(filepath.Join(target, "index.html"))
	if err != nil {
		t.Fatalf("Stat(index.html): %v", err)
	}
	if !info.ModTime().After(fixtureMtime) {
		t.Fatalf("index.html mtime = %v, want after %v", info.ModTime(), fixtureMtime)
	}
	assertDigestFile(t, target, digestEmbeddedFiles(changed))
}

func TestExtractCachedFilesMissingFileRewrites(t *testing.T) {
	target := t.TempDir()
	files := fixtureFiles()
	if _, err := extractCachedFiles(files, target); err != nil {
		t.Fatalf("first extraction: %v", err)
	}
	setFixtureMtimes(t, target, files)
	missing := filepath.Join(target, "assets", "app.js")
	if err := os.Remove(missing); err != nil {
		t.Fatalf("Remove(%s): %v", missing, err)
	}

	skipped, err := extractCachedFiles(files, target)
	if err != nil {
		t.Fatalf("repair extraction: %v", err)
	}
	if skipped {
		t.Fatal("missing file did not invalidate the cache")
	}
	assertFileContents(t, missing, files[1].data)
	info, err := os.Stat(missing)
	if err != nil {
		t.Fatalf("Stat(app.js): %v", err)
	}
	if !info.ModTime().After(fixtureMtime) {
		t.Fatalf("app.js mtime = %v, want after %v", info.ModTime(), fixtureMtime)
	}
}

func TestExtractCachedFilesCorruptDigestRewrites(t *testing.T) {
	target := t.TempDir()
	files := fixtureFiles()
	if _, err := extractCachedFiles(files, target); err != nil {
		t.Fatalf("first extraction: %v", err)
	}
	setFixtureMtimes(t, target, files)
	badDigest := filepath.Join(target, extractDigestFilename)
	if err := os.WriteFile(badDigest, []byte("deadbeef\n"), 0644); err != nil {
		t.Fatalf("WriteFile(digest): %v", err)
	}

	skipped, err := extractCachedFiles(files, target)
	if err != nil {
		t.Fatalf("repair extraction: %v", err)
	}
	if skipped {
		t.Fatal("corrupt digest did not invalidate the cache")
	}
	assertDigestFile(t, target, digestEmbeddedFiles(files))
	info, err := os.Stat(filepath.Join(target, "index.html"))
	if err != nil {
		t.Fatalf("Stat(index.html): %v", err)
	}
	if !info.ModTime().After(fixtureMtime) {
		t.Fatalf("index.html mtime = %v, want after %v", info.ModTime(), fixtureMtime)
	}
}

func TestExtractCachedFilesPartialWriteLeavesNoDigest(t *testing.T) {
	target := t.TempDir()
	files := []embeddedFile{
		{rel: "index.html", data: []byte("first")},
		{rel: "blocked", data: []byte("second")},
	}
	blocked := filepath.Join(target, "blocked")
	if err := os.MkdirAll(blocked, 0755); err != nil {
		t.Fatalf("MkdirAll(blocked): %v", err)
	}

	if _, err := extractCachedFiles(files, target); err == nil {
		t.Fatal("partial extraction unexpectedly succeeded")
	}
	assertFileContents(t, filepath.Join(target, "index.html"), files[0].data)
	if _, err := os.Stat(filepath.Join(target, extractDigestFilename)); !os.IsNotExist(err) {
		t.Fatalf("digest sidecar exists after partial write: stat error %v", err)
	}
}

func TestRuntimeSetupUsesDigestCacheAcrossInstances(t *testing.T) {
	fsys := fstest.MapFS{
		"webgui/out/index.html": &fstest.MapFile{Data: []byte("static")},
	}
	base := t.TempDir()
	staticDir := filepath.Join(base, "webgui-static")
	first := &Runtime{
		BaseDir:         base,
		WebGUIStaticDir: staticDir,
		logger:          zap.NewNop(),
		webGUIFS:        fsys,
	}
	if err := first.Setup(); err != nil {
		t.Fatalf("first Setup: %v", err)
	}
	path := filepath.Join(staticDir, "index.html")
	setFixtureMtimes(t, staticDir, []embeddedFile{{rel: "index.html"}})

	second := &Runtime{
		BaseDir:         base,
		WebGUIStaticDir: staticDir,
		logger:          zap.NewNop(),
		webGUIFS:        fsys,
	}
	if err := second.Setup(); err != nil {
		t.Fatalf("second Setup: %v", err)
	}
	assertFileContents(t, path, []byte("static"))
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat(index.html): %v", err)
	}
	if !info.ModTime().Equal(fixtureMtime) {
		t.Fatalf("mtime changed across Runtime instances: got %v, want %v", info.ModTime(), fixtureMtime)
	}
}

func TestCollectEmbeddedWebGUIFilesIgnoresNonStaticPaths(t *testing.T) {
	fsys := fstest.MapFS{
		"webgui/out/index.html": &fstest.MapFile{Data: []byte("static")},
		"webgui/src/page.tsx":   &fstest.MapFile{Data: []byte("source")},
		"node_modules/pkg/a.js": &fstest.MapFile{Data: []byte("dep")},
	}
	files, err := collectEmbeddedWebGUIFiles(fsys)
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	if len(files) != 1 || files[0].rel != "index.html" {
		t.Fatalf("collected files = %#v, want only index.html", files)
	}
}

func TestValidateEmbeddedRelativeNameRejectsUnsafeForms(t *testing.T) {
	for _, rel := range []string{"", ".", "/escape.txt", "../escape.txt", "assets/../../escape.txt", "assets\\escape.txt", "bad\x00name"} {
		if err := validateEmbeddedRelativeName(rel); err == nil {
			t.Errorf("validateEmbeddedRelativeName(%q) succeeded", rel)
		}
	}
	if err := validateEmbeddedRelativeName("assets/app.js"); err != nil {
		t.Fatalf("valid nested name rejected: %v", err)
	}
}

func TestCollectEmbeddedWebGUIFilesRejectsTraversalName(t *testing.T) {
	_, err := collectEmbeddedRelativeName("webgui/out/../escape.txt")
	if err == nil {
		t.Fatal("collect accepted traversal name")
	}
	if !strings.Contains(err.Error(), "invalid embedded relative name") {
		t.Fatalf("collect returned %q, want relative-name validation error", err)
	}
}

func TestExtractCachedFilesRejectsUnsafeNamesBeforeWriting(t *testing.T) {
	for _, test := range []struct {
		name string
		rel  string
	}{
		{name: "empty", rel: ""},
		{name: "absolute", rel: "/escape.txt"},
		{name: "traversal", rel: "../escape.txt"},
		{name: "nested_traversal", rel: "assets/../../escape.txt"},
		{name: "backslash", rel: "assets\\escape.txt"},
		{name: "nul", rel: "bad\x00name"},
	} {
		t.Run(test.name, func(t *testing.T) {
			target := t.TempDir()
			files := []embeddedFile{{rel: "safe.txt", data: []byte("safe")}, {rel: test.rel, data: []byte("unsafe")}}
			if _, err := extractCachedFiles(files, target); err == nil {
				t.Fatal("extraction accepted unsafe name")
			}
			if _, err := os.Stat(filepath.Join(target, "safe.txt")); !os.IsNotExist(err) {
				t.Fatalf("safe file was written before rejecting unsafe name: %v", err)
			}
		})
	}
}

func TestExtractCachedFilesRejectsSymlinkedIntermediateDirectory(t *testing.T) {
	target := t.TempDir()
	sentinel := t.TempDir()
	if err := os.Symlink(sentinel, filepath.Join(target, "assets")); err != nil {
		t.Skipf("Symlink: %v", err)
	}

	_, err := extractCachedFiles([]embeddedFile{{rel: "assets/app.js", data: []byte("unsafe")}}, target)
	if err == nil {
		t.Fatal("extraction followed symlinked intermediate directory")
	}
	if _, err := os.Stat(filepath.Join(sentinel, "app.js")); !os.IsNotExist(err) {
		t.Fatalf("sentinel was written through symlink: %v", err)
	}
}
