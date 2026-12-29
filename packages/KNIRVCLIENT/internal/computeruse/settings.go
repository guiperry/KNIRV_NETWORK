package computeruse

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"knirv-installer/internal/computeruse/hotkey"
)

// SettingsVersion is the only settings schema this build reads or writes.
const SettingsVersion = 1

// Settings is the minimal local computer-control settings file (T-1018). Unknown
// JSON keys are ignored, so a newer file's extra keys never break this build.
type Settings struct {
	Version int `json:"version"`
	// StopChord is the global Stop chord, for example "Ctrl+Alt+J". Empty means
	// the default chord (hotkey.DefaultChord).
	StopChord string `json:"stop_chord,omitempty"`
}

// SettingsPathFor returns the settings file inside a user config dir:
// <configDir>/knirv/computer-control-settings.json. It does not create anything.
func SettingsPathFor(configDir string) string {
	return filepath.Join(configDir, "knirv", "computer-control-settings.json")
}

// LoadSettings reads path. A missing file is not an error and returns the
// defaults. A corrupt file, an unsupported version or a read error returns the
// defaults together with the error, so the caller can log it and go on.
func LoadSettings(path string) (Settings, error) {
	def := Settings{Version: SettingsVersion}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return def, nil
	}
	if err != nil {
		return def, fmt.Errorf("computer-control settings: %w", err)
	}
	var s Settings
	if err := json.Unmarshal(data, &s); err != nil {
		return def, fmt.Errorf("computer-control settings corrupt, using defaults: %w", err)
	}
	if s.Version != SettingsVersion {
		return def, fmt.Errorf("computer-control settings version %d unsupported, using defaults", s.Version)
	}
	return s, nil
}

// SaveSettings validates and writes s to path. The chord is stored in canonical
// form. The write is atomic: a temp file in the same directory, fsynced, then
// renamed over path. The file is 0600. An invalid chord writes nothing.
func SaveSettings(path string, s Settings) error {
	s.Version = SettingsVersion
	if s.StopChord != "" {
		c, err := hotkey.ValidateStopChord(s.StopChord)
		if err != nil {
			return err
		}
		s.StopChord = c.String()
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".cc-settings-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }() // no-op once renamed

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, 0o600); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}
