// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec091_agent_node_test

import (
	"encoding/json"
	"net/http"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"text/template"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/agentcli"
)

// contractFixture is the DAG of a contract case: the step review runs the
// case on the provider, and the step after writes its exit code to
// code.txt.
var contractFixture = template.Must(template.ParseFiles("testdata/contract.yaml.tmpl"))

// contractCase is a case of the contract of a CLI that agent.run drives. The
// fake of the CLI plays the scenario contract-<name>.
type contractCase struct {
	name string
	// with are the keys of the step beyond provider, connection, model and
	// prompt, one per line.
	with []string
	// status is the answer of the model API of the project, or 0 when the
	// case sends it no request.
	status int
	// skip returns why the CLI cannot run the case, or "".
	skip func(cli *agentcli.CLI) string
	// setup, when set, adds to the project what the case needs.
	setup func(t *testing.T, p *project)
	// check checks the run of the case.
	check func(t *testing.T, p *project, cli *agentcli.CLI, output string)
}

// contractCases are the cases of the contract (Spec 091 §Agent providers).
var contractCases = []contractCase{
	{
		// The text result is the stdout of the step. A step with no
		// built-in tool runs the CLI in an empty folder of the attempt.
		name: "text",
		check: func(t *testing.T, p *project, _ *agentcli.CLI, _ string) {
			require.Equal(t, "0", p.file("workdir_entries.1.txt"))
			require.NoDirExists(t, p.file("workdir.1.txt"), "the folder ends with the attempt")
			p.dagu.ExpectTextFileContent("review.out", "contract answer\n")
			p.dagu.ExpectTextFileContent("code.txt", "0\n")
			require.Empty(t, toolCalls(t, p))
		},
	},
	{
		// The CLI gets the args of the step as written.
		name: "args",
		with: []string{"args: [--conformance-arg]"},
		check: func(t *testing.T, p *project, _ *agentcli.CLI, _ string) {
			require.Contains(t, p.argv(1), "--conformance-arg")
			p.dagu.ExpectTextFileContent("review.out", "contract answer\n")
		},
	},
	{
		// The CLI gets the stdin of the step after the prompt, a blank line
		// apart.
		name: "stdin",
		with: []string{"stdin: contract-stdin-text"},
		check: func(_ *testing.T, p *project, _ *agentcli.CLI, _ string) {
			p.dagu.ExpectTextFileContent("review.out", "contract answer\n")
		},
	},
	{
		// A DAG tool runs as a child run through the tool bridge, and
		// tool_calls records the call.
		name: "bridge",
		with: []string{"dags: [{ name: lookup }]"},
		skip: func(cli *agentcli.CLI) string {
			if cli.MCP == nil {
				return "the CLI takes no MCP server"
			}
			return ""
		},
		check: func(t *testing.T, p *project, _ *agentcli.CLI, _ string) {
			var bridge struct {
				Calls []struct {
					IsError bool   `json:"isError"`
					Text    string `json:"text"`
				} `json:"calls"`
			}
			require.NoError(t, json.Unmarshal([]byte(p.file("bridge.json")), &bridge))
			require.Len(t, bridge.Calls, 1)
			require.False(t, bridge.Calls[0].IsError, bridge.Calls[0].Text)
			require.JSONEq(t, `{"ANSWER":"ticket t-42"}`, bridge.Calls[0].Text)
			node := p.node("contract", "review")
			require.Len(t, node.SubRuns, 1)
			require.Equal(t, "lookup", node.SubRuns[0].DAGName)
			require.Equal(t, []string{"lookup"}, toolCalls(t, p))
		},
	},
	{
		// A tool of an MCP connection is reached through the MCP gateway, and
		// tool_calls records the call.
		name: "gateway",
		with: []string{"mcp_servers: [{ connection: docs, unattended: [search] }]"},
		skip: func(cli *agentcli.CLI) string {
			if cli.Agent.GatewayMissed == nil {
				return "the CLI has no MCP gateway"
			}
			return ""
		},
		setup: func(t *testing.T, p *project) {
			var deletes atomic.Int32
			addDocs(t, p, &deletes)
		},
		check: func(t *testing.T, p *project, _ *agentcli.CLI, _ string) {
			p.dagu.ExpectTextFileContent("code.txt", "0\n")
			require.Equal(t, []string{"docs__search"}, toolCalls(t, p))
		},
	},
	{
		// A 401 of the model API ends the attempt auth_required, which gives
		// the exit code 77.
		name:   "auth",
		status: http.StatusUnauthorized,
		check: func(t *testing.T, p *project, cli *agentcli.CLI, output string) {
			kind := "agent attempt ended auth_required"
			if cli.Model != nil {
				kind += " (key_rejected)"
			}
			require.Contains(t, output, kind)
			p.dagu.ExpectTextFileContent("code.txt", "77\n")
		},
	},
	{
		// max_tool_iterations ends an agent that runs past it with the kind
		// error and the reason max_tool_iterations. The step exit code is
		// that of the CLI, which differs from CLI to CLI.
		name:   "turns",
		with:   []string{"max_tool_iterations: 1"},
		status: http.StatusOK,
		skip: func(cli *agentcli.CLI) string {
			if cli.Agent.Turns == nil {
				return "the CLI has no turn limit"
			}
			return ""
		},
		check: func(t *testing.T, _ *project, _ *agentcli.CLI, output string) {
			require.Contains(t, output, "agent attempt ended error (max_tool_iterations)")
		},
	},
}

// Every CLI that agent.run drives keeps the same contract: each case of
// contractCases runs on the CLI's fake, testdata/<name>.go, on a model
// connection of the protocol that its adapter prefers. A case that needs a
// capability that the CLI lacks is skipped: the check of the DAG refuses
// such a step (Spec 091 §Agent providers).
func TestContract(t *testing.T) {
	t.Parallel()
	for _, cli := range drivenCLIs() {
		t.Run(cli.Name, func(t *testing.T) {
			t.Parallel()
			// A check of the host fails every step of the CLI on this host.
			checks := []func() error{cli.Agent.Preflight}
			if cli.Model != nil {
				checks = append(checks, cli.Model.HostCheck)
			}
			for _, check := range checks {
				if check != nil {
					if err := check(); err != nil {
						t.Skip(err)
					}
				}
			}
			for _, tc := range contractCases {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					if tc.skip != nil {
						if reason := tc.skip(cli); reason != "" {
							t.Skip(reason)
						}
					}
					p := newProjectWith(t, "127.0.0.1", tc.status, cli.Name)
					if tc.setup != nil {
						tc.setup(t, p)
					}
					writeContract(t, p, cli, tc)
					result := p.start("contract.yaml")
					tc.check(t, p, cli, result.Stdout()+result.Stderr())
				})
			}
		})
	}
}

// A harness entry with no protocol is a text agent: the stdout of its CLI is
// the text result of the step (Spec 091 §Text and ACP agents).
func TestTextAgent(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the entry runs cat")
	}
	p := newProject(t)
	p.start("text_agent.yaml").ExpectExitCode(0)
	p.dagu.ExpectTextFileContent("review.out", "Review the notes.\n")
}

// A text agent gets the text of prompt_files, then the stdin of the step
// after a blank line, and the args of the step with their references
// resolved, before the arguments that Dagu builds (Spec 091 §The action).
func TestTextAgentInputs(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the entry runs sh")
	}
	p := newProject(t)
	p.dagu.WriteFile("review_prompt.md", "Review the notes.")
	p.start("text_agent_inputs.yaml").ExpectExitCode(0)
	p.dagu.ExpectTextFileContent("review.out", "--literal\n--from-param\nReview the notes.\n\nthe diff\n")
}

// An attempt that fails with the kind error starts the next entry of
// fallback, and the step writes a line that names both providers (Spec 091
// §Fallback).
func TestFallback(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the entries run sh and cat")
	}
	p := newProject(t)
	p.start("fallback.yaml").ExpectExitCode(0)
	p.dagu.ExpectTextFileContent("review.out", "Review the notes.\n")
	p.dagu.ExpectFileContains("review.err", "agent: attempt 1/2 with broken failed; trying fallback 2/2 with reader\n")
}

// A provider with no schema input gets the schema at the end of its prompt.
// A reply that does not match it gets one correction, and a correction that
// does not match fails the step with no fallback attempt (Spec 091 §Typed
// result).
func TestTypedReply(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the entry runs sh")
	}
	p := newProject(t)
	p.start("typed_reply.yaml", "SCENARIO=correct").ExpectExitCode(0)
	p.dagu.ExpectTextFileContent("review.out", `{"verdict":"accept"}`+"\n")
	p.dagu.ExpectFileContains("review.err", "agent: the reply of typist does not match output_schema")

	p = newProject(t)
	result := p.start("typed_reply.yaml", "SCENARIO=prose")
	result.ExpectExitCode(1)
	require.Contains(t, result.Stdout()+result.Stderr(), "agent attempt ended error (invalid_json)")
	p.dagu.ExpectTextFileContent("review.out", "")
	require.NotContains(t, p.file("review.err"), "trying fallback")
}

// writeContract writes contract.yaml, the DAG of case tc on cli.
func writeContract(t *testing.T, p *project, cli *agentcli.CLI, tc contractCase) {
	t.Helper()
	data := struct {
		Provider, Connection, Case string
		With                       []string
	}{Provider: cli.Name, Case: tc.name, With: tc.with}
	if cli.Model != nil {
		data.Connection = modelConnections[cli.Model.Protocols[0]]
	}
	var out strings.Builder
	require.NoError(t, contractFixture.Execute(&out, data))
	p.dagu.WriteFile("contract.yaml", out.String())
}

// toolCalls returns the output tool_calls of the step review of contract.
func toolCalls(t *testing.T, p *project) []string {
	t.Helper()
	node := p.node("contract", "review")
	require.NotNil(t, node.StepOutputsValue)
	var outputs map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(*node.StepOutputsValue), &outputs))
	var calls []string
	require.NoError(t, json.Unmarshal(outputs["tool_calls"], &calls))
	return calls
}
