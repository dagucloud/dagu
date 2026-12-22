// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
)

func TestFindServiceUser(t *testing.T) {
	type process struct {
		uid  int
		args []string
	}
	entrypoint := process{0, []string{"sudo", "-E", "--", "dagu", "start-all"}}
	for _, tc := range []struct {
		name      string
		processes []process
		want      int // 0 when no service user is found
	}{
		{"start-all", []process{entrypoint, {1000, []string{"dagu", "start-all"}}}, 1000},
		{"flags and path", []process{{1000, []string{"/usr/local/bin/dagu", "--context", "local", "worker", "--config", "/c.yaml"}}}, 1000},
		{"same user", []process{{1000, []string{"dagu", "server"}}, {1000, []string{"dagu", "scheduler"}}}, 1000},
		{"root service", []process{{0, []string{"dagu", "start-all"}}}, 0},
		{"one root service", []process{{1000, []string{"dagu", "server"}}, {0, []string{"dagu", "scheduler"}}}, 0},
		{"different users", []process{{1000, []string{"dagu", "server"}}, {1001, []string{"dagu", "scheduler"}}}, 0},
		{"one-off command", []process{{1000, []string{"dagu", "start", "server"}}}, 0},
		{"worker check", []process{{1000, []string{"dagu", "worker"}}, {0, []string{"dagu", "worker", "--check"}}}, 1000},
		{"other program", []process{{1000, []string{"nginx", "server"}}}, 0},
		{"no process", nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := &cobra.Command{Use: "dagu"}
			root.PersistentFlags().String("context", "", "")
			root.AddCommand(Start(), Server(), Scheduler(), StartAll(), CmdWorker())

			procDir := t.TempDir()
			for i, p := range tc.processes {
				dir := filepath.Join(procDir, strconv.Itoa(i+1))
				require.NoError(t, os.Mkdir(dir, 0o750))
				require.NoError(t, os.WriteFile(filepath.Join(dir, "cmdline"), []byte(strings.Join(p.args, "\x00")+"\x00"), 0o600))
				status := fmt.Sprintf("Name:\tdagu\nUid:\t%[1]d\t%[1]d\t%[1]d\t%[1]d\nGid:\t50\t50\t50\t50\nGroups:\t50 998 \nCapEff:\t00000000a80425fb\n", p.uid)
				require.NoError(t, os.WriteFile(filepath.Join(dir, "status"), []byte(status), 0o600))
			}

			got, ok := findServiceUser(procDir, root)
			require.Equal(t, tc.want != 0, ok)
			if !ok {
				return
			}
			require.Equal(t, tc.want, got.uid)
			require.Equal(t, 50, got.gid)
			require.Equal(t, []int{50, 998}, got.groups)
			require.True(t, got.canSwitchUser())
		})
	}
}

func TestCanCreateIn(t *testing.T) {
	dir := t.TempDir()
	owner, group := os.Getuid(), os.Getgid()
	other := processIdentity{uid: owner + 1, gid: group + 1}
	member := processIdentity{uid: owner + 1, gid: group + 1, groups: []int{group}}
	for _, tc := range []struct {
		name     string
		identity processIdentity
		mode     os.FileMode
		want     bool
	}{
		{"owner", processIdentity{uid: owner}, 0o750, true},
		{"group", member, 0o770, true},
		{"group without write", member, 0o750, false},
		{"other user", other, 0o770, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.NoError(t, os.Chmod(dir, tc.mode)) //nolint:gosec // the mode is what the test varies.
			require.Equal(t, tc.want, tc.identity.canCreateIn(dir))
			// A missing directory takes the answer of its parent.
			require.Equal(t, tc.want, tc.identity.canCreateIn(filepath.Join(dir, "a", "b")))
		})
	}
}
