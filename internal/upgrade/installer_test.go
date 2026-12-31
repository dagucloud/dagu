// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build unix

package upgrade

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestInstallerLinger checks that the installer, asked to keep the user
// service running after logout, turns lingering on as the user or else with
// sudo, and warns when neither works, also on a host without sudo.
func TestInstallerLinger(t *testing.T) {
	for _, tc := range []struct {
		name, programs, want string
	}{
		{name: "UserMay", programs: `loginctl() { result=on; }`, want: "on"},
		{name: "UserMayNot", programs: `loginctl() { return 1; }`, want: "warned"},
		{name: "SudoMay", programs: `loginctl() { return 1; }; sudo() { result=on; }`, want: "on"},
		{name: "SudoMayNot", programs: `loginctl() { return 1; }; sudo() { return 1; }`, want: "warned"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// An empty PATH leaves only the programs of the case. It ends with
			// the subshell, since the script removes its files on exit.
			script := `source "$0" && SERVICE_SCOPE=user && result=silent
				is_promptable() { return 0; }
				prompt_yes_no() { return 0; }
				ui_warn() { result=warned; }
				` + tc.programs + `
				(PATH= && maybe_enable_linux_linger && echo "$result")`
			out, err := exec.Command("bash", "-c", script, "../../scripts/installer.sh").CombinedOutput()
			require.NoError(t, err, string(out))
			assert.Equal(t, tc.want, strings.TrimSpace(string(out)))
		})
	}
}

// TestInstallerMajorDowngrade checks that the installer replaces a Dagu of a
// newer major version than the latest release only when the release is named.
func TestInstallerMajorDowngrade(t *testing.T) {
	for _, tc := range []struct {
		name, installed, version string
		refused                  bool
	}{
		{name: "Latest", installed: "echo 3.0.0-beta.1", refused: true},
		{name: "NamedLatest", installed: "echo 3.0.0-beta.1", version: "latest", refused: true},
		{name: "Named", installed: "echo 3.0.0-beta.1", version: "2.32.1"},
		{name: "SameMajor", installed: "echo 2.33.0"},
		{name: "OlderMajor", installed: "echo 1.30.3"},
		{name: "SourceBuild", installed: "echo 0.0.0"},
		{name: "Broken", installed: "exit 1"},
		{name: "NotInstalled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "dagu")
			if tc.installed != "" {
				require.NoError(t, os.WriteFile(path, []byte("#!/bin/sh\n"+tc.installed+"\n"), 0o700)) //nolint:gosec // the stand-in has to run
			}
			script := `source "$0" && INSTALL_PATH="$TEST_PATH" VERSION="$TEST_VERSION"
				download_stdout() { echo '{"tag_name": "v2.32.1"}'; }
				resolve_version && refuse_major_downgrade && echo "installs $VERSION"`
			cmd := exec.Command("bash", "-c", script, "../../scripts/installer.sh")
			cmd.Env = append(os.Environ(), "TEST_PATH="+path, "TEST_VERSION="+tc.version)
			out, err := cmd.CombinedOutput()
			if tc.refused {
				require.Error(t, err)
				assert.Contains(t, string(out), "Dagu v3.0.0-beta.1 is installed")
				assert.Contains(t, string(out), "--version v2.32.1")
				return
			}
			require.NoError(t, err, string(out))
			assert.Equal(t, "installs v2.32.1", strings.TrimSpace(string(out)))
		})
	}
}
