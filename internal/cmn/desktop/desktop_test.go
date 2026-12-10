// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package desktop

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReadSettings(t *testing.T) {
	folder := useFolder(t)
	settingsFile := filepath.Join(folder, settingsFileName)
	configFile := filepath.Join(folder, "config.yaml")
	dataDir := filepath.Join(folder, "data")

	t.Run("Missing", func(t *testing.T) {
		settings, err := ReadSettings()
		require.NoError(t, err)
		assert.Nil(t, settings.Profile)
	})

	t.Run("Profile", func(t *testing.T) {
		writeSettings(t, settingsFile, `{
  "profile": {"configFile": "`+jsonPath(configFile)+`", "paths": {"paths.data_dir": "`+jsonPath(dataDir)+`"}},
  "desktopUser": {"storeId": "c0b7e5d2f81a4e39", "userId": "7f3a91e0"},
  "window": {"width": 1200}
}`)
		settings, err := ReadSettings()
		require.NoError(t, err)
		assert.Equal(t, &Profile{ConfigFile: configFile, Paths: map[string]string{"paths.data_dir": dataDir}}, settings.Profile)
		assert.Equal(t, settingsFile, settings.File)
	})

	// desktopUser fails only the desktop service, which reads it.
	t.Run("DesktopUser", func(t *testing.T) {
		writeSettings(t, settingsFile, `{"desktopUser": {"storeId": "c0b7e5d2f81a4e39", "userId": "7f3a91e0"}}`)
		settings, err := ReadSettings()
		require.NoError(t, err)
		binding, err := settings.DesktopUser()
		require.NoError(t, err)
		assert.Equal(t, &UserBinding{StoreID: "c0b7e5d2f81a4e39", UserID: "7f3a91e0"}, binding)

		writeSettings(t, settingsFile, `{"desktopUser": "7f3a91e0"}`)
		settings, err = ReadSettings()
		require.NoError(t, err)
		_, err = settings.DesktopUser()
		var settingsErr *SettingsError
		require.ErrorAs(t, err, &settingsErr)
		assert.True(t, strings.HasPrefix(err.Error(), "Cannot read Dagu Desktop settings "+settingsFile+": desktopUser: "), err.Error())
	})

	t.Run("StoreKeys", func(t *testing.T) {
		writeSettings(t, settingsFile, `{"storeKeys": {"`+jsonPath(dataDir+string(filepath.Separator))+`": "fingerprint"}}`)
		settings, err := ReadSettings()
		require.NoError(t, err)
		assert.Equal(t, "fingerprint", settings.StoreKeyFingerprint(dataDir))
		assert.Empty(t, settings.StoreKeyFingerprint(filepath.Join(folder, "other")))

		if runtime.GOOS == "windows" {
			t.Skip("creating a symbolic link needs a privilege on Windows")
		}
		require.NoError(t, os.MkdirAll(dataDir, 0o700))
		link := filepath.Join(t.TempDir(), "data")
		require.NoError(t, os.Symlink(dataDir, link))
		assert.Equal(t, "fingerprint", settings.StoreKeyFingerprint(link))
	})

	invalid := []struct {
		name    string
		content string
		cause   string
	}{
		{name: "NotJSON", content: `{"profile":`, cause: "unexpected end of JSON input"},
		{name: "WrongType", content: `{"profile": {"paths": {"paths.data_dir": 1}}}`, cause: "cannot unmarshal number"},
		{name: "NoConfigFile", content: `{"profile": {"paths": {}}}`, cause: "profile.configFile is missing"},
		{name: "RelativeConfigFile", content: `{"profile": {"configFile": "config.yaml"}}`, cause: "profile.configFile \"config.yaml\" is not an absolute path"},
		{
			name:    "RelativePath",
			content: `{"profile": {"configFile": "` + jsonPath(configFile) + `", "paths": {"paths.data_dir": "data"}}}`,
			cause:   "profile.paths paths.data_dir \"data\" is not an absolute path",
		},
		{name: "RelativeStoreKeyFolder", content: `{"storeKeys": {"data": "fingerprint"}}`, cause: "storeKeys \"data\" is not an absolute path"},
		{
			name:    "EmptyFingerprint",
			content: `{"storeKeys": {"` + jsonPath(dataDir) + `": ""}}`,
			cause:   "has an empty fingerprint",
		},
	}
	for _, tt := range invalid {
		t.Run(tt.name, func(t *testing.T) {
			writeSettings(t, settingsFile, tt.content)
			_, err := ReadSettings()
			var settingsErr *SettingsError
			require.ErrorAs(t, err, &settingsErr)
			assert.True(t, strings.HasPrefix(err.Error(), "Cannot read Dagu Desktop settings "+settingsFile+": "), err.Error())
			assert.Contains(t, err.Error(), tt.cause)
		})
	}
}

// TestFolderIgnoresEnvironment shows that the variables a process may
// inherit from another environment do not move the Desktop folder.
func TestFolderIgnoresEnvironment(t *testing.T) {
	moved := t.TempDir()
	t.Setenv("HOME", moved)
	t.Setenv("XDG_DATA_HOME", moved)
	t.Setenv("LOCALAPPDATA", moved)

	folder, err := Folder()

	require.NoError(t, err)
	assert.False(t, strings.HasPrefix(folder, moved), folder)
	want := map[string]string{
		"darwin":  filepath.Join("Library", "Application Support", "Dagu Desktop"),
		"windows": "Dagu Desktop",
	}[runtime.GOOS]
	if want == "" {
		want = filepath.Join(".local", "share", "dagu-desktop")
	}
	assert.True(t, strings.HasSuffix(folder, string(filepath.Separator)+want), folder)
}

func TestIsDesktopExecutable(t *testing.T) {
	desktopDir := t.TempDir()
	executable := filepath.Join(desktopDir, "dagu")
	require.NoError(t, os.WriteFile(executable, nil, 0o600))
	plain := filepath.Join(t.TempDir(), "dagu")
	require.NoError(t, os.WriteFile(plain, nil, 0o600))

	assert.False(t, isDesktopExecutable(executable))

	require.NoError(t, os.WriteFile(filepath.Join(desktopDir, markerName), nil, 0o600))
	assert.True(t, isDesktopExecutable(executable))
	assert.False(t, isDesktopExecutable(plain))

	if runtime.GOOS == "windows" {
		t.Skip("creating a symbolic link needs a privilege on Windows")
	}
	link := filepath.Join(t.TempDir(), "dagu")
	require.NoError(t, os.Symlink(executable, link))
	assert.True(t, isDesktopExecutable(link))
}

// useFolder points the Desktop folder at a new folder for the test.
func useFolder(t *testing.T) string {
	t.Helper()
	folder := t.TempDir()
	useFolderAt(t, folder)
	return folder
}

// useFolderAt points the Desktop folder at folder for the test.
func useFolderAt(t *testing.T, folder string) {
	t.Helper()
	previous := folderOverride
	folderOverride = folder
	t.Cleanup(func() { folderOverride = previous })
}

func writeSettings(t *testing.T, path, content string) {
	t.Helper()
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
}

// jsonPath escapes the separators of a Windows path for a JSON string.
func jsonPath(path string) string {
	return strings.ReplaceAll(path, `\`, `\\`)
}
