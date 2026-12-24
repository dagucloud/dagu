// Copyright (C) 2026 The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec_test

import (
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A DAG that chooses no shell takes the shell of the base config, not the
// default shell of the host. A DAG that chooses a shell does not get the
// arguments that the base config gives its own.
func TestBaseConfigShell(t *testing.T) {
	const hostShell = "/usr/local/bin/zsh"
	t.Setenv("SHELL", hostShell)
	t.Setenv("DAGU_DEFAULT_SHELL", "")

	for _, tc := range []struct {
		name, base, dag string
		shell           string
		args            []string
		defaulted       bool
	}{
		{name: "Inherited", base: "shell: bash", shell: "bash"},
		{name: "InheritedWithArgs", base: "shell: bash -eo pipefail", shell: "bash", args: []string{"-eo", "pipefail"}},
		{name: "InheritedArray", base: "shell: [bash, -e]", shell: "bash", args: []string{"-e"}},
		{name: "InheritedWithShellArgs", base: "shell: bash\nshell_args: [-e]", shell: "bash", args: []string{"-e"}},
		{name: "OwnArgsExtendInheritedShell", base: "shell: bash -e", dag: "shell_args: [-x]", shell: "bash", args: []string{"-e", "-x"}},
		{name: "OwnShell", base: "shell: bash -eo pipefail", dag: "shell: sh", shell: "sh"},
		{name: "OwnShellWithArgs", base: "shell: bash -eo pipefail", dag: "shell: sh -u", shell: "sh", args: []string{"-u"}},
		{name: "OwnShellEmpty", base: "shell: bash -e", dag: `shell: ""`, shell: hostShell, defaulted: true},
		{name: "BaseHasOnlyArgs", base: "shell_args: [-e]", shell: hostShell, args: []string{"-e"}, defaulted: true},
		{name: "OwnShellAndBaseHasOnlyArgs", base: "shell_args: [-e]", dag: "shell: bash", shell: "bash", args: []string{"-e"}},
		{name: "NoShell", base: "env: [{A: b}]", shell: hostShell, defaulted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dag, err := spec.LoadYAML(t.Context(), []byte(tc.dag+"\nsteps:\n  - run: echo ok\n"),
				spec.WithBaseConfigContent([]byte(tc.base+"\n")))
			require.NoError(t, err)
			assert.Equal(t, tc.shell, dag.Shell)
			assert.Equal(t, strings.Join(tc.args, " "), strings.Join(dag.ShellArgs, " "))
			assert.Equal(t, tc.defaulted, dag.ShellDefaulted)
		})
	}
}
