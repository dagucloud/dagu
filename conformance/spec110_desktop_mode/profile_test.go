// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec110_desktop_mode

import (
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDesktopProfileSelectsFolders shows the desktop CLI following the
// desktop profile over ambient path variables, taking what the profile
// leaves out from its config file, and naming each ignored variable once.
func TestDesktopProfileSelectsFolders(t *testing.T) {
	t.Parallel()
	install := newDesktopInstall(t)
	root := t.TempDir()
	configFile := filepath.Join(root, "config", "config.yaml")
	writeFile(t, configFile, "paths:\n  base_config: "+filepath.ToSlash(filepath.Join(root, "file-base.yaml"))+"\n")
	install.writeProfile(t, profile{
		ConfigFile: configFile,
		Paths: map[string]string{
			"paths.data_dir": filepath.Join(root, "data"),
			"paths.dags_dir": filepath.Join(root, "dags"),
		},
	})
	env := []string{
		"DAGU_HOME=" + filepath.Join(root, "other-home"),
		"DAGU_DATA_DIR=" + filepath.Join(root, "other-data"),
	}

	result := install.run(t, env, "config")

	result.ExpectExitCode(0)
	requireLine(t, result.Stdout(), "Config file:", configFile)
	requireLine(t, result.Stdout(), "Data directory:", filepath.Join(root, "data"))
	requireLine(t, result.Stdout(), "DAGs directory:", filepath.Join(root, "dags"))
	requireLine(t, result.Stdout(), "Base config:", filepath.Join(root, "file-base.yaml"))
	for _, name := range []string{"DAGU_HOME", "DAGU_DATA_DIR"} {
		require.Equal(t, 1, strings.Count(result.Stderr(), name+ignoredVariableLine+"\n"), result.Stderr())
	}
}

// TestDesktopProfileAgreeingVariable shows that a variable that gives the
// folder the profile gives is not named.
func TestDesktopProfileAgreeingVariable(t *testing.T) {
	t.Parallel()
	install := newDesktopInstall(t)
	root := t.TempDir()
	data := filepath.Join(root, "data")
	install.writeProfile(t, profile{ConfigFile: filepath.Join(root, "config.yaml"), Paths: map[string]string{"paths.data_dir": data}})

	result := install.run(t, []string{"DAGU_HOME=", "DAGU_DATA_DIR=" + data}, "config")

	result.ExpectExitCode(0)
	requireLine(t, result.Stdout(), "Data directory:", data)
	result.ExpectStderrNotContains(ignoredVariableLine)
}

// TestDesktopProfileFlags shows that --dagu-home and --config select the
// profile as a binary without the marker does, and name no variable.
func TestDesktopProfileFlags(t *testing.T) {
	t.Parallel()
	install := newDesktopInstall(t)
	root := t.TempDir()
	install.writeProfile(t, profile{
		ConfigFile: filepath.Join(root, "config.yaml"),
		Paths:      map[string]string{"paths.data_dir": filepath.Join(root, "profile-data")},
	})
	flagHome := filepath.Join(root, "flag-home")
	configFile := filepath.Join(root, "flag.yaml")
	writeFile(t, configFile, "")
	envData := filepath.Join(root, "env-data")

	result := install.run(t, nil, "config", "--dagu-home", flagHome)
	result.ExpectExitCode(0)
	requireLine(t, result.Stdout(), "Data directory:", filepath.Join(flagHome, "data"))
	result.ExpectStderrNotContains(ignoredVariableLine)

	result = install.run(t, []string{"DAGU_DATA_DIR=" + envData}, "config", "--config", configFile)
	result.ExpectExitCode(0)
	requireLine(t, result.Stdout(), "Data directory:", envData)
	result.ExpectStderrNotContains(ignoredVariableLine)
}

// TestDesktopBinaryWithoutProfile shows a desktop binary whose settings file
// is missing or records no profile resolving as a binary without the marker.
func TestDesktopBinaryWithoutProfile(t *testing.T) {
	t.Parallel()
	for _, settings := range []string{"", `{"window": {"width": 1200}}`} {
		install := newDesktopInstall(t)
		if settings != "" {
			install.writeSettings(t, settings)
		}
		envData := filepath.Join(t.TempDir(), "env-data")

		result := install.run(t, []string{"DAGU_DATA_DIR=" + envData}, "config")

		result.ExpectExitCode(0)
		requireLine(t, result.Stdout(), "Data directory:", envData)
		result.ExpectStderrNotContains(ignoredVariableLine)
	}
}

// TestDesktopSettingsUnreadable shows a desktop binary refusing a settings
// file that is not valid JSON or records a profile without a config file.
func TestDesktopSettingsUnreadable(t *testing.T) {
	t.Parallel()
	for _, settings := range []string{`{"profile":`, `{"profile": {"paths": {}}}`} {
		install := newDesktopInstall(t)
		install.writeSettings(t, settings)

		result := install.run(t, nil, "config")

		result.ExpectExitCode(1)
		result.ExpectStderrContains(cannotReadSettingsAt + install.settingsFile() + ": ")
	}
}

// TestBinaryWithoutMarkerIgnoresSettings shows that a binary without the
// marker reads neither the profile nor a broken settings file.
func TestBinaryWithoutMarkerIgnoresSettings(t *testing.T) {
	t.Parallel()
	install := newInstall(t, harness.Binary(t))
	root := t.TempDir()
	envData := filepath.Join(root, "env-data")

	install.writeProfile(t, profile{
		ConfigFile: filepath.Join(root, "config.yaml"),
		Paths:      map[string]string{"paths.data_dir": filepath.Join(root, "profile-data")},
	})
	result := install.run(t, []string{"DAGU_DATA_DIR=" + envData}, "config")
	result.ExpectExitCode(0)
	requireLine(t, result.Stdout(), "Data directory:", envData)
	result.ExpectStderrNotContains(ignoredVariableLine)

	install.writeSettings(t, "{")
	install.run(t, nil, "config").ExpectExitCode(0)
}

// TestDesktopServiceProfileWithoutMarker shows the desktop service of a
// binary without the marker serving the recorded profile, not the config
// file at the default location, which would listen on every address.
func TestDesktopServiceProfileWithoutMarker(t *testing.T) {
	t.Parallel()
	// The binary must not reach the Desktop folder of the user.
	require.NoError(t, harness.RequireTestHooks(harness.Binary(t)))
	install := newInstall(t, harness.CopyBinary(t, t.TempDir()))
	p := install.writeServerProfile(t)
	home := t.TempDir()
	writeFile(t, filepath.Join(home, ".dagu", "config.yaml"), "host: \"0.0.0.0\"\n")
	port := harness.FreePort(t)
	// An empty DAGU_HOST leaves the host to the config file.
	env := append(serverEnv(port), "DAGU_HOST=", "HOME="+home, "USERPROFILE="+home)

	service, _ := install.startDesktopService(t, env)

	awaitAPI(t, service, port)
	var h health
	socket := socketClient(filepath.Join(install.folder, runtimeFolder, p.key(t)+".sock"))
	require.Equal(t, http.StatusOK, send(t, socket, http.MethodGet, socketOrigin+"/api/v1/health", "", nil, &h))
	assert.Equal(t, p.id(t), h.ProfileID)
}

// TestDesktopBinaryThroughLink shows that a symbolic link to a desktop
// binary, in a folder without the marker, is a desktop binary.
func TestDesktopBinaryThroughLink(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("creating a symbolic link needs a privilege on Windows")
	}
	desktopBinary := newDesktopInstall(t).binary
	link := filepath.Join(t.TempDir(), filepath.Base(desktopBinary))
	require.NoError(t, os.Symlink(desktopBinary, link))
	install := newInstall(t, link)
	root := t.TempDir()
	data := filepath.Join(root, "data")
	install.writeProfile(t, profile{ConfigFile: filepath.Join(root, "config.yaml"), Paths: map[string]string{"paths.data_dir": data}})

	result := install.run(t, nil, "config")

	result.ExpectExitCode(0)
	requireLine(t, result.Stdout(), "Data directory:", data)
}
