package runtime

import (
	"embed"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"

	"go.uber.org/zap"
)

// Runtime manages the runtime directory for extracted files
type Runtime struct {
	BaseDir             string
	WebGUIStaticDir     string
	OracleBinaryPath    string
	logger              *zap.Logger
	mu                  sync.Mutex
	extracted           bool

	// Embedded assets
	webGUIFS     fs.FS
	oracleBinary []byte
}

// NewRuntime creates a new runtime manager with embedded assets
func NewRuntime(logger *zap.Logger, webGUIFS embed.FS, oracleBinary []byte) (*Runtime, error) {
	var baseDir string

	if appDataDir := os.Getenv("KNIRV_APP_DATA_DIR"); appDataDir != "" {
		baseDir = filepath.Join(appDataDir, "knirvgateway", "runtime")
	} else if err := os.MkdirAll("/var/lib/knirvserver/knirvgateway/runtime", 0750); err == nil {
		baseDir = "/var/lib/knirvserver/knirvgateway/runtime"
	} else if homeDir, homeErr := os.UserHomeDir(); homeErr == nil {
		baseDir = filepath.Join(homeDir, ".local", "share", "knirvserver", "knirvgateway", "runtime")
	} else {
		logger.Warn("Could not determine runtime data directory, falling back to system temp", zap.Error(err))
		baseDir = filepath.Join(os.TempDir(), "knirvgateway-runtime")
	}

	// Ensure base directory exists with proper permissions
	if err := os.MkdirAll(baseDir, 0750); err != nil {
		return nil, fmt.Errorf("failed to create runtime base directory: %w", err)
	}

	r := &Runtime{
		BaseDir:          baseDir,
		WebGUIStaticDir:  filepath.Join(baseDir, "webgui-static"),
		OracleBinaryPath: filepath.Join(baseDir, "knirv-oracle"),
		logger:           logger,
		webGUIFS:         webGUIFS,
		oracleBinary:     oracleBinary,
	}

	return r, nil
}

// Setup extracts all embedded files to the runtime directory
func (r *Runtime) Setup() error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.extracted {
		r.logger.Info("Runtime already setup")
		return nil
	}

	r.logger.Info("Setting up runtime environment", zap.String("baseDir", r.BaseDir))

	// Create base directory
	if err := os.MkdirAll(r.BaseDir, 0755); err != nil {
		return fmt.Errorf("failed to create runtime directory: %w", err)
	}

	// Extract WebGUI static files (Next.js built output from webgui/out/).
	r.logger.Info("Extracting embedded WebGUI static files...")
	if err := r.extractWebGUI(r.WebGUIStaticDir); err != nil {
		return fmt.Errorf("failed to extract WebGUI static files: %w", err)
	}

	// Oracle binary extraction removed (oracle moved to KNIRVSERVER).

	r.extracted = true
	r.logger.Info("Runtime setup complete",
		zap.String("webguiStaticDir", r.WebGUIStaticDir),
	)

	return nil
}

// extractWebGUI extracts only the built WebGUI static files (webgui/out/).
// The embed directive now targets all:webgui/out exclusively, so only the
// Next.js static export is available — no source files, node_modules, or
// intermediate build artifacts are embedded.
func (r *Runtime) extractWebGUI(targetDir string) error {
	r.logger.Info("Extracting embedded WebGUI static files", zap.String("target", targetDir))

	files, err := collectEmbeddedWebGUIFiles(r.webGUIFS)
	if err != nil {
		return fmt.Errorf("failed to read embedded WebGUI files: %w", err)
	}
	if len(files) == 0 {
		r.logger.Info("No WebGUI static files found, creating basic page")
		files = []embeddedFile{{rel: "index.html", data: webGUIFallbackHTML("KNIRV WebGUI", "Welcome to the KNIRV Network WebGUI")}}
	}

	skipped, err := extractCachedFiles(files, targetDir)
	if err != nil {
		return fmt.Errorf("failed to extract WebGUI static files: %w", err)
	}
	if skipped {
		r.logger.Info("WebGUI static files unchanged, skipping extraction", zap.String("target", targetDir))
	}
	return nil
}

// createFallbackHTML writes a minimal index.html when no built files are available.
func (r *Runtime) createFallbackHTML(dir, title, subtitle string) error {
	return writeFileAtomically(filepath.Join(dir, "index.html"), webGUIFallbackHTML(title, subtitle), 0644)
}

// isDirEmpty returns true if the directory contains no files or subdirectories.
func isDirEmpty(dir string) (bool, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false, err
	}
	return len(entries) == 0, nil
}

// Cleanup removes the runtime directory
func (r *Runtime) Cleanup() error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if !r.extracted {
		return nil
	}

	r.logger.Info("Cleaning up runtime environment", zap.String("baseDir", r.BaseDir))
	if err := os.RemoveAll(r.BaseDir); err != nil {
		return fmt.Errorf("failed to cleanup runtime directory: %w", err)
	}
	r.extracted = false
	return nil
}

// GetWebGUIStaticPath returns the path to the webgui static files
func (r *Runtime) GetWebGUIStaticPath() string {
	return r.WebGUIStaticDir
}

// GetOracleBinaryPath returns the path to the extracted knirv-oracle binary
func (r *Runtime) GetOracleBinaryPath() string {
	return r.OracleBinaryPath
}

// IsExtracted returns whether the runtime has been extracted
func (r *Runtime) IsExtracted() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.extracted
}
