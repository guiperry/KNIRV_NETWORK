package runtime

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const extractDigestFilename = ".knirv-extract.sha256"

type embeddedFile struct {
	rel  string
	data []byte
}

func validateEmbeddedRelativeName(rel string) error {
	if rel == "" || rel == "." || !fs.ValidPath(rel) || strings.ContainsRune(rel, '\\') || strings.ContainsRune(rel, 0) {
		return fmt.Errorf("invalid embedded relative name %q", rel)
	}
	return nil
}

func ensureEmbeddedParentDirsNotSymlinks(targetDir, rel string) error {
	parent := filepath.Dir(filepath.FromSlash(rel))
	if parent == "." {
		return nil
	}
	current := targetDir
	for _, component := range strings.Split(parent, string(filepath.Separator)) {
		current = filepath.Join(current, component)
		info, err := os.Lstat(current)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("embedded target parent %q is a symlink", current)
		}
		if !info.IsDir() {
			return fmt.Errorf("embedded target parent %q is not a directory", current)
		}
	}
	return nil
}

func collectEmbeddedRelativeName(path string) (string, error) {
	const prefix = "webgui/out/"
	rel := strings.TrimPrefix(path, prefix)
	if err := validateEmbeddedRelativeName(rel); err != nil {
		return "", err
	}
	return rel, nil
}

func collectEmbeddedWebGUIFiles(src fs.FS) ([]embeddedFile, error) {
	const prefix = "webgui/out/"
	var files []embeddedFile
	err := fs.WalkDir(src, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == "." {
			return nil
		}
		if !strings.HasPrefix(path, prefix) {
			if d.IsDir() && strings.HasPrefix(prefix, path+"/") {
				return nil
			}
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		rel, err := collectEmbeddedRelativeName(path)
		if err != nil {
			return err
		}
		data, err := fs.ReadFile(src, path)
		if err != nil {
			return err
		}
		files = append(files, embeddedFile{rel: rel, data: data})
		return nil
	})
	if err != nil {
		return nil, err
	}
	return files, nil
}

func webGUIFallbackHTML(title, subtitle string) []byte {
	return []byte(fmt.Sprintf(`<!DOCTYPE html>
<html lang="en">
<head><meta charset="UTF-8"><meta name="viewport" content="width=device-width, initial-scale=1.0">
<title>%s</title>
<style>body{font-family:Arial,sans-serif;display:flex;align-items:center;justify-content:center;min-height:100vh;margin:0;background:#0a0e17;color:#a0b4cc}.card{text-align:center;padding:40px;background:#111827;border-radius:12px;border:1px solid rgba(99,102,241,0.3)}h1{color:#818cf8}</style>
</head><body><div class="card"><h1>%s</h1><p>%s</p></div></body></html>`, title, title, subtitle))
}

func digestEmbeddedFiles(files []embeddedFile) string {
	h := sha256.New()
	for _, f := range files {
		writeDigestPart(h, f.rel, f.data)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func digestTargetFiles(targetDir string, files []embeddedFile) (string, error) {
	h := sha256.New()
	for _, f := range files {
		data, err := os.ReadFile(filepath.Join(targetDir, filepath.FromSlash(f.rel)))
		if err != nil {
			return "", err
		}
		writeDigestPart(h, f.rel, data)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func writeDigestPart(w io.Writer, rel string, data []byte) {
	_, _ = io.WriteString(w, rel)
	_, _ = io.WriteString(w, "\x00")
	_, _ = io.WriteString(w, strconv.Itoa(len(data)))
	_, _ = io.WriteString(w, "\x00")
	_, _ = w.Write(data)
	_, _ = io.WriteString(w, "\x00")
}

func readExtractDigest(targetDir string) (string, bool) {
	data, err := os.ReadFile(filepath.Join(targetDir, extractDigestFilename))
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(data)), true
}

func removeExtractDigest(targetDir string) error {
	err := os.Remove(filepath.Join(targetDir, extractDigestFilename))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func writeExtractDigest(targetDir, digest string) error {
	return writeFileAtomically(filepath.Join(targetDir, extractDigestFilename), []byte(digest+"\n"), 0644)
}

func extractCachedFiles(files []embeddedFile, targetDir string) (bool, error) {
	for _, f := range files {
		if err := validateEmbeddedRelativeName(f.rel); err != nil {
			return false, err
		}
	}
	if err := os.MkdirAll(targetDir, 0755); err != nil {
		return false, err
	}
	for _, f := range files {
		if err := ensureEmbeddedParentDirsNotSymlinks(targetDir, f.rel); err != nil {
			return false, err
		}
	}
	expected := digestEmbeddedFiles(files)
	if stored, ok := readExtractDigest(targetDir); ok && stored == expected {
		actual, err := digestTargetFiles(targetDir, files)
		if err == nil && actual == expected {
			return true, nil
		}
	}
	if err := removeExtractDigest(targetDir); err != nil {
		return false, err
	}
	for _, f := range files {
		dest := filepath.Join(targetDir, filepath.FromSlash(f.rel))
		if err := ensureEmbeddedParentDirsNotSymlinks(targetDir, f.rel); err != nil {
			return false, err
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
			return false, err
		}
		if err := writeFileAtomically(dest, f.data, 0644); err != nil {
			return false, err
		}
	}
	if err := writeExtractDigest(targetDir, expected); err != nil {
		return false, err
	}
	return false, nil
}

func writeFileAtomically(path string, data []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".knirv-extract-tmp-")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	committed := false
	defer func() {
		_ = tmp.Close()
		if !committed {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	committed = true
	return nil
}
