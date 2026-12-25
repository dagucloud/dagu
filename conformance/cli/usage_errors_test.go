// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cli_test

import (
	"testing"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/stretchr/testify/assert"
)

// TestMistypedCommandLine proves that common mistakes on the command line fail
// on stderr alone, with an error that leads to the right command.
func TestMistypedCommandLine(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	env := sharedEnv(t)
	dagu.WriteFile("backup.yaml", "steps:\n  - run: echo ok\n")

	for _, tc := range []struct {
		args []string
		exit int
		want string
	}{
		{[]string{"run"}, 1, "Did you mean this?\n\tstart\n\n"},
		{[]string{"list"}, 1, "Did you mean this?\n\tls\n\n"},
		{[]string{"logs"}, 1, "Did you mean this?\n\tstatus\n\n"},
		{[]string{"start"}, 1, "requires at least 1 arg(s), only received 0\nUsage: dagu start [flags] <DAG definition>"},
		{[]string{"connection", "remove"}, 1, "accepts 1 arg(s), received 0\nUsage: dagu connection remove <name> [flags]"},
		{[]string{"validate"}, 2, "requires at least 1 arg(s), only received 0\nUsage: dagu validate [flags] <DAG file"},
		{[]string{"start", "bakcup"}, 1, "Error: no workflow named bakcup exists in "},
		{[]string{"start", "bakcup"}, 1, `. Did you mean "backup"? Run "dagu ls" to list workflows`},
		{[]string{"stop", "bakcup"}, 1, `. Did you mean "backup"? Run "dagu ls" to list workflows`},
		{[]string{"validate", "bakcup"}, 1, "ERROR  bakcup: no workflow named bakcup exists in "},
		{[]string{"status", "bakcup"}, 1, "Error: no workflow named bakcup exists in "},
		{[]string{"status", "backup"}, 1, "Error: workflow backup has not run yet\n"},
	} {
		result := dagu.RunWithEnv(env, tc.args...)
		result.ExpectExitCode(tc.exit)
		result.ExpectStderrContains(tc.want)
		assert.Empty(t, result.Stdout(), tc.args)
	}
}
