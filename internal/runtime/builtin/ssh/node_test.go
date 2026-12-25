// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ssh

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/sshconn"
)

// Fields under a step's with replace the node's, except shell_args alone,
// which adds arguments to the node's shell.
func TestNodeConnectionWithOverrides(t *testing.T) {
	t.Parallel()

	node := &nodeConnection{cfg: sshconn.Config{
		User:        "deploy",
		Host:        "127.0.0.1",
		Port:        "2222",
		SSHAuth:     ir.SSHAuth{Password: "node-password"},
		Shell:       "bash",
		ShellArgs:   []string{"-e"},
		NodeHostKey: &sshconn.NodeHostKey{Node: "web01"},
	}}

	for _, tc := range []struct {
		name      string
		with      map[string]any
		user      string
		shell     string
		shellArgs []string
	}{
		{name: "NodeFields", with: map[string]any{"timeout": "5s"}, user: "deploy", shell: "bash", shellArgs: []string{"-e"}},
		{name: "User", with: map[string]any{"user": "root"}, user: "root", shell: "bash", shellArgs: []string{"-e"}},
		{name: "ShellArgs", with: map[string]any{"shell_args": []string{"-o", "pipefail"}}, user: "deploy", shell: "bash", shellArgs: []string{"-e", "-o", "pipefail"}},
		{name: "Shell", with: map[string]any{"shell": "zsh -u"}, user: "deploy", shell: "zsh -u"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cfg, err := node.configWith(tc.with, "")
			require.NoError(t, err)
			require.Equal(t, tc.user, cfg.User)
			require.Equal(t, "127.0.0.1", cfg.Host)
			require.Equal(t, "2222", cfg.Port)
			require.Equal(t, tc.shell, cfg.Shell)
			require.Equal(t, tc.shellArgs, cfg.ShellArgs)
		})
	}
	require.Equal(t, []string{"-e"}, node.cfg.ShellArgs, "the node's own arguments are unchanged")

	_, err := node.configWith(map[string]any{"known_host_file": "/tmp/known_hosts"}, "")
	require.ErrorContains(t, err, "with.known_host_file does not apply to a node")
}

// A relative key under a step's with names a file under the step working
// directory. An empty with.key keeps the node's key as the inventory sets it,
// while a key set to an unset variable still replaces it.
func TestNodeConnectionRelativeKey(t *testing.T) {
	t.Parallel()

	workDir := t.TempDir()
	node := &nodeConnection{cfg: sshconn.Config{
		Host:    "127.0.0.1",
		SSHAuth: ir.SSHAuth{Key: filepath.Join("keys", "node_key")},
	}}

	for _, tc := range []struct {
		name string
		key  string
		want string
	}{
		{name: "StepKey", key: filepath.Join("keys", "step_key"), want: filepath.Join(workDir, "keys", "step_key")},
		{name: "NodeKey", key: "", want: filepath.Join("keys", "node_key")},
		{name: "UnsetVariable", key: "${DAGU_TEST_UNSET_SSH_PATH}", want: "${DAGU_TEST_UNSET_SSH_PATH}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cfg, err := node.configWith(map[string]any{"key": tc.key}, workDir)
			require.NoError(t, err)
			require.Equal(t, tc.want, cfg.Key)
		})
	}
}
