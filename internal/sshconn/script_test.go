// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sshconn

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// ShellCommand sends the shell as written, for the server's shell to read,
// and quotes each argument so that it reaches the shell whole.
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
			name:     "ShellAsWritten",
			shell:    `~/bin/bash --rcfile '/opt/my rc' --login`,
			args:     []string{"-o", "pipefail"},
			expected: `~/bin/bash --rcfile '/opt/my rc' --login -o pipefail`,
		},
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
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.expected, ShellCommand(tt.shell, tt.args))
		})
	}
}
