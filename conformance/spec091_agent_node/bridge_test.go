// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec091_agent_node_test

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// bridgeURL matches the address of the tool bridge.
var bridgeURL = regexp.MustCompile(`^http://127\.0\.0\.1:[0-9]+/mcp$`)

// bridgeSecret matches a secret of the tool bridge: 32 random bytes.
var bridgeSecret = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

// claudeBridge checks how attempt 1 of claude got the tool bridge, and
// returns its secret. The CLI allows each tool as mcp__dagu__<name> after
// the built-in tools, and its MCP config has the one server dagu with a
// bearer secret. It removes the copy of the MCP config that the fake keeps.
func claudeBridge(t *testing.T, p *project) string {
	t.Helper()
	require.Equal(t, []string{"--tools", "Read", "--allowedTools", "Read", "mcp__dagu__lookup", "mcp__dagu__broken"}, toolFlags(t, p.argv(1)))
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
	require.Regexp(t, bridgeURL, server.URL)
	secret, ok := strings.CutPrefix(server.Headers["Authorization"], "Bearer ")
	require.True(t, ok)
	require.NoError(t, fileutil.Remove(p.dagu.ProjectPath("mcp.1.json")))
	return secret
}

// codexBridgeSetting matches the setting of the tool bridge in the arguments
// of codex, and gives its URL and the time limit of a call in seconds.
var codexBridgeSetting = regexp.MustCompile(`^mcp_servers\.dagu=\{url="([^"]+)",bearer_token_env_var="TOOL_BRIDGE_AUTH",required=true,default_tools_approval_mode="approve",tool_timeout_sec=([0-9]+)\}$`)

// codexBridge checks how attempt 1 of codex got the tool bridge, and returns
// its secret, which the fake keeps in bridge_secret.txt when it called the
// bridge. The arguments have the server dagu after the settings of every
// attempt, and its secret is in the variable that the setting names.
func codexBridge(t *testing.T, p *project) string {
	t.Helper()
	argv := p.argv(1)
	at := slices.IndexFunc(argv, codexBridgeSetting.MatchString)
	require.Positive(t, at, "the server of the bridge in %q", argv)
	match := codexBridgeSetting.FindStringSubmatch(argv[at])
	require.Regexp(t, bridgeURL, match[1])
	require.Equal(t, "31536000", match[2], "a step with no timeout gives a call the ceiling of one year")
	require.Equal(t, codexArgs(t, argv, "gpt-5", false, "--config", argv[at]), argv)
	require.Contains(t, strings.Split(p.file("env.1.txt"), "\n"), "TOOL_BRIDGE_AUTH")
	data, err := fileutil.ReadFile(p.dagu.ProjectPath("bridge_secret.txt"))
	if err != nil {
		return ""
	}
	require.NoError(t, fileutil.Remove(p.dagu.ProjectPath("bridge_secret.txt")))
	return string(data)
}

// The DAG tools of a step reach the CLI of each provider through the tool
// bridge on the loopback address, with a bearer secret of 32 random bytes.
// tools/list gives the catalog without the fixed inputs. A call runs the
// tool DAG as a child run and returns its outputs; a failed child run, an
// unknown tool and a call over max_tool_calls give an error result, and the
// step goes on. tool_calls lists the calls. The record of the step holds the
// catalog and the child runs, and the secret is masked in the stream file
// and the stderr of the step and is in no file of the run (Spec 091 §Tool
// bridge).
func TestBridge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		fixture, dag string
		codex        bool
		// secret checks how the CLI got the bridge, and returns its secret.
		secret func(t *testing.T, p *project) string
	}{
		{"bridge.yaml", "bridge", false, claudeBridge},
		{"codex_bridge.yaml", "codex_bridge", true, codexBridge},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			t.Parallel()
			if tc.codex {
				skipCodexLaunch(t)
			}
			p := newProject(t)
			result := p.start(tc.fixture)
			result.ExpectExitCode(0)
			secret := tc.secret(t, p)
			require.Regexp(t, bridgeSecret, secret)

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

			node := p.node(tc.dag, "review")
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
			p.expectNotInFiles(secret)
		})
	}
}

// A CLI that did not reach the tool bridge fails the attempt with the kind
// error and the reason bridge_unavailable: claude reports the server dagu as
// not connected in its event system/init, and is stopped there, and codex
// fails its start, which writes no event, with no request to the bridge.
// The config of the bridge ends with the attempt. The listener is not probed
// here: once dagu exits, the OS can give its port to another test, so the
// unit tests check it while the process runs (Spec 091 §Tool bridge).
func TestBridgeUnavailable(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		fixture string
		codex   bool
		// config checks how the CLI got the bridge.
		config func(t *testing.T, p *project)
	}{
		{"bridge_unreached.yaml", false, func(t *testing.T, p *project) {
			// A step with DAG tools and no built-in tool allows only the tools
			// of the bridge.
			argv := p.argv(1)
			require.Equal(t, []string{"--tools", "", "--allowedTools", "mcp__dagu__lookup"}, toolFlags(t, argv))
			require.NoFileExists(t, flagValue(t, argv, "--mcp-config"), "the MCP config ends with the attempt")
		}},
		{"codex_bridge_unreached.yaml", true, func(t *testing.T, p *project) {
			require.Empty(t, codexBridge(t, p), "the CLI did not call the bridge")
		}},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			t.Parallel()
			if tc.codex {
				skipCodexLaunch(t)
			}
			p := newProject(t)
			result := p.start(tc.fixture)
			result.ExpectExitCode(1)
			require.Contains(t, result.Stdout()+result.Stderr(), "agent attempt ended error (bridge_unavailable)")
			p.dagu.ExpectTextFileContent("review.out", "")
			p.dagu.ExpectFileContains("review.err", "agent: attempt ended error\n")
			tc.config(t, p)
		})
	}
}

// The timeout of a step stops a call of the tool bridge in flight. The time
// limit of a call in the CLI of codex is the timeout of the step, so the
// stop of the step, not the CLI, ends the call, and it ends the child run of
// the call (Spec 091 §Tool bridge of codex).
func TestCodexBridgeTimeout(t *testing.T) {
	t.Parallel()
	skipCodexLaunch(t)
	p := newProject(t)
	start := time.Now()
	result := p.start("codex_bridge_timeout.yaml")
	result.ExpectNonZeroExitCode()
	require.Contains(t, result.Stdout()+result.Stderr(), "step timed out")
	require.Less(t, time.Since(start), time.Minute, "the child run did not sleep to its end")
	argv := p.argv(1)
	at := slices.IndexFunc(argv, codexBridgeSetting.MatchString)
	require.Positive(t, at, "the server of the bridge in %q", argv)
	require.Equal(t, "15", codexBridgeSetting.FindStringSubmatch(argv[at])[2])
	child := p.node("slow", "nap")
	require.Equal(t, ir.NodeAborted, child.Status, "the stop of the step ended the child run")
}

// Each DAG of dags gets the checks of a tool DAG when the step starts, and
// a DAG that fails one fails the step before its CLI starts, with the path
// of its entry: an input that the entry leaves to the agent, a step that is
// not a command step of this host or has approval, type: agent, a file that
// holds another DAG, and a child run that would go to a worker. The step
// before it runs, so the run was admitted (Spec 091 §Status).
func TestBridgeToolDAGChecks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// tool is the file of the DAG tool that the step names.
		tool, want string
	}{
		{"input left to the agent", `
params: [TICKET]
steps:
  - run: echo ticket
`, `the entry does not fix the input "TICKET", which the agent would set`},
		{"not a command step", `
steps:
  - id: fetch
    action: http.request
    with:
      method: GET
      url: http://127.0.0.1:1/unused
`, `step "fetch" is not a command step that runs on this host`},
		{"approval", `
steps:
  - id: release
    run: echo release
    approval:
      prompt: Ship it?
`, `step "release" has approval`},
		{"type agent", `
type: agent
llm:
  provider: anthropic
  model: claude-opus-5
steps:
  - name: plan
    run: echo plan
tasks:
  - name: planned
    description: Finished when plan ran.
`, "a DAG of type agent can wait for a person after the call ends"},
		{"file with another DAG", `
steps:
  - run: echo tool
---
name: helper
steps:
  - run: echo helper
`, "its file holds more than one DAG"},
		{"child run on a worker", `
worker_selector:
  gpu: "true"
steps:
  - run: echo tool
`, "its child run would go to a worker"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := newProject(t)
			p.dagu.WriteFile("tool.yaml", tc.tool)
			p.start("tool_checks.yaml").ExpectNonZeroExitCode()
			require.Equal(t, ir.NodeSucceeded, p.node("tool_checks", "prepare").Status)
			review := p.node("tool_checks", "review")
			require.Equal(t, ir.NodeFailed, review.Status)
			require.Contains(t, review.Error, `agent.run: with.dags[0]: tool DAG "tool": `+tc.want)
			require.Zero(t, p.attempts(), "the CLI did not start")
		})
	}
}

// bridgeArgumentsDAG is an agent.run step whose fake CLI calls the DAG tool
// lookup with an argument and then without. Each run of lookup appends a line
// to the file %s.
const bridgeArgumentsDAG = `working_dir: .
labels: [workspace=ops]
steps:
  - id: review
    action: agent.run
    with:
      provider: claude
      connection: anthropic-main
      model: claude-sonnet-4-6
      prompt: arguments
      dags:
        - name: lookup
          params:
            TICKET: t-42
---
name: lookup
params: [TICKET]
steps:
  - run: echo ran >> '%s'
  - run: echo "ticket $TICKET"
    output: ANSWER
`

// A call of a DAG tool with arguments gets an error result and runs no child
// run, and the step goes on: a call without arguments runs the tool DAG
// (Spec 091 §Status).
func TestBridgeCallWithArguments(t *testing.T) {
	t.Parallel()
	p := newProject(t)
	runs := filepath.ToSlash(p.dagu.ProjectPath("lookup.runs"))
	p.dagu.WriteFile("bridge_arguments.yaml", fmt.Sprintf(bridgeArgumentsDAG, runs))
	p.start("bridge_arguments.yaml").ExpectExitCode(0)

	var bridge struct {
		Calls []struct {
			IsError bool   `json:"isError"`
			Text    string `json:"text"`
		} `json:"calls"`
	}
	require.NoError(t, json.Unmarshal([]byte(p.file("bridge.json")), &bridge))
	require.Len(t, bridge.Calls, 2)
	require.True(t, bridge.Calls[0].IsError)
	require.True(t, strings.HasPrefix(bridge.Calls[0].Text, "tool call refused: a tool of agent.run takes no arguments"), bridge.Calls[0].Text)
	require.False(t, bridge.Calls[1].IsError, bridge.Calls[1].Text)
	require.JSONEq(t, `{"ANSWER":"ticket t-42"}`, bridge.Calls[1].Text)
	p.dagu.ExpectTextFileContent("lookup.runs", "ran\n")

	children := p.node("bridge_arguments", "review").SubRuns
	require.Len(t, children, 1, "only the call without arguments ran a child run")
	require.Equal(t, "lookup", children[0].DAGName)
}
