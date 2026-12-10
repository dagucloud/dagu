// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec091_agent_node_test

import (
	"encoding/json"
	"regexp"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
)

// The DAG tools of a step reach claude through the tool bridge. The CLI
// allows each tool as mcp__dagu__<name> after the built-in tools, and its
// MCP config has the one server dagu on the loopback address with a bearer
// secret of 32 random bytes. tools/list gives the catalog without the fixed
// inputs. A call runs the tool DAG as a child run and returns its outputs; a
// failed child run, an unknown tool and a call over max_tool_calls give an
// error result, and the step goes on. tool_calls lists the calls. The record
// of the step holds the catalog and the child runs, and the secret is masked
// in the stream file and the stderr of the step and is in no file of the run
// (Spec 091 §Tool bridge).
func TestBridge(t *testing.T) {
	t.Parallel()
	p := newProject(t)
	result := p.start("bridge.yaml")
	result.ExpectExitCode(0)

	argv := p.argv(1)
	require.Equal(t, []string{"--tools", "Read", "--allowedTools", "Read", "mcp__dagu__lookup", "mcp__dagu__broken"}, toolFlags(t, argv))
	var config struct {
		MCPServers map[string]struct {
			Type    string            `json:"type"`
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	require.NoError(t, json.Unmarshal([]byte(p.file("mcp.1.json")), &config))
	require.Len(t, config.MCPServers, 1)
	server := config.MCPServers["dagu"]
	require.Equal(t, "http", server.Type)
	require.Regexp(t, regexp.MustCompile(`^http://127\.0\.0\.1:[0-9]+/mcp$`), server.URL)
	require.Regexp(t, regexp.MustCompile(`^Bearer [A-Za-z0-9_-]{43}$`), server.Headers["Authorization"])
	secret := server.Headers["Authorization"][len("Bearer "):]

	var bridge struct {
		Tools []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
			InputSchema struct {
				Properties map[string]any `json:"properties"`
			} `json:"inputSchema"`
		} `json:"tools"`
		Calls []struct {
			Name    string `json:"name"`
			IsError bool   `json:"isError"`
			Text    string `json:"text"`
		} `json:"calls"`
	}
	require.NoError(t, json.Unmarshal([]byte(p.file("bridge.json")), &bridge))
	require.Len(t, bridge.Tools, 2)
	catalog := map[string]string{}
	for _, tool := range bridge.Tools {
		catalog[tool.Name] = tool.Description
		require.Empty(t, tool.InputSchema.Properties, "the fixed input TICKET is not in the schema of %s", tool.Name)
	}
	require.Equal(t, map[string]string{"lookup": "Look up a ticket", "broken": "A tool whose child run fails"}, catalog)

	require.Len(t, bridge.Calls, 4)
	require.False(t, bridge.Calls[0].IsError, bridge.Calls[0].Text)
	require.JSONEq(t, `{"ANSWER":"ticket t-42"}`, bridge.Calls[0].Text)
	require.True(t, bridge.Calls[1].IsError, "a failed child run is an error result")
	require.True(t, bridge.Calls[2].IsError)
	require.Equal(t, `tool "nothing" not found`, bridge.Calls[2].Text)
	require.True(t, bridge.Calls[3].IsError)
	require.Equal(t, "tool call refused: the attempt reached the limit of 3 tool calls", bridge.Calls[3].Text)
	p.dagu.ExpectTextFileContent("check.out", `["lookup","broken","nothing","lookup"]`+"\n")

	node := p.node("bridge", "review")
	sources := map[string]string{}
	for _, tool := range node.ToolDefinitions {
		sources[tool.Name] = tool.Source
	}
	require.Equal(t, map[string]string{"lookup": "dag:lookup", "broken": "dag:broken"}, sources)
	var children []string
	for _, child := range node.SubRuns {
		children = append(children, child.DAGName)
	}
	require.Equal(t, []string{"lookup", "broken"}, children, "each call that ran is a child run")

	require.Contains(t, p.stream(node), "bridge secret *")
	p.dagu.ExpectFileContains("review.err", "bridge secret *")
	require.NotContains(t, result.Stdout()+result.Stderr(), secret)
	// The copy of the MCP config is a record of the fake claude.
	require.NoError(t, fileutil.Remove(p.dagu.ProjectPath("mcp.1.json")))
	p.expectNotInFiles(secret)
}

// A CLI that reports the server dagu as not connected in its event
// system/init is stopped there, and the attempt fails with the kind error
// and the reason bridge_unavailable. The MCP config ends with the attempt.
// The listener is not probed here: once dagu exits, the OS can give its port
// to another test, so TestAgentRunClaudeBridgeUnreached checks it while the
// process runs (Spec 091 §Tool bridge).
func TestBridgeUnavailable(t *testing.T) {
	t.Parallel()
	p := newProject(t)
	result := p.start("bridge_unreached.yaml")
	result.ExpectExitCode(1)
	require.Contains(t, result.Stdout()+result.Stderr(), "agent attempt ended error (bridge_unavailable)")
	p.dagu.ExpectTextFileContent("review.out", "")
	p.dagu.ExpectFileContains("review.err", "agent: attempt ended error\n")

	// A step with DAG tools and no built-in tool allows only the tools of
	// the bridge.
	argv := p.argv(1)
	require.Equal(t, []string{"--tools", "", "--allowedTools", "mcp__dagu__lookup"}, toolFlags(t, argv))
	require.NoFileExists(t, flagValue(t, argv, "--mcp-config"), "the MCP config ends with the attempt")
}
