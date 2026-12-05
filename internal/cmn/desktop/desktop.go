// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

// Package desktop reads what Dagu Desktop shares with the dagu binary: the
// desktop-profile marker next to the executable and the settings file in the
// Desktop folder.
package desktop

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
)

const (
	// markerName names the file whose presence in the folder of the
	// executable makes it a desktop binary.
	markerName       = "desktop-profile"
	settingsFileName = "settings.json"
)

// folderOverride replaces the Desktop folder in a binary built for tests.
var folderOverride string

// Settings holds the members of the settings file that the binary reads.
type Settings struct {
	// Profile is the desktop profile, or nil when the file records none.
	Profile *Profile `json:"profile"`
	// StoreKeys maps an absolute data folder to the fingerprint of the store
	// key that Dagu Desktop records for it.
	StoreKeys map[string]string `json:"storeKeys"`
	// File is the settings file these settings came from.
	File string `json:"-"`
	// desktopUser is read only by the desktop service, so its form fails
	// no other process.
	desktopUser json.RawMessage
}

// UserBinding names the desktop user: the identity of its user store and its
// user ID.
type UserBinding struct {
	StoreID string `json:"storeId"`
	UserID  string `json:"userId"`
}

// Profile is the config file and the folders that Dagu Desktop records for
// its service and its CLI.
type Profile struct {
	// ConfigFile is the absolute config file, which may not exist.
	ConfigFile string `json:"configFile"`
	// Paths maps paths.* settings, such as paths.data_dir, to absolute paths.
	Paths map[string]string `json:"paths"`
}

// SettingsError reports a settings file that cannot be read or holds a
// member of the wrong form.
type SettingsError struct {
	Path string
	Err  error
}

func (e *SettingsError) Error() string {
	return fmt.Sprintf("Cannot read Dagu Desktop settings %s: %v", e.Path, e.Err)
}

func (e *SettingsError) Unwrap() error {
	return e.Err
}

// IsDesktopBinary reports whether the folder of the running executable, with
// symbolic links resolved, holds the desktop-profile marker.
func IsDesktopBinary() bool {
	executable, err := os.Executable()
	if err != nil {
		return false
	}
	return isDesktopExecutable(executable)
}

func isDesktopExecutable(executable string) bool {
	if resolved, err := filepath.EvalSymlinks(executable); err == nil {
		executable = resolved
	}
	return fileutil.IsFile(filepath.Join(filepath.Dir(executable), markerName))
}

// Folder returns the Desktop folder of the user that runs the process. It
// reads no environment variable, so every process of the user agrees on it.
func Folder() (string, error) {
	if folderOverride != "" {
		return folderOverride, nil
	}
	folder, err := defaultFolder()
	if err != nil {
		return "", fmt.Errorf("locate the Dagu Desktop folder: %w", err)
	}
	return folder, nil
}

// ReadSettings reads the settings file of the Desktop folder. A missing file
// gives empty settings. A file that cannot be read, is not valid JSON, or
// holds a member of the wrong type, a profile without a config file, a path
// that is not absolute, or an empty fingerprint gives a *SettingsError.
func ReadSettings() (Settings, error) {
	folder, err := Folder()
	if err != nil {
		return Settings{}, err
	}
	path := filepath.Join(folder, settingsFileName)
	data, err := fileutil.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Settings{File: path}, nil
	}
	if err != nil {
		return Settings{}, &SettingsError{Path: path, Err: err}
	}
	var file struct {
		Settings
		DesktopUser json.RawMessage `json:"desktopUser"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		return Settings{}, &SettingsError{Path: path, Err: err}
	}
	settings := file.Settings
	settings.desktopUser = file.DesktopUser
	if err := settings.Profile.validate(); err != nil {
		return Settings{}, &SettingsError{Path: path, Err: err}
	}
	if err := validateStoreKeys(settings.StoreKeys); err != nil {
		return Settings{}, &SettingsError{Path: path, Err: err}
	}
	settings.File = path
	return settings, nil
}

// StoreKeyFingerprint returns the fingerprint recorded for dataDir, or empty
// when the settings record none. A recorded folder that is dataDir under
// another name, through a symbolic link or another letter case, matches.
func (s Settings) StoreKeyFingerprint(dataDir string) string {
	folders := slices.Sorted(maps.Keys(s.StoreKeys))
	for _, folder := range folders {
		if filepath.Clean(folder) == filepath.Clean(dataDir) {
			return s.StoreKeys[folder]
		}
	}
	info, err := os.Stat(dataDir)
	if err != nil {
		return ""
	}
	for _, folder := range folders {
		if other, err := os.Stat(folder); err == nil && os.SameFile(info, other) {
			return s.StoreKeys[folder]
		}
	}
	return ""
}

// DesktopUser returns the binding of the desktop user that the settings
// record, or nil when they record none. A member of another form gives a
// *SettingsError.
func (s Settings) DesktopUser() (*UserBinding, error) {
	if len(s.desktopUser) == 0 {
		return nil, nil
	}
	var binding *UserBinding
	if err := json.Unmarshal(s.desktopUser, &binding); err != nil {
		return nil, &SettingsError{Path: s.File, Err: fmt.Errorf("desktopUser: %w", err)}
	}
	return binding, nil
}

func (p *Profile) validate() error {
	if p == nil {
		return nil
	}
	if p.ConfigFile == "" {
		return errors.New("profile.configFile is missing")
	}
	if !filepath.IsAbs(p.ConfigFile) {
		return fmt.Errorf("profile.configFile %q is not an absolute path", p.ConfigFile)
	}
	for _, key := range slices.Sorted(maps.Keys(p.Paths)) {
		if path := p.Paths[key]; !filepath.IsAbs(path) {
			return fmt.Errorf("profile.paths %s %q is not an absolute path", key, path)
		}
	}
	return nil
}

func validateStoreKeys(storeKeys map[string]string) error {
	for _, folder := range slices.Sorted(maps.Keys(storeKeys)) {
		if !filepath.IsAbs(folder) {
			return fmt.Errorf("storeKeys %q is not an absolute path", folder)
		}
		if storeKeys[folder] == "" {
			return fmt.Errorf("storeKeys %q has an empty fingerprint", folder)
		}
	}
	return nil
}
