package paths

import (
	"os"
	"path/filepath"
	"runtime"
)

const AppName = "MCPEngine"

type AppDataError struct {
	Op   string
	OS   string
	Path string
	Err  string
}

func (e *AppDataError) Error() string {
	if e.Path != "" {
		return "appdata " + e.Op + " " + e.Path + ": " + e.Err
	}
	if e.OS != "" {
		return "appdata " + e.Op + " on " + e.OS + ": " + e.Err
	}
	return "appdata " + e.Op + ": " + e.Err
}

// dataDirOverride is set by --data-dir (E8). Empty means the per-user default.
var dataDirOverride string

// SetDataDirOverride points every app data path at dir (E8).
func SetDataDirOverride(dir string) {
	dataDirOverride = dir
}

func GetAppDataDir() (string, error) {
	if dataDirOverride != "" {
		return dataDirOverride, nil
	}
	switch runtime.GOOS {
	case "windows":
		appData := os.Getenv("APPDATA")
		if appData == "" {
			return "", &AppDataError{Op: "GetAppDataDir", OS: "windows", Err: "APPDATA not set"}
		}
		return filepath.Join(appData, AppName), nil
	case "darwin":
		homeDir, err := os.UserHomeDir()
		if err != nil {
			return "", &AppDataError{Op: "GetAppDataDir", OS: "darwin", Err: err.Error()}
		}
		return filepath.Join(homeDir, "Library", "Application Support", AppName), nil
	default:
		configDir, err := os.UserConfigDir()
		if err != nil {
			return "", &AppDataError{Op: "GetAppDataDir", OS: runtime.GOOS, Err: err.Error()}
		}
		return filepath.Join(configDir, AppName), nil
	}
}

func GetMCPDir() (string, error) {
	appDataDir, err := GetAppDataDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(appDataDir, "mcp"), nil
}

func GetMCPConfigDir() (string, error) {
	mcpDir, err := GetMCPDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(mcpDir, "config"), nil
}

func GetMCPServersDir() (string, error) {
	mcpDir, err := GetMCPDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(mcpDir, "servers"), nil
}

func GetMCPLogsDir() (string, error) {
	mcpDir, err := GetMCPDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(mcpDir, "logs"), nil
}

func GetMCPMonitoringDir() (string, error) {
	mcpDir, err := GetMCPDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(mcpDir, "monitoring"), nil
}

func GetCacheDir() (string, error) {
	switch runtime.GOOS {
	case "windows":
		localAppData := os.Getenv("LOCALAPPDATA")
		if localAppData != "" {
			return filepath.Join(localAppData, AppName), nil
		}
		appData := os.Getenv("APPDATA")
		if appData == "" {
			return "", &AppDataError{Op: "GetCacheDir", OS: "windows", Err: "LOCALAPPDATA and APPDATA not set"}
		}
		return filepath.Join(appData, AppName, "Cache"), nil
	case "darwin":
		homeDir, err := os.UserHomeDir()
		if err != nil {
			return "", &AppDataError{Op: "GetCacheDir", OS: "darwin", Err: err.Error()}
		}
		return filepath.Join(homeDir, "Library", "Caches", AppName), nil
	default:
		cacheDir, err := os.UserCacheDir()
		if err != nil {
			return "", &AppDataError{Op: "GetCacheDir", OS: runtime.GOOS, Err: err.Error()}
		}
		return filepath.Join(cacheDir, AppName), nil
	}
}

func EnsureDir(dir string) error {
	if err := os.MkdirAll(dir, 0755); err != nil {
		return &AppDataError{Op: "EnsureDir", Path: dir, Err: err.Error()}
	}
	return nil
}

func EnsureAppDataDirs() error {
	dirs := []func() (string, error){
		GetAppDataDir,
		GetMCPDir,
		GetMCPConfigDir,
		GetMCPServersDir,
		GetMCPLogsDir,
		GetMCPMonitoringDir,
		GetCacheDir,
	}

	for _, getDirFunc := range dirs {
		dir, err := getDirFunc()
		if err != nil {
			return err
		}
		if err := EnsureDir(dir); err != nil {
			return err
		}
	}

	return nil
}

func GetPlanCacheDir() (string, error) {
	cacheDir, err := GetCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(cacheDir, "plan-cache"), nil
}

func GetDBPath() (string, error) {
	appDataDir, err := GetAppDataDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(appDataDir, "mcp_engine.db"), nil
}

func GetEmbeddingCachePath() (string, error) {
	cacheDir, err := GetCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(cacheDir, "embeddings.json"), nil
}
