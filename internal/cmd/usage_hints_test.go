// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd_test

import (
	"bytes"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmd"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// runWithHints runs a command line that fails before its command starts, and
// returns its stderr and its error.
func runWithHints(t *testing.T, args ...string) (string, error) {
	t.Helper()

	root := &cobra.Command{Use: "dagu"}
	root.AddCommand(
		cmd.Start(), cmd.Enqueue(), cmd.Dequeue(), cmd.Stop(), cmd.Restart(), cmd.Retry(), cmd.Dry(),
		cmd.Test(), cmd.Validate(), cmd.Status(), cmd.Ls(), cmd.Rm(), cmd.Ps(), cmd.Cleanup(),
		cmd.Example(), cmd.Chat(), cmd.Schema(),
	)
	cmd.AddUsageHints(root)
	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetArgs(args)
	err := root.Execute()
	require.Error(t, err, args)
	assert.Empty(t, stdout.String(), args)
	return stderr.String(), err
}

// A command that does not exist suggests the command that does its job, or the
// one a typo away, and never an unrelated one, above all none that deletes or
// stops something.
func TestUnknownCommandSuggestions(t *testing.T) {
	t.Parallel()

	for word, want := range map[string]string{
		"run":    "start",
		"list":   "ls",
		"log":    "status",
		"logs":   "status",
		"init":   "example",
		"new":    "example",
		"queue":  "enqueue",
		"stauts": "status",
		"valid":  "validate",
		"show":   "",
		"setup":  "",
		"deploy": "",
	} {
		hint := ""
		if want != "" {
			hint = "\n\nDid you mean this?\n\t" + want + "\n"
		}
		_, err := runWithHints(t, word)
		assert.EqualError(t, err, `unknown command "`+word+`" for "dagu"`+hint, word)
	}
}

// An error about the arguments of a command ends with its usage line and no
// other usage text, for a subcommand too, and keeps the exit status the command
// chose.
func TestArgumentErrorUsageLine(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"start"}, "requires at least 1 arg(s), only received 0\nUsage: dagu start [flags] <DAG definition> [-- param1 param2 ...]"},
		{[]string{"retry"}, "accepts 1 arg(s), received 0\nUsage: dagu retry [flags] <DAG name or file>"},
		{[]string{"chat", "send"}, "accepts 2 arg(s), received 0\nUsage: dagu chat send [flags] <DAG name or file> <message>"},
		{[]string{"ps", "extra"}, "unknown command \"extra\" for \"dagu ps\"\nUsage: dagu ps [flags]"},
		{[]string{"validate"}, "requires at least 1 arg(s), only received 0\nUsage: dagu validate [flags] <DAG file, DAG name, or directory>..."},
		{[]string{"example", "a", "b"}, "accepts at most 1 arg(s), received 2\nUsage: dagu example [number|name] [flags]"},
		{[]string{"schema"}, "accepts between 1 and 2 arg(s), received 0\nUsage: dagu schema <dag|config|calendar|test> [path] [flags]"},
	} {
		stderr, err := runWithHints(t, tc.args...)
		require.EqualError(t, err, tc.want, tc.args)
		assert.Equal(t, "Error: "+tc.want+"\n", stderr, tc.args)
	}

	_, err := runWithHints(t, "validate")
	var exit interface{ ExitStatus() int }
	require.ErrorAs(t, err, &exit)
	assert.Equal(t, 2, exit.ExitStatus())
}
