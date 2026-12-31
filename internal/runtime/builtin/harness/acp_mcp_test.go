// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/internal/connection"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	"github.com/dagucloud/dagu/v3/internal/runtime/executor"
)

// docsConnections serves the mcp connection of the steps with mcp_servers.
type docsConnections struct{ runtime.Connections }

func (docsConnections) Connection(_ context.Context, name string) (*connection.Connection, error) {
	if name == gatewayConnection {
		return &connection.Connection{Namespace: "ops", Name: name, Provider: connection.ProviderMCP}, nil
	}
	return nil, connection.ErrNotFound
}

// acpMCPRun is a step of the fake ACP agent in a run with an MCP gateway.
type acpMCPRun struct {
	exec    executor.Executor
	ctx     context.Context
	gateway *fakeMCPGateway
	stdout  bytes.Buffer
	stderr  bytes.Buffer
	mu      sync.Mutex
	masked  []string
}

// newACPMCPRun prepares step, whose provider is the fake ACP agent of mode,
// in a run whose MCP gateway offers the tool search, or that has none when
// withGateway is false.
func newACPMCPRun(t *testing.T, step ir.Step, dag *ir.DAG, withGateway bool, extra ...runtime.ContextOption) *acpMCPRun {
	t.Helper()
	run := &acpMCPRun{gateway: &fakeMCPGateway{tools: []string{"search"}}}
	opts := []runtime.ContextOption{runtime.WithConnections(docsConnections{})}
	if withGateway {
		opts = append(opts, runtime.WithMCPGateway(run.gateway))
	}
	opts = append(opts, extra...)
	dag.Name, dag.WorkingDir = "release", t.TempDir()
	ctx := runtime.NewContext(t.Context(), dag, "run-1", "", opts...)
	run.ctx = runtime.WithEnv(ctx, runtime.NewEnv(ctx, step))
	var err error
	run.exec, err = newHarness(run.ctx, step)
	require.NoError(t, err)
	run.exec.SetStdout(&run.stdout)
	run.exec.SetStderr(&run.stderr)
	run.exec.(executor.SecretMaskerAware).SetSecretMasker(func(values ...string) {
		run.mu.Lock()
		defer run.mu.Unlock()
		run.masked = append(run.masked, values...)
	})
	return run
}

// workDir is the folder of the agent, where the fake agent writes its files.
func (r *acpMCPRun) workDir() string {
	if agent, ok := r.exec.(*agentHarness); ok {
		return agent.workDir
	}
	return r.exec.(*harnessExecutor).workDir
}

func (r *acpMCPRun) file(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(r.workDir(), name))
	require.NoError(t, err)
	return string(data)
}

// acpMCPServers returns the servers that the agent got in the session request
// saved as file.
func (r *acpMCPRun) acpMCPServers(t *testing.T, file string) []struct {
	Type    string
	URL     string
	Headers []struct{ Name, Value string }
} {
	t.Helper()
	var request struct {
		McpServers []struct {
			Type    string
			URL     string
			Headers []struct{ Name, Value string }
		}
	}
	require.NoError(t, json.Unmarshal([]byte(r.file(t, file)), &request))
	return request.McpServers
}

func acpMCPHarnessStep(session string) (ir.Step, map[string]any) {
	config := map[string]any{"provider": "agent"}
	if session != "" {
		config["session"] = session
	}
	return ir.Step{
		Name:              "review",
		Commands:          []ir.CommandEntry{{Command: "hello"}},
		ExecutorConfig:    ir.ExecutorConfig{Config: config},
		HarnessMCPServers: []ir.MCPServer{{Connection: gatewayConnection, Unattended: []string{"search"}}},
	}, config
}

func acpMCPDAG(t *testing.T, mode string) *ir.DAG {
	t.Helper()
	binary, err := os.Executable()
	require.NoError(t, err)
	return &ir.DAG{Harnesses: ir.HarnessDefinitions{"agent": {Protocol: ir.HarnessProtocolACP, Binary: binary,
		PrefixArgs: []string{"-test.run=^TestACPAgent$", "--", "--acp-test-agent", mode}}}}
}

// A local ACP agent of harness.run gets the gateway of the attempt as an HTTP
// MCP server of session/new, with the secret of the attempt in a header that
// the step's logs mask. Its permission request for a tool of that server is
// accepted although acp_permission is deny. The gateway ends with the attempt.
func TestACPMCPGateway(t *testing.T) {
	t.Parallel()
	step, _ := acpMCPHarnessStep("")
	run := newACPMCPRun(t, step, acpMCPDAG(t, "mcp"), true)

	require.NoError(t, run.exec.Run(run.ctx), run.stderr.String())

	assert.Equal(t, "mcp-done", run.stdout.String())
	servers := run.acpMCPServers(t, "mcp-new.json")
	require.Len(t, servers, 1)
	assert.Equal(t, "http", servers[0].Type)
	require.Len(t, servers[0].Headers, 1)
	assert.Equal(t, "Authorization", servers[0].Headers[0].Name)
	secret, ok := strings.CutPrefix(servers[0].Headers[0].Value, "Bearer ")
	require.True(t, ok)
	assert.Contains(t, run.file(t, "mcp-status"), "200", "the agent reached the gateway")
	run.mu.Lock()
	assert.Contains(t, run.masked, secret, "the step's logs mask the secret")
	run.mu.Unlock()
	assert.Equal(t, 1, run.gateway.attemptsEnded())
	assert.Equal(t, -1, postGateway(t, servers[0].URL, secret), "the listener ends with the attempt")
}

// The same configuration works for agent.run.
func TestAgentRunACPMCPGateway(t *testing.T) {
	t.Parallel()
	step := agentRunStepOf("agent", ir.AgentRun{Prompt: "hello", MCPServers: []ir.MCPServer{{Connection: gatewayConnection, Unattended: []string{"search"}}}})
	run := newACPMCPRun(t, step, acpMCPDAG(t, "mcp"), true)

	require.NoError(t, run.exec.Run(run.ctx), run.stderr.String())

	assert.Equal(t, "mcp-done", strings.TrimSpace(run.stdout.String()))
	assert.Len(t, run.acpMCPServers(t, "mcp-new.json"), 1)
	assert.Equal(t, 1, run.gateway.attemptsEnded())
}

// An ACP agent of agent.run gets the args of its attempt after the prefix
// arguments of its entry, and the stdin of the step after the prompt, a
// blank line apart (Spec 091, "Arguments").
func TestAgentRunACPInputs(t *testing.T) {
	t.Parallel()
	step := agentRunStepOf("agent", ir.AgentRun{Prompt: "hello", Stdin: "the diff", Args: []string{"--verbose", "two words"}})
	run := newACPMCPRun(t, step, acpMCPDAG(t, "echo"), false)

	require.NoError(t, run.exec.Run(run.ctx), run.stderr.String())

	assert.Equal(t, "reply:hello\n\nthe diff\n", run.stdout.String())
	assert.Equal(t, "--verbose\ntwo words", run.file(t, "argv"))
}

// A reply of an ACP agent that does not match output_schema gets one
// correction, with the args of the attempt, in a new session that reaches
// no MCP server, and the step publishes its typed result. session_id stays
// the session of the task (Spec 091, "Typed result").
func TestAgentRunACPTypedReply(t *testing.T) {
	t.Parallel()
	step := agentRunStepOf("agent", ir.AgentRun{Prompt: "hello", Session: "prev", Args: []string{"--verbose"},
		MCPServers: []ir.MCPServer{{Connection: gatewayConnection, Unattended: []string{"search"}}}})
	step.OutputSchema = map[string]any{
		"type": "object", "additionalProperties": false, "required": []any{"verdict"},
		"properties": map[string]any{"verdict": map[string]any{"type": "string"}},
	}
	step.Outputs = []ir.StepOutputDeclaration{{Name: acpSessionOutput}}
	outputFile := filepath.Join(t.TempDir(), "output")
	require.NoError(t, os.WriteFile(outputFile, nil, 0o600))
	run := newACPMCPRun(t, step, acpMCPDAG(t, "mcp-typed"), true)

	require.NoError(t, run.exec.Run(withOutputFile(run.ctx, outputFile)), run.stderr.String())

	assert.Equal(t, `{"verdict":"accept"}`+"\n", run.stdout.String())
	assert.Contains(t, run.stderr.String(), "agent: the reply of agent does not match output_schema")
	assert.Equal(t, "prev", run.file(t, "loaded"), "the task ran in the session of the step")
	assert.Len(t, run.acpMCPServers(t, "mcp-load.json"), 1)
	assert.Empty(t, run.acpMCPServers(t, "mcp-new.json"), "the correction ran in a new session with no MCP server")
	assert.Equal(t, 1, run.gateway.attemptsEnded(), "only the task had a gateway")
	assert.Equal(t, "--verbose", run.file(t, "argv"))
	published, err := os.ReadFile(outputFile)
	require.NoError(t, err)
	assert.Equal(t, acpSessionOutput+"=prev\n", string(published))
}

// An ACP agent that ends its turn without a request to the gateway did not
// do the task as configured, so the next entry of fallback runs (Spec 091,
// "Fallback").
func TestAgentRunACPGatewayFallback(t *testing.T) {
	t.Parallel()
	step := agentRunStepOf("agent", ir.AgentRun{Prompt: "hello",
		MCPServers: []ir.MCPServer{{Connection: gatewayConnection, Unattended: []string{"search"}}},
		Fallback:   []ir.AgentRunFallback{{Provider: "agent"}}})
	run := newACPMCPRun(t, step, acpMCPDAG(t, "mcp-ignore"), true)

	require.ErrorContains(t, run.exec.Run(run.ctx), "gateway_unavailable")

	assert.Contains(t, run.stderr.String(), "agent: attempt 1/2 with agent failed; trying fallback 2/2 with agent\n")
	assert.Equal(t, 2, run.gateway.attemptsEnded())
}

// A deadline that passes while session/close is pending keeps the result of
// the finished turn, whose agent used the gateway (Spec 067 "Session close").
func TestACPMCPDeadlineDuringClose(t *testing.T) {
	t.Parallel()
	step, _ := acpMCPHarnessStep("")
	run := newACPMCPRun(t, step, acpMCPDAG(t, "mcp+closehang"), true)
	ctx := expireWhen(run.ctx, fileAppears(run.ctx, filepath.Join(run.workDir(), "closed")))

	require.NoError(t, run.exec.Run(ctx), run.stderr.String())

	assert.Equal(t, "mcp-done", run.stdout.String())
	assert.Equal(t, "test-session", run.file(t, "closed"))
}

// An attempt that fails before or without using the gateway names why, for
// both actions, and a permission request that is not for a gateway tool keeps
// acp_permission.
func TestACPMCPFailures(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, mode string
		noGateway  bool
		noServers  bool
		want       string
	}{
		{name: "no HTTP capability", mode: "mcp-nohttp", want: "does not advertise HTTP MCP support"},
		{name: "ignored", mode: "mcp-ignore", want: "gateway_unavailable"},
		{name: "other server", mode: "mcp-spoof", want: "permission request denied"},
		{name: "server of the agent's config", mode: "mcp-config", want: "permission request denied"},
		{name: "no gateway in the run", mode: "mcp", noGateway: true, want: "gateway_unavailable"},
		{name: "no mcp_servers", mode: "mcp-always", noServers: true, want: "permission request denied"},
	} {
		for _, action := range []string{"harness.run", "agent.run"} {
			t.Run(tc.name+" "+action, func(t *testing.T) {
				t.Parallel()
				step, _ := acpMCPHarnessStep("")
				if action == "agent.run" {
					step = agentRunStepOf("agent", ir.AgentRun{Prompt: "hello", MCPServers: step.HarnessMCPServers})
				}
				if tc.noServers {
					step.HarnessMCPServers, step.AgentRun = nil, nil
					if action == "agent.run" {
						step = agentRunStepOf("agent", ir.AgentRun{Prompt: "hello"})
					}
				}
				run := newACPMCPRun(t, step, acpMCPDAG(t, tc.mode), !tc.noGateway)

				err := run.exec.Run(run.ctx)

				require.ErrorContains(t, err, tc.want, run.stderr.String())
				if tc.noGateway {
					assert.NoFileExists(t, filepath.Join(run.workDir(), "mcp-new.json"), "the agent did not start")
				}
			})
		}
	}
}

// An ACP step with mcp_servers on a worker fails before its agent starts,
// since ACP agents reach the gateway only in a local run, and one in a
// container fails with the container message, for both actions.
func TestACPMCPWorkerAndContainer(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"harness.run", "agent.run"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			build := func() ir.Step {
				step, _ := acpMCPHarnessStep("")
				if action == "agent.run" {
					step = agentRunStepOf("agent", ir.AgentRun{Prompt: "hello", MCPServers: step.HarnessMCPServers})
				}
				return step
			}
			run := newACPMCPRun(t, build(), acpMCPDAG(t, "mcp"), true, runtime.WithWorkerID("worker-1"))
			err := run.exec.Run(run.ctx)
			require.ErrorContains(t, err, "gateway_unavailable")
			require.ErrorContains(t, err, "ACP agents on a worker are not supported yet")
			assert.NoFileExists(t, filepath.Join(run.workDir(), "mcp-new.json"), "the agent did not start")

			step := build()
			step.Container = &ir.Container{}
			if action == "harness.run" {
				// harness.run refuses it when the step is built.
				dag := acpMCPDAG(t, "mcp")
				dag.Name, dag.WorkingDir = "release", t.TempDir()
				ctx := runtime.NewContext(t.Context(), dag, "run-1", "")
				_, err = newHarness(runtime.WithEnv(ctx, runtime.NewEnv(ctx, step)), step)
				require.ErrorContains(t, err, "cannot run in a container")
				return
			}
			run = newACPMCPRun(t, step, acpMCPDAG(t, "mcp"), true)
			err = run.exec.Run(run.ctx)
			require.ErrorContains(t, err, "not supported inside containers")
			assert.NotContains(t, err.Error(), "gateway_unavailable")
		})
	}
}

// A loaded session gets the gateway of the attempt again, and none when the
// step no longer names mcp_servers, so access that the step dropped is gone.
func TestACPMCPSessionLoad(t *testing.T) {
	t.Parallel()
	step, _ := acpMCPHarnessStep("prev")
	run := newACPMCPRun(t, step, acpMCPDAG(t, "mcp"), true)
	require.NoError(t, run.exec.Run(run.ctx), run.stderr.String())
	servers := run.acpMCPServers(t, "mcp-load.json")
	require.Len(t, servers, 1)
	assert.Equal(t, "http", servers[0].Type)
	assert.NoFileExists(t, filepath.Join(run.workDir(), "mcp-new.json"))

	step, _ = acpMCPHarnessStep("prev")
	step.HarnessMCPServers = nil
	run = newACPMCPRun(t, step, acpMCPDAG(t, "mcp"), true)
	require.NoError(t, run.exec.Run(run.ctx), run.stderr.String())
	assert.Empty(t, run.acpMCPServers(t, "mcp-load.json"))
	assert.Equal(t, 0, run.gateway.attemptsEnded(), "no gateway started")
}

// The record of a turn masks the secret of the gateway, which the agent can
// repeat in its reply.
func TestACPMCPConversationMasksSecret(t *testing.T) {
	t.Parallel()
	step, _ := acpMCPHarnessStep("")
	step.Conversation = "main"
	store := &memoryConversations{}
	run := newACPMCPRun(t, step, acpMCPDAG(t, "mcp-leak"), true, runtime.WithConversations(nil, store))

	require.NoError(t, run.exec.Run(run.ctx), run.stderr.String())
	turns := keptTurns(t, store)
	require.Len(t, turns, 1)
	assert.Equal(t, "mcp-done Bearer *******", turns[0].Reply)
}
