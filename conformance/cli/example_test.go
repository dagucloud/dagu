// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cli_test

import (
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/stretchr/testify/require"
)

func TestExampleListsAvailableExamples(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	result := dagu.Run("example")
	result.ExpectExitCode(0)
	require.Contains(t, result.Stdout(), "parallel-steps")
}

func TestExampleShowsOneByID(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	result := dagu.Run("example", "1")
	result.ExpectExitCode(0)
	require.Contains(t, result.Stdout(), "Parallel Steps")
	require.Contains(t, result.Stdout(), "steps:")
}

// An example's name selects it as its number does, and stays the same as
// examples are added.
func TestExampleShowsOneByName(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	list := dagu.Run("example")
	list.ExpectExitCode(0)
	require.Contains(t, list.Stdout(), "dagu example <number|name>")

	result := dagu.Run("example", "parallel-steps")
	result.ExpectExitCode(0)
	require.Contains(t, result.Stdout(), "Parallel Steps")
	require.Contains(t, result.Stdout(), "steps:")
}

// connectionsOn is the environment that turns experimental_connections on.
var connectionsOn = []string{"DAGU_EXPERIMENTAL_CONNECTIONS=true"}

// While experimental_connections is on, the connection starter DAGs end
// the list and name the --connection.
func TestExampleStarterNamesConnection(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	list := dagu.RunWithEnv(connectionsOn, "example")
	list.ExpectExitCode(0)
	var id string
	for line := range strings.Lines(list.Stdout()) {
		if fields := strings.Fields(line); len(fields) > 1 && fields[1] == "connection-mcp-call" {
			id = fields[0]
		}
	}
	require.NotEmpty(t, id, "the list names connection-mcp-call")

	result := dagu.RunWithEnv(connectionsOn, "example", id, "--connection", "ops-api")
	result.ExpectExitCode(0)
	require.Contains(t, result.Stdout(), `connection: "ops-api"`)
	byName := dagu.RunWithEnv(connectionsOn, "example", "connection-mcp-call", "--connection", "tracker")
	byName.ExpectExitCode(0)
	require.Contains(t, byName.Stdout(), `connection: "tracker"`)

	dagu.RunWithEnv(connectionsOn, "example", id, "--connection", "Ops API").ExpectNonZeroExitCode()
	dagu.RunWithEnv(connectionsOn, "example", "1", "--connection", "ops-api").ExpectNonZeroExitCode()
}

// connectionsOff is the environment that turns experimental_connections off.
var connectionsOff = []string{"DAGU_EXPERIMENTAL_CONNECTIONS=false"}

// While it is off, the list has no starter DAG and the flag is unknown.
func TestExampleStarterHiddenWhileOff(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	list := dagu.RunWithEnv(connectionsOff, "example")
	list.ExpectExitCode(0)
	require.NotContains(t, list.Stdout(), "connection-mcp-call")
	dagu.RunWithEnv(connectionsOff, "example", "connection-mcp-call").ExpectNonZeroExitCode()
	dagu.RunWithEnv(connectionsOff, "example", "1", "--connection", "ops-api").ExpectNonZeroExitCode()
}

func TestExampleRejectsUnknownID(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	result := dagu.Run("example", "99999")
	result.ExpectNonZeroExitCode()
}
