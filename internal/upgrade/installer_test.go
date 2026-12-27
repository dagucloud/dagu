// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build unix

package upgrade

import (
	"os/exec"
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
