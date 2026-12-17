// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sshconn

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/cmdutil"
)

// ShellCommand hands the server a single command string, so it quotes each
// word to keep the arguments SplitCommand parsed.
func TestShellCommand(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		shell    string
		args     []string
		expected string
	}{
		{name: "ShellOnly", shell: "/bin/sh", expected: "/bin/sh"},
		{
			name:     "FlagsStayPlain",
			shell:    "/bin/bash",
			args:     []string{"-e", "-o", "pipefail"},
			expected: "/bin/bash -e -o pipefail",
		},
		{
			name:     "ArgWithSpace",
			shell:    "bash",
			args:     []string{"--rcfile", "/opt/my rc"},
			expected: "bash --rcfile '/opt/my rc'",
		},
		{
			name:     "ArgWithSingleQuote",
			shell:    "bash",
			args:     []string{"-c", "echo 'hi'"},
			expected: `bash -c 'echo '\''hi'\'''`,
		},
		{name: "EmptyArg", shell: "/bin/sh", args: []string{""}, expected: "/bin/sh ''"},
		{name: "ShellWithSpace", shell: "/opt/my shell", expected: "'/opt/my shell'"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.expected, ShellCommand(tt.shell, tt.args))
		})
	}
}

// A node whose shell and shell arguments contain spaces runs its script and
// receives each argument whole.
func TestConnectionKeepsShellArgumentBoundaries(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "my shell dir")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	argvFile := filepath.Join(dir, "argv")
	wrapper := filepath.Join(dir, "my shell")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + cmdutil.ShellQuote(argvFile) + "\nexec /bin/sh\n"
	require.NoError(t, os.WriteFile(wrapper, []byte(script), 0o755))
	rcFile := filepath.Join(dir, "my rc")

	target := startTestServer(t)
	cfg := nodeConfig(target.Port, trustedKeys{"web01": target.HostKey})
	cfg.Shell, cfg.ShellArgs = wrapper, []string{"--rcfile", rcFile}

	_, err := TestConnection(context.Background(), cfg)
	require.NoError(t, err)

	argv, err := os.ReadFile(argvFile)
	require.NoError(t, err)
	assert.Equal(t, "--rcfile\n"+rcFile+"\n", string(argv))
}
