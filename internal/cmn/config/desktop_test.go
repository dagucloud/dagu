// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/desktop"
	"github.com/spf13/pflag"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestLoad_DesktopProfile shows the desktop profile winning over the config
// file and every ambient path variable, the config file supplying what the
// profile leaves out, and one line for each variable that disagrees.
func TestLoad_DesktopProfile(t *testing.T) {
	home := isolateHome(t)
	profileDir := filepath.Join(home, "profile")
	configFile := writeConfig(t, filepath.Join(home, "config.yaml"), fmt.Sprintf(`
paths:
  data_dir: %s
  log_dir: %s
`, filepath.Join(home, "file-data"), filepath.Join(home, "file-logs")))
	t.Setenv("DAGU_HOME", filepath.Join(home, "env-home"))
	t.Setenv("DAGU_DATA_DIR", filepath.Join(home, "env-data"))
	t.Setenv("DAGU__ADMIN_LOGS_DIR", filepath.Join(home, "env-admin"))
	t.Setenv("DAGU_PATHS.LOG_DIR", filepath.Join(home, "env-logs"))
	t.Setenv("DAGU_PATHS", "set")
	useDesktopProfile(t, &desktop.Profile{
		ConfigFile: configFile,
		Paths: map[string]string{
			"paths.data_dir":  filepath.Join(profileDir, "data"),
			"paths.dags_dir":  filepath.Join(profileDir, "dags"),
			"paths.users_dir": filepath.Join(profileDir, "users"),
		},
	})

	cfg, loader, stderr := loadDesktop(t, viper.New())

	assert.Equal(t, configFile, cfg.Paths.ConfigFileUsed)
	assert.Equal(t, filepath.Join(profileDir, "data"), cfg.Paths.DataDir)
	assert.Equal(t, filepath.Join(profileDir, "dags"), cfg.Paths.DAGsDir)
	assert.Equal(t, filepath.Join(profileDir, "users"), cfg.Paths.UsersDir)
	assert.Equal(t, filepath.Join(home, "file-logs"), cfg.Paths.LogDir)
	assert.Equal(t, ignoredLines("DAGU_DATA_DIR", "DAGU_HOME", "DAGU_PATHS", "DAGU_PATHS.LOG_DIR", "DAGU__ADMIN_LOGS_DIR"), stderr)
	assert.Contains(t, loader.Settings(cfg), Setting{Key: "paths.data_dir", Value: filepath.Join(profileDir, "data"), Source: SourceFile})
	// Runs and steps that the process starts do not inherit the variables.
	baseEnv := cfg.Core.BaseEnv.AsSlice()
	for _, name := range []string{"DAGU_HOME", "DAGU_DATA_DIR", "DAGU_PATHS", "DAGU_PATHS.LOG_DIR", "DAGU__ADMIN_LOGS_DIR"} {
		_, ok := envValue(baseEnv, name)
		assert.False(t, ok, name)
	}
}

// TestLoad_DesktopProfileImported shows that a profile recorded from what an
// environment resolves to prints nothing in that environment.
func TestLoad_DesktopProfileImported(t *testing.T) {
	home := isolateHome(t)
	daguHome := filepath.Join(home, "dagu")
	writeConfig(t, filepath.Join(daguHome, "config.yaml"), fmt.Sprintf("log_dir: %s\npaths:\n  dags_dir: %s\n",
		filepath.Join(home, "logs"), filepath.Join(home, "workflows")))
	t.Setenv("DAGU_HOME", daguHome)
	t.Setenv("DAGU_DATA_DIR", filepath.Join(home, "data"))
	useDesktopSettings(t, nil, nil)
	ambient, _, _ := loadDesktop(t, viper.New())

	recorded := pathSettingValues(ambient.Paths)
	delete(recorded, "paths.executable")
	delete(recorded, "paths.docs_dir")
	useDesktopProfile(t, &desktop.Profile{ConfigFile: ambient.Paths.ConfigFileUsed, Paths: recorded})
	cfg, _, stderr := loadDesktop(t, viper.New())

	assert.Empty(t, stderr)
	assert.Equal(t, ambient.Paths.ConfigFileUsed, cfg.Paths.ConfigFileUsed)
	assert.Equal(t, ambient.Paths.DataDir, cfg.Paths.DataDir)
	assert.Equal(t, ambient.Paths.DAGsDir, cfg.Paths.DAGsDir)
	assert.Equal(t, ambient.Paths.UsersDir, cfg.Paths.UsersDir)
	assert.False(t, cfg.Paths.Explicit.EventStoreDir, "the profile records the default too")
}

// TestLoad_DesktopProfileLegacyNamespacesDir shows a profile that an older
// Dagu Desktop recorded, which names the folder of namespaces
// paths.projects_dir, setting it over the config file's old key with no
// warning, and the variable of the old key ignored like the others.
func TestLoad_DesktopProfileLegacyNamespacesDir(t *testing.T) {
	home := isolateHome(t)
	profileDir := filepath.Join(home, "profile", "projects")
	configFile := writeConfig(t, filepath.Join(home, "config.yaml"), fmt.Sprintf(
		"paths:\n  projects_dir: %s\n", filepath.Join(home, "file-projects")))
	t.Setenv("DAGU_PROJECTS_DIR", filepath.Join(home, "env-projects"))
	useDesktopProfile(t, &desktop.Profile{
		ConfigFile: configFile,
		Paths:      map[string]string{"paths.projects_dir": profileDir},
	})

	cfg, _, stderr := loadDesktop(t, viper.New())

	assert.Equal(t, profileDir, cfg.Paths.NamespacesDir)
	for _, warning := range cfg.Warnings {
		assert.NotContains(t, warning, "projects_dir")
	}
	assert.Equal(t, ignoredLines("DAGU_PROJECTS_DIR"), stderr)
	assert.Equal(t, profileDir, ProfilePaths(cfg.Paths, true)["paths.namespaces_dir"])
}

// TestLoad_DesktopProfileNotSelected shows the cases that resolve as a binary
// without the marker: a flag that names a profile, and settings without one.
func TestLoad_DesktopProfileNotSelected(t *testing.T) {
	tests := []struct {
		name    string
		profile *desktop.Profile
		opts    func(home string) []ConfigLoaderOption
	}{
		{
			name:    "DaguHomeFlag",
			profile: &desktop.Profile{Paths: map[string]string{"paths.data_dir": "/profile/data"}},
			opts: func(home string) []ConfigLoaderOption {
				return []ConfigLoaderOption{WithAppHomeDir(filepath.Join(home, "flag-home"))}
			},
		},
		{
			name:    "ConfigFlag",
			profile: &desktop.Profile{Paths: map[string]string{"paths.data_dir": "/profile/data"}},
			opts: func(home string) []ConfigLoaderOption {
				return []ConfigLoaderOption{WithConfigFile(filepath.Join(home, "flag.yaml"))}
			},
		},
		{
			name: "NoProfile",
			opts: func(string) []ConfigLoaderOption { return nil },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home := isolateHome(t)
			writeConfig(t, filepath.Join(home, "flag.yaml"), "")
			envData := filepath.Join(home, "env-data")
			t.Setenv("DAGU_DATA_DIR", envData)
			useDesktopProfile(t, tt.profile)

			cfg, _, stderr := loadDesktop(t, viper.New(), tt.opts(home)...)

			assert.Equal(t, envData, cfg.Paths.DataDir)
			assert.Empty(t, stderr)
			assert.Equal(t, envData, os.Getenv("DAGU_DATA_DIR"))
		})
	}
}

// TestLoad_DesktopProfileMissingConfigFile shows that a recorded config file
// that does not exist reads as empty: the config.yaml at the default location
// is not read in its place.
func TestLoad_DesktopProfileMissingConfigFile(t *testing.T) {
	home := isolateHome(t)
	writeConfig(t, filepath.Join(home, ".config", AppSlug, "config.yaml"), "port: 9999\n")
	missing := filepath.Join(home, "desktop", "config.yaml")
	useDesktopProfile(t, &desktop.Profile{ConfigFile: missing})

	cfg, _, _ := loadDesktop(t, viper.New())

	assert.Empty(t, cfg.Paths.ConfigFileUsed)
	assert.Equal(t, missing, cfg.Paths.DefaultConfigFile)
	assert.Equal(t, 8080, cfg.Server.Port)
}

// TestLoad_DesktopProfileIgnoresXDGDataHome shows that a setting the profile
// leaves out takes the default of an environment without XDG_DATA_HOME.
func TestLoad_DesktopProfileIgnoresXDGDataHome(t *testing.T) {
	home := isolateHome(t)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "xdg"))
	useDesktopProfile(t, &desktop.Profile{ConfigFile: filepath.Join(home, "config.yaml")})

	cfg, _, stderr := loadDesktop(t, viper.New())

	assert.Equal(t, filepath.Join(defaultDataHome(home), AppSlug, "data"), cfg.Paths.DataDir)
	assert.Equal(t, ignoredLines("XDG_DATA_HOME"), stderr)
}

// TestLoad_DesktopProfileFlagFolder shows that a flag that sets a folder
// overrides the profile, while the deprecated key of the config file does
// not.
func TestLoad_DesktopProfileFlagFolder(t *testing.T) {
	home := isolateHome(t)
	configFile := writeConfig(t, filepath.Join(home, "config.yaml"), fmt.Sprintf("dags_dir: %s\n", filepath.Join(home, "legacy")))
	profileDAGs := filepath.Join(home, "profile-dags")
	useDesktopProfile(t, &desktop.Profile{
		ConfigFile: configFile,
		Paths:      map[string]string{"paths.dags_dir": profileDAGs},
	})

	cfg, _, _ := loadDesktop(t, viper.New())
	assert.Equal(t, profileDAGs, cfg.Paths.DAGsDir)

	flagDAGs := filepath.Join(home, "flag-dags")
	flags := pflag.NewFlagSet("start-all", pflag.ContinueOnError)
	flags.String("dags", "", "")
	require.NoError(t, flags.Set("dags", flagDAGs))
	v := viper.New()
	require.NoError(t, v.BindPFlag("dags", flags.Lookup("dags")))

	cfg, _, _ = loadDesktop(t, v, WithFlags(map[string]string{"dags": "--dags"}))
	assert.Equal(t, flagDAGs, cfg.Paths.DAGsDir)
}

// TestLoad_DesktopStoreKey shows a desktop binary taking the fingerprint
// recorded for the data folder it resolves, with or without the desktop
// profile, and another binary taking none.
func TestLoad_DesktopStoreKey(t *testing.T) {
	home := isolateHome(t)
	flagHome := filepath.Join(home, "flag-home")
	useDesktopSettings(t, &desktop.Settings{
		StoreKeys: map[string]string{filepath.Join(flagHome, "data"): "fingerprint"},
	}, nil)

	cfg, _, _ := loadDesktop(t, viper.New(), WithAppHomeDir(flagHome))
	require.NotNil(t, cfg.Desktop)
	assert.Equal(t, "fingerprint", cfg.Desktop.StoreKeyFingerprint)

	cfg, _, _ = loadDesktop(t, viper.New())
	require.NotNil(t, cfg.Desktop)
	assert.Empty(t, cfg.Desktop.StoreKeyFingerprint)

	useDesktopSettings(t, nil, nil)
	cfg, _, _ = loadDesktop(t, viper.New(), WithAppHomeDir(flagHome))
	assert.Nil(t, cfg.Desktop)
}

// TestLoad_DesktopService shows the desktop service of a binary without the
// marker in desktop mode, with the fingerprint recorded for its data
// folder, while another process of that binary is not.
func TestLoad_DesktopService(t *testing.T) {
	home := isolateHome(t)
	flagHome := filepath.Join(home, "flag-home")
	useServiceSettings(t, &desktop.Settings{StoreKeys: map[string]string{filepath.Join(flagHome, "data"): "fingerprint"}})

	cfg, _, _ := loadDesktop(t, viper.New(), WithAppHomeDir(flagHome), WithDesktopService())
	require.NotNil(t, cfg.Desktop)
	assert.True(t, cfg.Desktop.Service)
	assert.Equal(t, "fingerprint", cfg.Desktop.StoreKeyFingerprint)

	cfg, _, _ = loadDesktop(t, viper.New(), WithAppHomeDir(flagHome))
	assert.Nil(t, cfg.Desktop)
}

// TestLoad_DesktopServiceProfile shows the desktop service of a binary
// without the marker using the recorded profile over the config file at the
// default location, which another process of that binary reads.
func TestLoad_DesktopServiceProfile(t *testing.T) {
	home := isolateHome(t)
	defaultConfig := writeConfig(t, filepath.Join(home, ".config", AppSlug, "config.yaml"), "")
	profileDir := filepath.Join(home, "profile")
	configFile := writeConfig(t, filepath.Join(profileDir, "config.yaml"), "")
	useServiceSettings(t, &desktop.Settings{
		File: "/desktop/settings.json",
		Profile: &desktop.Profile{
			ConfigFile: configFile,
			Paths: map[string]string{
				"paths.data_dir": filepath.Join(profileDir, "data"),
				"paths.dags_dir": filepath.Join(profileDir, "dags"),
			},
		},
	})

	cfg, _, _ := loadDesktop(t, viper.New(), WithDesktopService())
	assert.Equal(t, configFile, cfg.Paths.ConfigFileUsed)
	assert.Equal(t, filepath.Join(profileDir, "data"), cfg.Paths.DataDir)
	assert.Equal(t, filepath.Join(profileDir, "dags"), cfg.Paths.DAGsDir)

	cfg, _, _ = loadDesktop(t, viper.New())
	assert.Equal(t, defaultConfig, cfg.Paths.ConfigFileUsed)
}

func TestLoad_DesktopSettingsError(t *testing.T) {
	isolateHome(t)
	settingsErr := &desktop.SettingsError{Path: "/desktop/settings.json", Err: errors.New("unexpected end of JSON input")}
	useDesktopSettings(t, nil, settingsErr)

	_, err := NewConfigLoader(viper.New()).Load()

	require.ErrorIs(t, err, settingsErr)
}

// isolateHome points the home folder at a new folder and clears the
// variables that move Dagu's folders, restoring them when the test ends.
func isolateHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("DAGU_HOME", "")
	t.Setenv("DAGU_PATHS", "")
	for _, variable := range pathVariables() {
		t.Setenv(variable.name, "")
	}
	return home
}

func writeConfig(t *testing.T, path, content string) string {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

// useDesktopProfile makes Load run as a desktop binary whose settings file
// records profile.
func useDesktopProfile(t *testing.T, profile *desktop.Profile) {
	t.Helper()
	useDesktopSettings(t, &desktop.Settings{Profile: profile, File: "/desktop/settings.json"}, nil)
}

// useDesktopSettings makes Load read settings and err as the Dagu Desktop
// settings. Nil settings stand for a binary without the marker.
func useDesktopSettings(t *testing.T, settings *desktop.Settings, err error) {
	t.Helper()
	previous := desktopSettings
	desktopSettings = func(bool) (*desktop.Settings, error) { return settings, err }
	t.Cleanup(func() { desktopSettings = previous })
}

// useServiceSettings makes Load read settings as the Dagu Desktop settings
// in the desktop service only, as on a binary without the marker.
func useServiceSettings(t *testing.T, settings *desktop.Settings) {
	t.Helper()
	previous := desktopSettings
	desktopSettings = func(service bool) (*desktop.Settings, error) {
		if !service {
			return nil, nil
		}
		return settings, nil
	}
	t.Cleanup(func() { desktopSettings = previous })
}

// loadDesktop loads as the CLI does with opts, and returns what Load printed
// to standard error.
func loadDesktop(t *testing.T, v *viper.Viper, opts ...ConfigLoaderOption) (*Config, *ConfigLoader, string) {
	t.Helper()
	var stderr bytes.Buffer
	loader := NewConfigLoader(v, opts...)
	loader.stderr = &stderr
	cfg, err := loader.Load()
	require.NoError(t, err)
	return cfg, loader, stderr.String()
}

func ignoredLines(names ...string) string {
	var lines string
	for _, name := range names {
		lines += fmt.Sprintf(ignoredVariableLine, name)
	}
	return lines
}
