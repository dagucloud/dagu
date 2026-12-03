// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd_test

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmd"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func runExampleCmd(args ...string) (string, error) {
	root := &cobra.Command{Use: "root"}
	root.AddCommand(cmd.Example())

	var buf bytes.Buffer
	root.SetOut(&buf)
	root.SetArgs(args)

	err := root.Execute()
	return buf.String(), err
}

func extractExampleYAML(out string) string {
	lines := strings.Split(out, "\n")
	start := 0
	for start < len(lines) {
		line := lines[start]
		if line == "" || strings.HasPrefix(line, "#") {
			start++
			continue
		}
		break
	}
	return strings.Join(lines[start:], "\n")
}

func TestExampleCommand(t *testing.T) {
	// The command reads the configuration for experimental_connections, so
	// every subtest reads an empty home and none of the developer's.
	t.Setenv("DAGU_HOME", t.TempDir())
	t.Setenv("DAGU_EXPERIMENTAL_CONNECTIONS", "false")

	t.Run("ListAll", func(t *testing.T) {
		out, err := runExampleCmd("example")
		require.NoError(t, err)
		assert.Contains(t, out, "parallel-steps")
		assert.Contains(t, out, "custom-action")
	})

	t.Run("ShowByID", func(t *testing.T) {
		out, err := runExampleCmd("example", "1")
		require.NoError(t, err)
		assert.Contains(t, out, "type: graph")
	})

	t.Run("ShowByName", func(t *testing.T) {
		out, err := runExampleCmd("example", "parallel-steps")
		require.NoError(t, err)
		assert.Contains(t, out, "# Example 1: Parallel Steps")
		assert.Contains(t, out, "type: graph")
	})

	t.Run("InvalidID", func(t *testing.T) {
		_, err := runExampleCmd("example", "99")
		require.Error(t, err)
		assert.Contains(t, err.Error(), fmt.Sprintf("between 1 and %d", cmd.ExampleCount()))
	})

	t.Run("AllExamplesLoadYAML", func(t *testing.T) {
		for i := 1; i <= cmd.ExampleCount(); i++ {
			out, err := runExampleCmd("example", fmt.Sprintf("%d", i))
			require.NoError(t, err, "example %d failed", i)
			_, err = spec.LoadYAML(context.Background(), []byte(extractExampleYAML(out)), spec.WithoutEval())
			require.NoError(t, err, "example %d failed to load", i)
		}
	})

	// While experimental_connections is on, the connection starter DAGs
	// follow the built-in examples and name the --connection.
	t.Run("StarterNamesConnection", func(t *testing.T) {
		t.Setenv("DAGU_EXPERIMENTAL_CONNECTIONS", "true")
		out, err := runExampleCmd("example")
		require.NoError(t, err)
		assert.Contains(t, out, "connection-mcp-call")

		starter := fmt.Sprintf("%d", cmd.ExampleCount()+1)
		out, err = runExampleCmd("example", starter)
		require.NoError(t, err)
		assert.Contains(t, out, `connection: "work"`)
		out, err = runExampleCmd("example", starter, "--connection", "ops-mail")
		require.NoError(t, err)
		assert.Contains(t, out, `connection: "ops-mail"`)

		out, err = runExampleCmd("example", "connection-mcp-call", "--connection", "tracker")
		require.NoError(t, err)
		assert.Contains(t, out, `connection: "tracker"`)

		_, err = runExampleCmd("example", starter, "--connection", "Ops Mail")
		require.Error(t, err)
		_, err = runExampleCmd("example", "1", "--connection", "ops-mail")
		require.ErrorContains(t, err, "connection-* examples")
		_, err = runExampleCmd("example", "--connection", "ops-mail")
		require.ErrorContains(t, err, "connection-* example")
	})

	// While it is off, neither the starter DAGs nor the flag exist.
	t.Run("StarterHiddenWhileOff", func(t *testing.T) {
		out, err := runExampleCmd("example")
		require.NoError(t, err)
		assert.NotContains(t, out, "connection-mcp-call")

		starter := fmt.Sprintf("%d", cmd.ExampleCount()+1)
		_, err = runExampleCmd("example", starter)
		require.Error(t, err)
		_, err = runExampleCmd("example", "connection-mcp-call")
		require.Error(t, err)
		_, err = runExampleCmd("example", "1", "--connection", "ops-mail")
		require.ErrorContains(t, err, "unknown flag: --connection")
	})

	// Shell completion offers the examples that the command lists, so the
	// starter DAGs complete only while connections are on.
	t.Run("Completion", func(t *testing.T) {
		out, err := runExampleCmd("__complete", "example", "")
		require.NoError(t, err)
		assert.Contains(t, out, "parallel-steps\n")
		assert.NotContains(t, out, "connection-mcp-call")

		t.Setenv("DAGU_EXPERIMENTAL_CONNECTIONS", "true")
		out, err = runExampleCmd("__complete", "example", "")
		require.NoError(t, err)
		assert.Contains(t, out, "parallel-steps\n")
		assert.Contains(t, out, "connection-mcp-call\n")
		assert.Contains(t, out, fmt.Sprintf("%d\n", cmd.ExampleCount()+1))
	})
}
