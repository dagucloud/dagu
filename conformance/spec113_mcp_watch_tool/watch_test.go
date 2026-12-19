// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec113_mcp_watch_tool_test

import (
	"testing"

	"github.com/dagucloud/dagu/v2/conformance/mcptest"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func callWatch(t *testing.T, session *mcpsdk.ClientSession, arguments map[string]any) map[string]any {
	t.Helper()

	result, err := session.CallTool(mcptest.Context(t), &mcpsdk.CallToolParams{
		Name:      "dagu_watch",
		Arguments: arguments,
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	output := mcptest.StructuredMap(t, result)
	require.False(t, result.IsError, output)
	return output
}

func statusLabel(t *testing.T, output map[string]any) string {
	t.Helper()

	data, ok := output["data"].(map[string]any)
	require.True(t, ok, output)
	label, ok := data["statusLabel"].(string)
	require.True(t, ok, data)
	return label
}

// Each call with the version of the last result returns the next change of
// the run, until the run ends.
func TestWatchFollowsRunToEnd(t *testing.T) {
	t.Parallel()
	server := mcptest.NewServer(t)
	server.CreateDAG(t, "mcp_watch_follow", `steps:
  - name: first
    run: "sleep 1"
  - name: second
    run: "echo done"
`)
	dagRunID := server.StartDAG(t, "mcp_watch_follow")
	session := server.Connect(t, "")
	args := map[string]any{"target": "run", "name": "mcp_watch_follow", "dagRunId": dagRunID}

	output := callWatch(t, session, args)
	require.Equal(t, true, output["changed"])
	// A run of two steps passes through a few states; each call returns one
	// change, and the run must end well within this many.
	for range 20 {
		if statusLabel(t, output) == "succeeded" {
			return
		}
		args["since"] = output["version"]
		args["waitTimeoutSeconds"] = 20
		next := callWatch(t, session, args)
		require.Equal(t, true, next["changed"], "the run changed before it ended")
		require.NotEqual(t, output["version"], next["version"])
		output = next
	}
	require.Equal(t, "succeeded", statusLabel(t, output))
}

// With the version of the current result and no change, a call returns at
// the timeout without the data.
func TestWatchTimesOutWithoutChange(t *testing.T) {
	t.Parallel()
	server := mcptest.NewServer(t)
	dagRunID := server.CreateCompletedRun(t, "mcp_watch_timeout")
	session := server.Connect(t, "")
	args := map[string]any{"uri": "dagu://runs/mcp_watch_timeout/" + dagRunID}

	current := callWatch(t, session, args)
	require.Equal(t, "succeeded", statusLabel(t, current))

	args["since"] = current["version"]
	args["waitTimeoutSeconds"] = 1
	unchanged := callWatch(t, session, args)
	require.Equal(t, false, unchanged["changed"])
	require.Equal(t, current["version"], unchanged["version"])
	require.Equal(t, "dagu://runs/mcp_watch_timeout/"+dagRunID, unchanged["uri"])
	require.NotContains(t, unchanged, "data")
}

// A target without live updates, and the latest alias, are refused.
func TestWatchRefusesUnwatchableReads(t *testing.T) {
	t.Parallel()
	server := mcptest.NewServer(t)
	session := server.Connect(t, "")

	for _, tc := range []struct {
		args map[string]any
		code string
	}{
		{map[string]any{"target": "runs"}, "unsupported_read_target"},
		{map[string]any{"uri": "dagu://runs"}, "unsupported_resource"},
		{map[string]any{"target": "run", "name": "any", "dagRunId": "latest"}, "invalid_tool_input"},
	} {
		result, err := session.CallTool(mcptest.Context(t), &mcpsdk.CallToolParams{Name: "dagu_watch", Arguments: tc.args})
		require.NoError(t, err)
		require.True(t, result.IsError, tc.args)
		require.Equal(t, tc.code, mcptest.StructuredMap(t, result)["code"], tc.args)
	}
}
