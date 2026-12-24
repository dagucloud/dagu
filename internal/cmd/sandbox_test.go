// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestSandboxCommandOff checks that with experimental_sandbox off, dagu
// sandbox and its commands, their help included, print what an unknown
// command prints. It replaces how help ends the process, so it does not
// run in parallel.
func TestSandboxCommandOff(t *testing.T) {
	h := newNamespacesHome(t, false)
	exitCode := 0
	exitHiddenHelp = func(code int) { exitCode = code }
	t.Cleanup(func() { exitHiddenHelp = os.Exit })

	_, before, beforeErr := h.runDagu(t, []*cobra.Command{Version()}, "sandbox", "ls")
	require.Error(t, beforeErr)
	require.Contains(t, before, `unknown command "sandbox" for "dagu"`)
	for _, args := range [][]string{{"sandbox"}, {"sandbox", "check"}, {"sandbox", "ls", "--json"}, {"sandbox", "shell", "dev"}, {"sandbox", "stop", "dev"}, {"sandbox", "rm", "dev"}} {
		_, stderr, err := h.runDagu(t, []*cobra.Command{Version(), Sandbox()}, args...)
		require.EqualError(t, err, beforeErr.Error(), args)
		assert.Equal(t, before, stderr, args)
	}
	for _, args := range [][]string{{"sandbox", "--help"}, {"sandbox", "shell", "--help"}} {
		exitCode = 0
		stdout, stderr, _ := h.runDagu(t, []*cobra.Command{Version(), Sandbox()}, args...)
		assert.Equal(t, 1, exitCode, args)
		assert.Equal(t, before, stderr, args)
		assert.Empty(t, stdout, args)
	}
	root := &cobra.Command{Use: "dagu"}
	root.AddCommand(Version(), Sandbox())
	assert.NotContains(t, root.UsageString(), sandboxCommandName)
}

// TestSandboxCommands checks what the commands print for a host without
// sandboxes, and that they name the namespace while namespaces are on.
func TestSandboxCommands(t *testing.T) {
	t.Parallel()
	for _, namespaces := range []bool{false, true} {
		h := newNamespacesHome(t, namespaces)
		content, err := os.ReadFile(h.config)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(h.config, append(content, "experimental_sandbox: true\n"...), 0o600))
		commands := []*cobra.Command{Sandbox()}
		of := ""
		if namespaces {
			of = " of namespace default"
		}

		stdout, _, err := h.runDagu(t, commands, "sandbox", "ls")
		require.NoError(t, err)
		assert.Equal(t, "No sandboxes\n", stdout)
		stdout, _, err = h.runDagu(t, commands, "sandbox", "ls", "--json")
		require.NoError(t, err)
		assert.Equal(t, "[]\n", stdout)
		_, _, err = h.runDagu(t, commands, "sandbox", "stop", "dev")
		assert.EqualError(t, err, "stop sandbox dev"+of+": the sandbox does not exist")
		_, _, err = h.runDagu(t, commands, "sandbox", "rm", "dev")
		assert.EqualError(t, err, "delete sandbox dev"+of+": the sandbox does not exist")
		_, _, err = h.runDagu(t, commands, "sandbox", "rm", "Dev")
		assert.ErrorContains(t, err, `the sandbox name "Dev" must have 1 to 63 lowercase letters`)
		// runDagu adds the flags of the home after the arguments, which
		// follow -- here.
		_, _, err = h.runDagu(t, commands, "sandbox", "shell", "--dagu-home="+h.home, "--config="+h.config, "--", "ls")
		assert.ErrorContains(t, err, "requires the name of the sandbox before the command")
		assert.NoDirExists(t, filepath.Join(h.home, "data", "sandboxes", "named", "default", "dev"),
			"a command for a sandbox that does not exist makes no folder")
	}
}
