package arena

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// SourceDir returns the KNIRVARENA checkout: $KNIRVARENA_DIR when set, else def.
func SourceDir(def string) string {
	if v := os.Getenv("KNIRVARENA_DIR"); v != "" {
		return v
	}
	return def
}

// Build runs the KNIRVARENA production build in srcDir and replaces distDir with
// its output. distDir keeps its .keep file. Build records the source commit in
// distDir/build-info.json. It runs npm and npx, and it never copies by hand.
func Build(ctx context.Context, srcDir, distDir string) (Info, error) {
	abs, err := filepath.Abs(srcDir)
	if err != nil {
		return Info{}, err
	}
	if _, err := os.Stat(filepath.Join(abs, "package.json")); err != nil {
		return Info{}, fmt.Errorf("KNIRVARENA not found at %s (set KNIRVARENA_DIR): %w", abs, err)
	}
	info, err := sourceInfo(ctx, abs)
	if err != nil {
		return Info{}, err
	}
	if _, err := os.Stat(filepath.Join(abs, "node_modules")); os.IsNotExist(err) {
		if err := run(ctx, abs, "npm", "ci", "--no-audit", "--no-fund"); err != nil {
			return Info{}, err
		}
	}
	tmp, err := os.MkdirTemp("", "arena-build-")
	if err != nil {
		return Info{}, err
	}
	defer os.RemoveAll(tmp)
	// The Vite base is /arena/ (vite.config.ts), so the output needs no flag here.
	if err := run(ctx, abs, "npx", "vite", "build", "--outDir", tmp); err != nil {
		return Info{}, err
	}
	if err := replaceDir(distDir, tmp); err != nil {
		return Info{}, err
	}
	info.BuiltAt = time.Now().UTC().Format(time.RFC3339)
	data, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return Info{}, err
	}
	if err := os.WriteFile(filepath.Join(distDir, "build-info.json"), append(data, '\n'), 0o644); err != nil {
		return Info{}, err
	}
	return info, nil
}

// sourceInfo reads the KNIRVARENA commit, path commit and dirty flag from git.
// A checkout without git records "unknown".
func sourceInfo(ctx context.Context, dir string) (Info, error) {
	info := Info{Commit: "unknown", PathCommit: "unknown"}
	if out, err := gitOutput(ctx, dir, "rev-parse", "HEAD"); err == nil {
		info.Commit = out
	}
	if out, err := gitOutput(ctx, dir, "log", "-1", "--format=%h", "--", "."); err == nil && out != "" {
		info.PathCommit = out
	}
	if out, err := gitOutput(ctx, dir, "status", "--porcelain", "--", "."); err == nil {
		info.Dirty = out != ""
	}
	return info, nil
}

func gitOutput(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return "", err
	}
	return strings.TrimSpace(stdout.String()), nil
}

func run(ctx context.Context, dir, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return nil
}

// replaceDir empties dst except .keep, then copies the tree in src into dst.
func replaceDir(dst, src string) error {
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	entries, err := os.ReadDir(dst)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.Name() == ".keep" {
			continue
		}
		if err := os.RemoveAll(filepath.Join(dst, e.Name())); err != nil {
			return err
		}
	}
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		return copyFile(path, target)
	})
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
