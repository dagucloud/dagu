// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package spec110_desktop_mode tests Spec 110 against a copy of DAGU_BIN in a
// folder that holds the desktop-profile marker. DAGU_BIN must be built with
// the dagu_desktop_test tag, as `make conformance` and CI build it: that
// binary takes its Desktop folder from DAGU_TEST_DESKTOP_FOLDER, so the tests
// never touch the Desktop folder of the user who runs them.
package spec110_desktop_mode

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/stretchr/testify/require"
)

const (
	markerName           = "desktop-profile"
	settingsFileName     = "settings.json"
	desktopFolderEnv     = "DAGU_TEST_DESKTOP_FOLDER"
	ignoredVariableLine  = " is ignored: this dagu uses the Dagu Desktop profile. Pass --dagu-home or --config to use another profile."
	cannotReadSettingsAt = "Cannot read Dagu Desktop settings "
)

// dataHomeSettings are the paths.* settings whose default derives from the
// data home.
var dataHomeSettings = []string{
	"paths.data_dir",
	"paths.log_dir",
	"paths.artifact_dir",
	"paths.dag_state_dir",
	"paths.admin_logs_dir",
	"paths.event_store_dir",
}

// desktopInstall is a desktop binary with a Desktop folder of its own.
type desktopInstall struct {
	// binary is the desktop binary.
	binary string
	// dagu runs the binary.
	dagu *harness.Runner
	// folder is the Desktop folder.
	folder string
	// env points the binary at folder.
	env []string
}

// profile is the profile member of the settings file.
type profile struct {
	ConfigFile string            `json:"configFile,omitempty"`
	Paths      map[string]string `json:"paths,omitempty"`
}

// shared is the desktop binary the tests of the package share, made once.
var shared struct {
	once sync.Once
	// binary is the copy of DAGU_BIN next to the marker.
	binary string
	// failure says why the binary cannot be used, or is empty.
	failure string
}

// installDir is the folder of the shared desktop binary. TestMain creates
// it and removes it after the tests.
var installDir string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "spec110-")
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	installDir = dir
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// copyBinary places the Dagu binary in dir, a temporary folder of t, and
// returns its path. Windows can hold the binary for a moment after its
// process exits, and t.TempDir fails the test when it cannot remove it, so
// the binary is removed first, with retries.
func copyBinary(t *testing.T, dir string) string {
	t.Helper()
	binary := harness.CopyBinary(t, dir)
	t.Cleanup(func() { _ = fileutil.Remove(binary) })
	return binary
}

// newDesktopInstall returns an install of the shared desktop binary with a
// new Desktop folder.
func newDesktopInstall(t *testing.T) *desktopInstall {
	t.Helper()
	shared.once.Do(func() {
		// A binary without the hook would read the Desktop folder of the
		// user, so it never runs next to the marker.
		if err := harness.RequireTestHooks(harness.Binary(t)); err != nil {
			shared.failure = err.Error()
			return
		}
		// CopyBinary ends this test on failure; the others then stop here.
		shared.failure = "making the desktop binary failed"
		binary := harness.CopyBinary(t, installDir)
		if err := os.WriteFile(filepath.Join(installDir, markerName), nil, 0o600); err != nil {
			shared.failure = "making the desktop binary: " + err.Error()
			return
		}
		shared.binary, shared.failure = binary, ""
	})
	if shared.failure != "" {
		t.Fatal(shared.failure)
	}
	return newInstall(t, shared.binary)
}

// newInstall returns an install that runs binary with a new Desktop folder,
// private to the user as Dagu Desktop creates it, with a path short enough
// for the local socket. A temporary folder itself may let other accounts
// write it, as on the Windows runners of GitHub.
func newInstall(t *testing.T, binary string) *desktopInstall {
	t.Helper()
	folder := filepath.Join(shortTempDir(t), "Dagu Desktop")
	require.NoError(t, fileutil.MkdirPrivate(folder))
	return &desktopInstall{
		binary: binary,
		dagu:   harness.NewRunner(t).WithBinary(binary),
		folder: folder,
		env:    []string{desktopFolderEnv + "=" + folder},
	}
}

// writeProfile writes a settings file that records p.
// The settings that p leaves out among those that default from the data home
// go under the Desktop folder, as Dagu Desktop records every setting. On
// Windows that default is the user's Local AppData, which tests must not
// write.
func (d *desktopInstall) writeProfile(t *testing.T, p profile) {
	t.Helper()
	d.writeProfileWithKeys(t, p, nil)
}

// writeProfileWithKeys writes a settings file that records p, and storeKeys
// as the fingerprints of the store keys by data folder.
func (d *desktopInstall) writeProfileWithKeys(t *testing.T, p profile, storeKeys map[string]string) {
	t.Helper()
	paths := maps.Clone(p.Paths)
	if paths == nil {
		paths = make(map[string]string)
	}
	for _, setting := range dataHomeSettings {
		if _, ok := paths[setting]; !ok {
			paths[setting] = filepath.Join(d.folder, "store", strings.TrimPrefix(setting, "paths."))
		}
	}
	p.Paths = paths
	settings := map[string]any{"profile": p}
	if storeKeys != nil {
		settings["storeKeys"] = storeKeys
	}
	data, err := json.Marshal(settings)
	require.NoError(t, err)
	d.writeSettings(t, string(data))
}

func (d *desktopInstall) writeSettings(t *testing.T, content string) {
	t.Helper()
	writeFile(t, d.settingsFile(), content)
}

func (d *desktopInstall) settingsFile() string {
	return filepath.Join(d.folder, settingsFileName)
}

func (d *desktopInstall) run(t *testing.T, env []string, args ...string) *harness.Result {
	t.Helper()
	return d.dagu.RunWithEnv(append(append([]string{}, env...), d.env...), args...)
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
}

// requireLine fails unless output holds a line that starts with label and
// ends with value.
func requireLine(t *testing.T, output, label, value string) {
	t.Helper()
	for line := range strings.Lines(output) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, label) && strings.HasSuffix(line, value) {
			return
		}
	}
	t.Fatalf("no %q line with %q; output:\n%s", label, value, output)
}
