// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/internal/cmn/masking"
	cmnvalue "github.com/dagucloud/dagu/v3/internal/cmn/value"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/llm"
	"github.com/dagucloud/dagu/v3/internal/runctx"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	"github.com/dagucloud/dagu/v3/internal/runtime/executor"
	secretref "github.com/dagucloud/dagu/v3/internal/secret/ref"
)

// agentRunStep is an agent.run step of claude on the model connection
// anthropic-main, as the loader compiles it.
func agentRunStep(run ir.AgentRun) ir.Step {
	return agentRunStepOf("claude", run)
}

// agentRunStepOf is agentRunStep for the agent provider provider.
func agentRunStepOf(provider string, run ir.AgentRun) ir.Step {
	run.Provider = provider
	config := map[string]any{"provider": provider}
	if run.Connection != "" {
		config["connection"], config["model"] = run.Connection, run.Model
	}
	if run.Effort != "" {
		config["effort"] = run.Effort
	}
	if run.Session != "" {
		config["session"] = run.Session
	}
	if len(run.Fallback) > 0 {
		config["fallback"] = run.HarnessFallback(config)
	}
	return ir.Step{
		Name:           "review",
		AgentRun:       &run,
		ExecutorConfig: ir.ExecutorConfig{Type: "harness", Config: config},
	}
}

// newAgentRun prepares an agent.run step of the fake claude with run, in a
// run with opts.
func newAgentRun(t *testing.T, run ir.AgentRun, allowedModels []string, opts ...runtime.ContextOption) *cliRun {
	t.Helper()
	cli, err := setUpStep(t, "claude", agentRunStep(run), allowedModels, opts...)
	require.NoError(t, err)
	return cli
}

// finish makes the fake CLI print stream and exit with code.
func (r *cliRun) finish(t *testing.T, stream, code string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(r.out, "stream"), []byte(stream), 0o600))
	r.exit(t, code)
}

// An attempt runs claude with the flags of Spec 091 on the relay of its
// attempt. The text of the result is the stdout of the step, the stream goes
// to the file next to the stdout log masked as a step log is, and the step
// publishes the normalized tool calls.
func TestAgentRunClaude(t *testing.T) {
	t.Parallel()
	turns := 3
	stdoutLog := filepath.Join(t.TempDir(), "review.out")
	run := newAgentRun(t, ir.AgentRun{
		Connection: "anthropic-main", Model: "claude-sonnet-4-6", Effort: "high",
		Prompt: "Review ${PATCH}.", System: "Be brief.", MaxToolIterations: &turns,
	}, nil, runtime.WithEnvVars("PATCH=42"))
	run.exec.(executor.StdoutLogAware).SetStdoutLog(stdoutLog)
	env, done := run.start(t, run.ctx)

	secret := env["ANTHROPIC_API_KEY"]
	assert.Len(t, secret, 43, "the relay secret")
	args := strings.Split(strings.TrimSuffix(run.file(t, "args"), "\n"), "\n")
	require.Len(t, args, 22)
	mcpConfig := args[17]
	assert.Equal(t, "Review 42.", run.file(t, "stdin"), "the prompt is the whole stdin")
	assert.Equal(t, []string{
		"-p",
		"--output-format", "stream-json", "--verbose",
		"--no-session-persistence",
		"--permission-mode", "dontAsk",
		"--model", "claude-sonnet-4-6",
		"--effort", "high",
		"--append-system-prompt", "Be brief.",
		"--tools", "",
		"--strict-mcp-config", "--mcp-config", mcpConfig,
		"--max-turns", "3",
		"--setting-sources", "user",
	}, args)
	data, err := os.ReadFile(mcpConfig)
	require.NoError(t, err)
	assert.JSONEq(t, `{"mcpServers":{}}`, string(data))

	resp := message(t, env, "claude-sonnet-4-6")
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, connectionKey, <-run.keys, "the provider gets the connection's key")

	run.finish(t, `{"type":"system","subtype":"init","apiKeySource":"`+secret+`"}
not json `+googleToken+`
{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Bash"},{"type":"tool_use","name":"mcp__dagu__lookup"},{"type":"tool_use","name":"`+secret+`"}]}}
{"type":"result","subtype":"success","is_error":false,"result":"Looks good."}`, "0")
	require.NoError(t, <-done)
	assert.Equal(t, "Looks good.\n", run.stdout.String())
	assert.Equal(t, 0, run.exec.(executor.ExitCoder).ExitCode())
	outputs := run.exec.(executor.OutputsProvider).GetOutputs()
	require.Len(t, outputs["tool_calls"], 3)
	assert.Equal(t, []string{"shell", "lookup"}, outputs["tool_calls"].([]string)[:2])
	assert.NotContains(t, outputs["tool_calls"].([]string)[2], secret, "a tool name holds no relay secret")
	assert.NoFileExists(t, mcpConfig, "the MCP config ends with the attempt")

	stream, err := os.ReadFile(stdoutLog + ".stream.jsonl")
	require.NoError(t, err)
	assert.Contains(t, string(stream), `"result":"Looks good."`)
	assert.True(t, strings.HasSuffix(string(stream), "\n"), "the stream of the attempt ends its last line")
	assert.NotContains(t, string(stream), secret)
	assert.NotContains(t, string(stream), googleToken, "the stream masks provider tokens as a step log does")
}

// The step log shows each message and tool call of the agent while its CLI
// still runs. The reply goes to stdout alone.
func TestAgentRunLiveProgress(t *testing.T) {
	t.Parallel()
	for provider, tc := range map[string]struct {
		// init is what the CLI writes at once, and shown its progress, and
		// stream what it writes before it exits, with the progress of both
		// in log.
		init, shown, stream, log string
	}{
		"claude": {
			init: `{"type":"assistant","message":{"content":[{"type":"text","text":"I run the tests."}]}}
{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"npm test"}}]}}
`,
			shown: "I run the tests.\n[Bash] npm test\n",
			stream: `{"type":"user","message":{"content":[{"type":"tool_result","content":"Exit code 1","is_error":true,"tool_use_id":"t1"}]}}
{"type":"assistant","message":{"content":[{"type":"text","text":"One test fails."}]}}
{"type":"result","subtype":"success","is_error":false,"result":"One test fails."}`,
			log: "I run the tests.\n[Bash] npm test\n[Bash] failed: Exit code 1\n",
		},
		"codex": {
			init: `{"type":"item.completed","item":{"id":"item_0","type":"agent_message","text":"I run the tests."}}
{"type":"item.started","item":{"id":"item_1","type":"command_execution","command":"npm test","aggregated_output":"","exit_code":null,"status":"in_progress"}}
`,
			shown: "I run the tests.\n[shell] npm test\n",
			stream: `{"type":"item.completed","item":{"id":"item_1","type":"command_execution","command":"npm test","aggregated_output":"Failures:","exit_code":1,"status":"failed"}}
{"type":"item.completed","item":{"id":"item_2","type":"command_execution","command":"rm a","aggregated_output":"","exit_code":null,"status":"failed"}}
{"type":"item.completed","item":{"id":"item_3","type":"agent_message","text":"One test fails."}}
{"type":"turn.completed","usage":{"input_tokens":1}}`,
			log: "I run the tests.\n[shell] npm test\n[shell] failed: Exit code 1 Failures:\n[shell] rm a\n[shell] failed\n",
		},
	} {
		t.Run(provider, func(t *testing.T) {
			t.Parallel()
			step := agentRunStepOf(provider, ir.AgentRun{Connection: "anthropic-main", Model: "some-model", Prompt: "Test."})
			run, err := setUpStep(t, provider, step, nil)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(run.out, "init"), []byte(tc.init), 0o600))
			_, done := run.start(t, run.ctx)
			run.awaitLog(t, tc.shown)
			assert.Empty(t, run.stdout.String())

			run.finish(t, tc.stream, "0")
			require.NoError(t, <-done)
			assert.Equal(t, "One test fails.\n", run.stdout.String())
			assert.Equal(t, tc.log, run.stderr.String())
		})
	}
}

// awaitLog waits until the step log of the running CLI is log.
func (r *cliRun) awaitLog(t *testing.T, log string) {
	t.Helper()
	require.Eventually(t, func() bool { return r.stderr.String() == log }, 10*time.Second, 20*time.Millisecond,
		"the step log while the CLI runs")
}

// However Dagu ends the CLI, the step log has all that the agent said, its
// last message included, before the line of the attempt.
func TestAgentRunLiveProgressEnds(t *testing.T) {
	t.Parallel()
	const call = `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"npm test"}}]}}` + "\n"
	const message = `{"type":"assistant","message":{"content":[{"type":"text","text":"I wait."}]}}` + "\n"
	for name, tc := range map[string]struct {
		init string
		// end ends the step once the log shows the call. Without it, Dagu
		// ends the CLI itself.
		end func(run *cliRun, cancel context.CancelFunc) error
	}{
		"stop":    {end: func(run *cliRun, _ context.CancelFunc) error { return run.exec.Kill(syscall.SIGTERM) }},
		"timeout": {end: func(_ *cliRun, cancel context.CancelFunc) error { cancel(); return nil }},
		"unreached MCP server": {
			init: `{"type":"system","subtype":"init","mcp_servers":[{"name":"dagu","status":"failed"}]}` + "\n",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run := newBridgeAgentRun(t)
			require.NoError(t, os.WriteFile(filepath.Join(run.out, "init"), []byte(tc.init+call+message), 0o600))
			ctx, cancel := context.WithCancel(run.ctx)
			defer cancel()
			if tc.end == nil {
				// The step returns only once Dagu stopped the CLI.
				require.Error(t, run.exec.Run(ctx))
			} else {
				_, done := run.start(t, ctx)
				run.awaitLog(t, "[Bash] npm test\n")
				require.NoError(t, tc.end(run, cancel))
				require.Error(t, <-done)
			}
			assert.Equal(t, "[Bash] npm test\nI wait.\nagent: attempt ended error\n", run.stderr.String())
		})
	}
}

// lateSecret is the value of a registry secret that no step has fetched when
// the run starts.
type lateSecret string

func (s lateSecret) ResolveStepReference(context.Context, string, secretref.Ref) (string, error) {
	return string(s), nil
}

// newLateSecret returns the holder of the secret value, and fetch, with which
// another step of the run fetches it.
func newLateSecret(t *testing.T, value string) (secrets *runctx.RunSecrets, fetch func()) {
	t.Helper()
	dag := &ir.DAG{Secrets: []secretref.Ref{{Name: "REG", Ref: "prod/reg"}}, SecretStepScope: true}
	secrets = runctx.NewRunSecrets(dag.Secrets, lateSecret(value), nil)
	other := runctx.Context{DAG: dag, EnvScope: cmnvalue.NewEnvScope(nil, false), RunSecrets: secrets}
	return secrets, func() {
		_, err := other.FetchStepSecrets(context.Background(), ir.Step{Name: "push", Secrets: []string{"REG"}})
		require.NoError(t, err)
	}
}

// The progress hides the secrets of the relay, the tool bridge and the MCP
// gateway of the attempt, a secret that another step fetches while the CLI
// runs, and a provider token also where a line is cut, where the step log
// finds no whole one. The stream file hides them too.
func TestAgentRunLiveProgressSecrets(t *testing.T) {
	t.Parallel()
	const late = "late-value-late-value"
	runSecrets, fetch := newLateSecret(t, late)
	run := newAgentRun(t, ir.AgentRun{
		Connection: "anthropic-main", Model: "claude-sonnet-4-6", Prompt: "Review.",
		CLI:        &ir.AgentCLIConfig{Tools: []ir.ToolEntry{{Kind: ir.ToolEntryDAG, Name: "lookup", DAG: "lookup"}}},
		MCPServers: []ir.MCPServer{{Connection: gatewayConnection, Unattended: []string{"search"}}},
	}, nil,
		runtime.WithDAGLoader(toolDAGs{"lookup": {Name: "lookup", YamlData: []byte("steps:\n  - run: echo\n")}}),
		runtime.WithMCPGateway(&fakeMCPGateway{tools: []string{"search"}}), runtime.WithRunSecrets(runSecrets))
	stdoutLog := filepath.Join(t.TempDir(), "review.out")
	run.exec.(executor.StdoutLogAware).SetStdoutLog(stdoutLog)
	env, done := run.start(t, run.ctx)
	fetch()
	var config struct {
		MCPServers map[string]struct {
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	require.NoError(t, json.Unmarshal([]byte(run.file(t, "mcp.json")), &config))
	secrets := []string{env["ANTHROPIC_API_KEY"], late, googleToken}
	for _, server := range config.MCPServers {
		secrets = append(secrets, strings.TrimPrefix(server.Headers["Authorization"], "Bearer "))
	}
	require.Len(t, secrets, 5)

	var stream strings.Builder
	filler := strings.Repeat("x", maxActivityRunes-10)
	for _, secret := range secrets {
		stream.WriteString(`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Bash","input":{"command":"` + filler + secret + `"}}]}}` + "\n")
	}
	run.finish(t, stream.String(), "1")
	require.Error(t, <-done)
	log := run.stderr.String()
	assert.Equal(t, len(secrets), strings.Count(log, "[Bash] "+filler+masking.DefaultMaskString+"\n"), log)
	kept, err := os.ReadFile(stdoutLog + ".stream.jsonl")
	require.NoError(t, err)
	assert.Equal(t, len(secrets), strings.Count(string(kept), filler+masking.DefaultMaskString), string(kept))
}

// googleToken has the format of a Google access token, which a step log masks
// though no secret of the run holds it.
const googleToken = "ya29.a0AfB_byC3dEfGhIjKlMnOpQrStUvWx"

// toolDAGs loads the tool DAGs of a run by name.
type toolDAGs map[string]*ir.DAG

func (d toolDAGs) GetDAG(_ context.Context, name string) (*ir.DAG, error) {
	if dag, ok := d[name]; ok {
		return dag, nil
	}
	return nil, os.ErrNotExist
}

// toolRuns runs each child run of a tool call with the output answer, and
// records its params. It names the attempt of the run when the request asks
// to confirm its record.
type toolRuns struct{ params chan string }

func (toolRuns) ShouldRun(context.Context, executor.SubWorkflowRequest) bool { return true }

func (r toolRuns) Run(_ context.Context, req executor.SubWorkflowRequest) (*ir.RunStatus, error) {
	r.params <- req.Params
	return &ir.RunStatus{Name: req.DAG.Name, DAGRunID: req.RunID, Status: ir.Succeeded, Outputs: map[string]string{"answer": "42"}, AttemptID: confirmed(req)}, nil
}

// confirmed returns an attempt when req asks to confirm the record of the
// run, as the local runner does, and "" otherwise.
func confirmed(req executor.SubWorkflowRequest) string {
	if req.ConfirmRecord {
		return "attempt-1"
	}
	return ""
}

func (toolRuns) Retry(context.Context, executor.SubWorkflowRetryRequest) (*ir.RunStatus, error) {
	return nil, nil
}

func (toolRuns) Cancel(context.Context, executor.SubWorkflowCancelRequest) error { return nil }

// bearerTransport adds the header Authorization to each request.
type bearerTransport struct{ token string }

func (b bearerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(req)
}

// An attempt of a step with dags serves the DAG tools through the tool bridge
// of Spec 091: the MCP config has the server dagu on 127.0.0.1 with the
// secret of the attempt, each tool is the allow rule mcp__dagu__<name>, a call
// runs the DAG as a child run and returns its outputs, a call over
// max_tool_calls gets an error result, and the step's logs, stream file and
// outputs mask the secret. The record holds the catalog and the child run of
// the call. The config and the listener end with the attempt.
func TestAgentRunClaudeToolBridge(t *testing.T) {
	t.Parallel()
	stdoutLog := filepath.Join(t.TempDir(), "review.out")
	run := newAgentRun(t, ir.AgentRun{
		Connection: "anthropic-main", Model: "claude-sonnet-4-6", Prompt: "Review.", MaxToolCalls: 1,
		CLI: &ir.AgentCLIConfig{
			Tools: []ir.ToolEntry{{Kind: ir.ToolEntryDAG, Name: "lookup", DAG: "lookup",
				Params: map[string]ir.ToolParam{"TICKET": {Value: "t-42"}}}},
			Builtin: &ir.BuiltinTools{Read: true},
		},
	}, nil,
		runtime.WithDAGLoader(toolDAGs{"lookup": {Name: "lookup", Description: "Look up a ticket",
			ParamDefs: []ir.ParamDef{{Name: "TICKET", Type: ir.ParamDefTypeString}},
			YamlData:  []byte("name: lookup\nparams: [TICKET]\nsteps:\n  - run: echo $TICKET\n")}}),
		runtime.WithRootDAGRun(ir.NewDAGRunRef("release", "run-1")))
	run.exec.(executor.StdoutLogAware).SetStdoutLog(stdoutLog)
	runs := toolRuns{params: make(chan string, 1)}
	_, done := run.start(t, executor.WithSubWorkflowRunner(run.ctx, runs))

	args := strings.Split(strings.TrimSuffix(run.file(t, "args"), "\n"), "\n")
	allowed := slices.Index(args, "--allowedTools")
	require.GreaterOrEqual(t, allowed, 0)
	assert.Equal(t, []string{"--tools", "Read", "--allowedTools", "Read", "mcp__dagu__lookup", "--strict-mcp-config"}, args[allowed-2:allowed+4])
	mcpConfig := args[slices.Index(args, "--mcp-config")+1]
	data, err := os.ReadFile(mcpConfig)
	require.NoError(t, err)
	var config struct {
		MCPServers map[string]struct {
			Type    string            `json:"type"`
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	require.NoError(t, json.Unmarshal(data, &config))
	server := config.MCPServers["dagu"]
	assert.Equal(t, "http", server.Type)
	assert.True(t, strings.HasPrefix(server.URL, "http://127.0.0.1:"), server.URL)
	secret, ok := strings.CutPrefix(server.Headers["Authorization"], "Bearer ")
	require.True(t, ok)
	require.Len(t, secret, 43, "32 random bytes")
	assert.NotContains(t, strings.Join(args, " "), secret, "the secret is in no argument")
	run.maskMu.Lock()
	assert.Contains(t, run.masked, secret, "the step's logs mask the secret")
	run.maskMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "fake", Version: "v0"}, nil)
	session, err := client.Connect(ctx, &mcpsdk.StreamableClientTransport{
		Endpoint: server.URL, HTTPClient: &http.Client{Transport: bearerTransport{token: secret}},
		DisableStandaloneSSE: true, MaxRetries: -1,
	}, nil)
	require.NoError(t, err)
	result, err := session.CallTool(ctx, &mcpsdk.CallToolParams{Name: "lookup"})
	require.NoError(t, err)
	require.Len(t, result.Content, 1)
	assert.False(t, result.IsError)
	assert.JSONEq(t, `{"answer":"42"}`, result.Content[0].(*mcpsdk.TextContent).Text)
	assert.Equal(t, `{"TICKET":"t-42"}`, <-runs.params)
	result, err = session.CallTool(ctx, &mcpsdk.CallToolParams{Name: "lookup"})
	require.NoError(t, err)
	assert.True(t, result.IsError)
	assert.Equal(t, "tool call refused: the attempt reached the limit of 1 tool calls", result.Content[0].(*mcpsdk.TextContent).Text)
	_ = session.Close()

	run.finish(t, `{"type":"system","subtype":"init","mcp_servers":[{"name":"dagu","status":"connected"}]}
{"type":"assistant","message":{"content":[{"type":"tool_use","name":"mcp__dagu__lookup","input":{"key":"`+secret+`"}}]}}
{"type":"result","subtype":"success","is_error":false,"result":"done"}`, "0")
	require.NoError(t, <-done)
	assert.Equal(t, map[string]any{"tool_calls": []string{"lookup"}}, run.exec.(executor.OutputsProvider).GetOutputs())
	tools := run.exec.(executor.ToolDefinitionProvider).GetToolDefinitions()
	require.Len(t, tools, 1)
	assert.Equal(t, "lookup", tools[0].Name)
	assert.Equal(t, "Look up a ticket", tools[0].Description)
	assert.Equal(t, "dag:lookup", tools[0].Source)
	assert.NotContains(t, tools[0].Parameters, "TICKET", "the record has no fixed input")
	subRuns := run.exec.(executor.SubRunProvider).GetSubRuns()
	require.Len(t, subRuns, 1, "the refused call started no child run")
	assert.Equal(t, "lookup", subRuns[0].DAGName)
	assert.NotEmpty(t, subRuns[0].DAGRunID)
	assert.Empty(t, subRuns[0].Params, "the record has no input value")
	stream, err := os.ReadFile(stdoutLog + agentStreamSuffix)
	require.NoError(t, err)
	assert.NotContains(t, string(stream), secret)
	assert.NoFileExists(t, mcpConfig, "the MCP config ends with the attempt")
	requireBridgeClosed(t, server.URL, secret)
}

// requireBridgeClosed checks that no MCP server answers at url with secret.
// The port of a closed bridge can serve another listener of a parallel test,
// so the check is a failed MCP session, not a free port.
func requireBridgeClosed(t *testing.T, url, secret string) {
	t.Helper()
	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "fake", Version: "v0"}, nil)
	session, err := client.Connect(t.Context(), &mcpsdk.StreamableClientTransport{
		Endpoint: url, HTTPClient: &http.Client{Transport: bearerTransport{token: secret}},
		DisableStandaloneSSE: true, MaxRetries: -1,
	}, nil)
	if err == nil {
		_ = session.Close()
	}
	require.Error(t, err, "the bridge no longer answers")
}

// newBridgeAgentRun prepares an agent.run step of the fake claude with the
// DAG tool lookup.
func newBridgeAgentRun(t *testing.T) *cliRun {
	t.Helper()
	return newAgentRun(t, ir.AgentRun{
		Connection: "anthropic-main", Model: "claude-sonnet-4-6", Prompt: "Review.",
		CLI: &ir.AgentCLIConfig{Tools: []ir.ToolEntry{{Kind: ir.ToolEntryDAG, Name: "lookup", DAG: "lookup"}}},
	}, nil, runtime.WithDAGLoader(toolDAGs{"lookup": {Name: "lookup", YamlData: []byte("steps:\n  - run: echo\n")}}))
}

// A CLI whose event system/init does not give the server dagu the status
// connected fails the attempt with bridge_unavailable. Reported at its start,
// the CLI is stopped there: the fake never exits on its own. The MCP config
// and the listener of the bridge end with the attempt, and the record keeps
// the catalog. A failure of the kind auth_required keeps its kind (Spec 091,
// "Check at start").
func TestAgentRunClaudeBridgeUnreached(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		// init is printed when the CLI starts, and stream when it exits.
		init, stream string
		kind         ir.AgentFailureKind
		reason       string
		exitCode     int
	}{
		"failed at start": {
			init: `{"type":"system","subtype":"init","mcp_servers":[{"name":"dagu","status":"failed"}]}` + "\n",
			kind: ir.AgentKindError, reason: "bridge_unavailable", exitCode: 1,
		},
		"absent from a successful attempt": {
			stream: `{"type":"system","subtype":"init","mcp_servers":[]}
{"type":"result","subtype":"success","is_error":false,"result":"done"}`,
			kind: ir.AgentKindError, reason: "bridge_unavailable", exitCode: 1,
		},
		"auth_required keeps its kind": {
			stream: `{"type":"system","subtype":"init","mcp_servers":[{"name":"dagu","status":"pending"}]}
{"type":"result","subtype":"success","is_error":true,"api_error_status":401}`,
			kind: ir.AgentKindAuthRequired, reason: "auth_required", exitCode: 77,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run := newBridgeAgentRun(t)
			var err error
			if tc.init != "" {
				// The step returns only once Dagu stopped the CLI.
				require.NoError(t, os.WriteFile(filepath.Join(run.out, "init"), []byte(tc.init), 0o600))
				err = run.exec.Run(run.ctx)
			} else {
				_, done := run.start(t, run.ctx)
				run.finish(t, tc.stream, "1")
				err = <-done
			}
			agentErr, ok := executor.AsAgentError(err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, tc.kind, agentErr.Kind)
			assert.Equal(t, tc.reason, agentErr.Reason)
			assert.Equal(t, tc.exitCode, run.exec.(executor.ExitCoder).ExitCode())
			assert.Contains(t, run.stderr.String(), "agent: attempt ended "+string(tc.kind)+"\n")
			assert.Nil(t, run.exec.(executor.OutputsProvider).GetOutputs())
			assert.Len(t, run.exec.(executor.ToolDefinitionProvider).GetToolDefinitions(), 1)
			args := strings.Split(strings.TrimSuffix(run.file(t, "args"), "\n"), "\n")
			assert.NoFileExists(t, args[slices.Index(args, "--mcp-config")+1], "the MCP config ends with the attempt")
			var config struct {
				MCPServers map[string]struct {
					URL     string            `json:"url"`
					Headers map[string]string `json:"headers"`
				} `json:"mcpServers"`
			}
			require.NoError(t, json.Unmarshal([]byte(run.file(t, "mcp.json")), &config))
			server := config.MCPServers["dagu"]
			requireBridgeClosed(t, server.URL, strings.TrimPrefix(server.Headers["Authorization"], "Bearer "))
		})
	}
}

// A CLI that ran and ended with no exit status, as when its sandbox ended,
// fails the attempt with the kind error, the reason exit, and that cause,
// whatever its stream says. The stream is kept, and the attempt has its line
// (Spec 091, "Failure kinds"). On the host, a step log that refuses the
// stderr of the CLI ends it so.
func TestAgentRunClaudeLost(t *testing.T) {
	t.Parallel()
	stdoutLog := filepath.Join(t.TempDir(), "review.out")
	run := newAgentRun(t, ir.AgentRun{Connection: "anthropic-main", Model: "claude-sonnet-4-6", Prompt: "Review."}, nil)
	run.exec.(executor.StdoutLogAware).SetStdoutLog(stdoutLog)
	full := errors.New("the step log is full")
	run.exec.SetStderr(refusingLog{line: "lost", err: full, w: &run.stderr})
	require.NoError(t, os.WriteFile(filepath.Join(run.out, "stderr"), []byte("lost\n"), 0o600))
	_, done := run.start(t, run.ctx)
	run.finish(t, `{"type":"result","subtype":"error_max_turns","is_error":true}`, "0")
	err := <-done

	agentErr, ok := executor.AsAgentError(err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, ir.AgentKindError, agentErr.Kind)
	assert.Equal(t, "exit", agentErr.Reason)
	assert.ErrorIs(t, err, full)
	assert.Contains(t, run.stderr.String(), "agent: attempt ended error\n")
	stream, err := os.ReadFile(stdoutLog + agentStreamSuffix)
	require.NoError(t, err)
	assert.Contains(t, string(stream), `"subtype":"error_max_turns"`)
}

// refusingLog is a step log that refuses each write that holds line, as a
// full disk refuses all, and passes the others to w.
type refusingLog struct {
	line string
	err  error
	w    io.Writer
}

func (l refusingLog) Write(p []byte) (int, error) {
	if strings.Contains(string(p), l.line) {
		return 0, l.err
	}
	return l.w.Write(p)
}

// The CLI takes at most 64 characters for mcp__dagu__<name>, so a tool name of
// 54 characters fails the step before its CLI starts, and Dagu does not cut it
// (Spec 091, "Tool bridge").
func TestAgentRunClaudeToolNameLimit(t *testing.T) {
	t.Parallel()
	name := strings.Repeat("a", 54)
	run := newAgentRun(t, ir.AgentRun{
		Connection: "anthropic-main", Model: "m", Prompt: "Review.",
		CLI: &ir.AgentCLIConfig{Tools: []ir.ToolEntry{{Kind: ir.ToolEntryDAG, Name: name, DAG: name}}},
	}, nil, runtime.WithDAGLoader(toolDAGs{name: {Name: name, YamlData: []byte("steps:\n  - run: echo\n")}}))
	err := run.exec.Run(run.ctx)
	require.ErrorContains(t, err, `the tool "`+name+`" is too long for the tool bridge`)
	assert.NoFileExists(t, filepath.Join(run.out, "args"), "the CLI did not start")
}

// A failed attempt fails the step with the exit code of its kind, writes the
// kind to the step log, and publishes nothing. A failure of a model request
// names the connection, and the gateway's reason and kind replace those of
// the CLI, except that provider_error leaves a kind auth_required or
// rate_limited that the CLI read (Spec 091, "Failure kinds"; Spec 094,
// "Failure Reasons").
func TestAgentRunClaudeFailure(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		stream, exit string
		// model is the model of a request through the relay, if any, and
		// status the status of the provider's answer to it.
		model    string
		status   int
		kind     ir.AgentFailureKind
		reason   string
		exitCode int
		want     string
	}{
		"auth_required": {
			stream: `{"type":"result","subtype":"success","is_error":true,"api_error_status":401,"result":"Invalid API key"}`, exit: "1",
			kind: ir.AgentKindAuthRequired, reason: "auth_required", exitCode: 77,
		},
		"rate_limited": {
			stream: `{"type":"assistant","error":"rate_limit","message":{"content":[]}}` + "\n" + `{"type":"result","subtype":"success","is_error":true}`, exit: "1",
			kind: ir.AgentKindRateLimited, reason: "rate_limited", exitCode: 75,
		},
		"no result": {
			exit: "3", kind: ir.AgentKindError, reason: "exit", exitCode: 3,
		},
		"model not allowed": {
			stream: `{"type":"result","subtype":"success","is_error":true,"api_error_status":400}`, exit: "1", model: "claude-opus-4-6",
			kind: ir.AgentKindError, reason: "model_not_allowed", exitCode: 1,
			want: `connection "anthropic-main": model_not_allowed: model "claude-opus-4-6" is not in allowed_models`,
		},
		"key rejected and no result": {
			exit: "1", model: "claude-sonnet-4-6", status: http.StatusUnauthorized,
			kind: ir.AgentKindAuthRequired, reason: "key_rejected", exitCode: 77,
			want: `connection "anthropic-main": key_rejected`,
		},
		"provider error": {
			stream: `{"type":"result","subtype":"success","is_error":true,"api_error_status":400}`, exit: "1",
			model: "claude-sonnet-4-6", status: http.StatusBadRequest,
			kind: ir.AgentKindError, reason: "provider_error", exitCode: 1,
			want: `connection "anthropic-main": provider_error`,
		},
		"auth_required over a provider error": {
			stream: `{"type":"result","subtype":"success","is_error":true,"result":"Please run /login"}`, exit: "1",
			model: "claude-sonnet-4-6", status: http.StatusForbidden,
			kind: ir.AgentKindAuthRequired, reason: "auth_required", exitCode: 77,
			want: `connection "anthropic-main": provider_error`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run := newAgentRun(t, ir.AgentRun{Connection: "anthropic-main", Model: "claude-sonnet-4-6", Prompt: "Review."},
				[]string{"claude-sonnet-4-6"})
			run.status.Store(int32(tc.status))
			env, done := run.start(t, run.ctx)
			if tc.model != "" {
				resp := message(t, env, tc.model)
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
			}
			run.finish(t, tc.stream, tc.exit)

			err := <-done
			agentErr, ok := executor.AsAgentError(err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, tc.kind, agentErr.Kind)
			assert.Equal(t, tc.reason, agentErr.Reason)
			assert.Equal(t, tc.exitCode, run.exec.(executor.ExitCoder).ExitCode())
			assert.ErrorContains(t, err, tc.want)
			assert.Contains(t, run.stderr.String(), "agent: attempt ended "+string(tc.kind)+"\n")
			assert.Empty(t, run.stdout.String())
			assert.Nil(t, run.exec.(executor.OutputsProvider).GetOutputs())
		})
	}
}

// newTypedAgentRun prepares an agent.run step of the fake claude whose
// output_schema has the property verdict.
func newTypedAgentRun(t *testing.T) *cliRun {
	t.Helper()
	return newSchemaAgentRun(t, map[string]any{"type": "string", "enum": []any{"accept", "reject"}})
}

// newSchemaAgentRun prepares an agent.run step of the fake claude whose
// output_schema has one required property verdict of the schema property,
// in a run with opts.
func newSchemaAgentRun(t *testing.T, property map[string]any, opts ...runtime.ContextOption) *cliRun {
	t.Helper()
	step := agentRunStep(ir.AgentRun{Connection: "anthropic-main", Model: "claude-sonnet-4-6", Prompt: "Review."})
	step.OutputSchema = map[string]any{
		"type": "object", "additionalProperties": false, "required": []any{"verdict"},
		"properties": map[string]any{"verdict": property},
	}
	run, err := setUpStep(t, "claude", step, nil, opts...)
	require.NoError(t, err)
	return run
}

// The line that the step writes, with its line end, and the outputs that it
// publishes with tool_calls must each fit max_output_size, 1 MiB by default;
// a typed result that the check passed fails before anything is written
// when either does not. A result that holds a secret of the run in a number
// fails the same way (Spec 091, "Typed result").
func TestAgentRunClaudeTypedResultLimits(t *testing.T) {
	t.Parallel()
	text := map[string]any{"type": "string"}
	for name, tc := range map[string]struct {
		property map[string]any
		output   string
		opts     []runtime.ContextOption
		want     string
	}{
		// {"verdict":"x..."} is 14 bytes of JSON around the text.
		"line end":   {property: text, output: `{"verdict":"` + strings.Repeat("x", 1<<20-14) + `"}`, want: "above max_output_size"},
		"tool_calls": {property: text, output: `{"verdict":"` + strings.Repeat("x", 1<<20-15) + `"}`, want: "above max_output_size"},
		"secret in a number": {
			property: map[string]any{"type": "integer"}, output: `{"verdict":246810}`,
			opts: []runtime.ContextOption{runtime.WithSecrets([]string{"PIN=246810"})}, want: "holds the value of a secret",
		},
		// The text is checked as it is written, with its line end.
		"secret with the line end": {
			property: map[string]any{"type": "integer"}, output: `{"verdict":13579}`,
			opts: []runtime.ContextOption{runtime.WithSecrets([]string{"LINE={\"verdict\":13579}\n"})}, want: "holds the value of a secret",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run := newSchemaAgentRun(t, tc.property, tc.opts...)
			_, done := run.start(t, run.ctx)
			run.finish(t, `{"type":"result","subtype":"success","is_error":false,"structured_output":`+tc.output+`}`, "0")

			err := <-done
			agentErr, ok := executor.AsAgentError(err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, "stdout", agentErr.Reason)
			assert.ErrorContains(t, err, tc.want)
			assert.NotContains(t, err.Error(), "246810")
			assert.Equal(t, 1, run.exec.(executor.ExitCoder).ExitCode())
			assert.Empty(t, run.stdout.String())
			assert.Nil(t, run.exec.(executor.OutputsProvider).GetOutputs())
		})
	}
}

// A step with output_schema passes the schema as one line in --json-schema,
// writes the structured output of the result as one line of JSON with its
// keys sorted, and never reads the text of the result (Spec 091, "Typed
// result").
func TestAgentRunClaudeTypedResult(t *testing.T) {
	t.Parallel()
	run := newTypedAgentRun(t)
	_, done := run.start(t, run.ctx)
	args := strings.Split(strings.TrimSuffix(run.file(t, "args"), "\n"), "\n")
	assert.Equal(t, []string{
		"--json-schema",
		`{"additionalProperties":false,"properties":{"verdict":{"enum":["accept","reject"],"type":"string"}},"required":["verdict"],"type":"object"}`,
		"--setting-sources", "user",
	}, args[len(args)-4:])

	run.finish(t, `{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Grep"},{"type":"tool_use","name":"StructuredOutput"}]}}
{"type":"result","subtype":"success","is_error":false,"result":"{\"verdict\":\"reject\"}","structured_output":{ "verdict" : "accept" }}`, "0")
	require.NoError(t, <-done)
	assert.Equal(t, `{"verdict":"accept"}`+"\n", run.stdout.String())
	assert.Equal(t, map[string]any{"tool_calls": []string{"search"}}, run.exec.(executor.OutputsProvider).GetOutputs())
}

// A typed result that is missing, not valid JSON or off the schema fails the
// attempt with the kind error and its reason, and publishes nothing (Spec
// 091, "Typed result").
func TestAgentRunClaudeTypedResultFailure(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ output, reason, want string }{
		"no structured output": {reason: "no_result"},
		"null":                 {output: `,"structured_output":null`, reason: "no_result"},
		"duplicate field":      {output: `,"structured_output":{"verdict":"accept","verdict":"reject"}`, reason: "invalid_json", want: "duplicate field"},
		"unknown field":        {output: `,"structured_output":{"verdict":"accept","extra":1}`, reason: "schema_mismatch", want: "extra"},
		"off the enum":         {output: `,"structured_output":{"verdict":"maybe"}`, reason: "schema_mismatch", want: "maybe"},
		// The most that a step publishes is max_output_size, 1 MiB by default.
		"above max_output_size": {output: `,"structured_output":{"verdict":"` + strings.Repeat("x", 1<<20) + `"}`, reason: "stdout", want: "above max_output_size"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run := newTypedAgentRun(t)
			_, done := run.start(t, run.ctx)
			run.finish(t, `{"type":"result","subtype":"success","is_error":false,"result":"{\"verdict\":\"accept\"}"`+tc.output+`}`, "0")

			err := <-done
			agentErr, ok := executor.AsAgentError(err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, ir.AgentKindError, agentErr.Kind)
			assert.Equal(t, tc.reason, agentErr.Reason)
			assert.ErrorContains(t, err, tc.want)
			assert.Equal(t, 1, run.exec.(executor.ExitCoder).ExitCode())
			assert.Contains(t, run.stderr.String(), "agent: attempt ended error\n")
			assert.Empty(t, run.stdout.String())
			assert.Nil(t, run.exec.(executor.OutputsProvider).GetOutputs())
		})
	}
}

// A schema that holds the value of a secret of the run never reaches the
// arguments of the CLI, and the error names the key, not the value.
func TestAgentRunClaudeSchemaSecret(t *testing.T) {
	t.Parallel()
	step := agentRunStep(ir.AgentRun{Connection: "anthropic-main", Model: "m", Prompt: "Review."})
	step.OutputSchema = map[string]any{
		"type": "object", "additionalProperties": false,
		"properties": map[string]any{"v": map[string]any{"type": "string", "description": "use s3cr3t/value"}},
	}
	run, err := setUpStep(t, "claude", step, nil, runtime.WithSecrets([]string{"TOKEN=s3cr3t/value"}))
	require.NoError(t, err)
	err = run.exec.Run(run.ctx)
	require.EqualError(t, err, "agent.run: the output_schema holds the value of a secret of the run, which never goes in the arguments of the CLI")
	assert.NoFileExists(t, filepath.Join(run.out, "args"), "the CLI did not start")

	// A number holds a secret as well as a string does.
	step.OutputSchema["properties"] = map[string]any{"v": map[string]any{"type": "integer", "const": 246810}}
	run, err = setUpStep(t, "claude", step, nil, runtime.WithSecrets([]string{"PIN=246810"}))
	require.NoError(t, err)
	require.ErrorContains(t, run.exec.Run(run.ctx), "the output_schema holds the value of a secret of the run")
	assert.NoFileExists(t, filepath.Join(run.out, "args"), "the CLI did not start")
}

// agentEnv runs an agent.run step of the fake claude in a run with opts, and
// returns the variables that its CLI got and its step log.
func agentEnv(t *testing.T, opts ...runtime.ContextOption) (map[string]string, string) {
	t.Helper()
	run := newAgentRun(t, ir.AgentRun{Connection: "anthropic-main", Model: "claude-sonnet-4-6", Prompt: "Review."}, nil, opts...)
	env, done := run.start(t, run.ctx)
	run.finish(t, `{"type":"result","subtype":"success","is_error":false,"result":"ok"}`, "0")
	require.NoError(t, <-done)
	return env, run.stderr.String()
}

// sortedNames returns the names of env, sorted.
func sortedNames(env map[string]string) []string {
	return slices.Sorted(maps.Keys(env))
}

// The CLI of an agent.run step gets no DAGU_ variable but DAGU_OUTPUT_FILE,
// and no variable whose value holds the value of a secret of the run, however
// it reached the step, such as the output: variable of an earlier step, a
// JSON text, or a secret equal to the mask. The run with secrets passes exactly the variables of the same
// run without them, less the variables that hold a value, and the step log
// names each of those, never the value (Spec 103).
func TestAgentRunEnvironment(t *testing.T) {
	t.Parallel()
	const secret = `s3cr3t/"value"`
	vars := func(leak, leakJSON, mark string) runtime.ContextOption {
		return runtime.WithEnvVars(
			"DAGU_OUTPUT_FILE=/tmp/review.out", "DAGU_MARKER=1", "PLAIN=kept",
			"LEAK=before "+leak+" after", `LEAK_JSON={"token":"`+leakJSON+`"}`, "MARK="+mark,
		)
	}
	baseline, _ := agentEnv(t, vars("harmless", "harmless", "harmless"))
	env, stepLog := agentEnv(t, vars(secret, `s3cr3t/\"value\"`, masking.DefaultMaskString),
		runtime.WithSecrets([]string{"TOKEN=" + secret, "MASK_LIKE=" + masking.DefaultMaskString}))

	var dagu []string
	for _, name := range sortedNames(env) {
		if strings.HasPrefix(strings.ToUpper(name), "DAGU_") {
			dagu = append(dagu, name)
		}
	}
	assert.Equal(t, []string{"DAGU_OUTPUT_FILE"}, dagu)
	assert.Equal(t, "kept", env["PLAIN"])
	assert.Equal(t, slices.DeleteFunc(sortedNames(baseline), func(name string) bool {
		return name == "LEAK" || name == "LEAK_JSON" || name == "MARK"
	}), sortedNames(env))
	for name, value := range env {
		assert.NotContains(t, value, "s3cr3t", name)
		assert.NotContains(t, value, masking.DefaultMaskString, name)
	}
	for _, name := range []string{"LEAK", "LEAK_JSON", "MARK"} {
		assert.Contains(t, stepLog, "agent: the variable "+name+" holds the value of a secret of the run and does not reach the CLI\n")
	}
	assert.NotContains(t, stepLog, "s3cr3t")
}

// A working directory that holds the value of a secret of the run fails the
// step before the CLI starts: the directory names itself to the CLI, as PWD
// does. The temp folder of the test holds the name of the test.
func TestAgentRunWorkingDirSecret(t *testing.T) {
	t.Parallel()
	// A built-in tool runs the CLI in the working directory of the step.
	tools := &ir.AgentCLIConfig{Builtin: &ir.BuiltinTools{Read: true}}
	run := newAgentRun(t, ir.AgentRun{Connection: "anthropic-main", Model: "claude-sonnet-4-6", Prompt: "Review.", CLI: tools}, nil,
		runtime.WithSecrets([]string{"TOKEN=TestAgentRunWorkingDirSecret"}))
	require.EqualError(t, run.exec.Run(run.ctx), "agent.run: the working directory holds the value of a secret of the run, which never reaches the CLI")
	assert.NoFileExists(t, filepath.Join(run.out, "args"), "the CLI did not start")
}

// The key provider selects the CLI of an attempt and is no option of the
// CLI, so it never conflicts with the connection, also for goose, whose
// option --provider does (Spec 093 "Keys").
func TestAgentRunGooseConnection(t *testing.T) {
	t.Parallel()
	step := agentRunStepOf("goose", ir.AgentRun{Connection: "anthropic-main", Model: "m", Prompt: "Review."})
	_, err := setUpStep(t, "goose", step, nil)
	require.NoError(t, err)
}

// A provider that agent.run does not drive runs as a text agent: what its
// CLI writes to stdout is the result of the step.
func TestAgentRunTextAgent(t *testing.T) {
	t.Parallel()
	if goruntime.GOOS == "windows" {
		t.Skip("the entry runs cat")
	}
	dag := &ir.DAG{Harnesses: ir.HarnessDefinitions{"reader": {Binary: "cat", PromptMode: ir.HarnessPromptModeStdin}}}
	step := agentRunStepOf("reader", ir.AgentRun{Prompt: "Review the notes."})
	exec, err := newHarness(newHarnessTestContext(t, dag, step), step)
	require.NoError(t, err)
	var stdout strings.Builder
	exec.SetStdout(&stdout)
	require.NoError(t, exec.Run(t.Context()))
	assert.Equal(t, "Review the notes.\n", stdout.String())
}

// textAgentRun runs step, an agent.run step whose providers are the shell
// scripts of scripts by name, in a run with opts, and returns its stdout,
// its stderr and the error of its run.
func textAgentRun(t *testing.T, step ir.Step, scripts map[string]string, opts ...runtime.ContextOption) (stdout, stderr string, err error) {
	t.Helper()
	if goruntime.GOOS == "windows" {
		t.Skip("the entries run sh")
	}
	dag := &ir.DAG{Name: "release", WorkingDir: t.TempDir(), Harnesses: ir.HarnessDefinitions{}}
	for name, script := range scripts {
		dag.Harnesses[name] = &ir.HarnessDefinition{Binary: "sh", PrefixArgs: []string{"-c", script, name}, PromptMode: ir.HarnessPromptModeStdin}
	}
	ctx := runtime.NewContext(t.Context(), dag, "run-1", "", opts...)
	ctx = runtime.WithEnv(ctx, runtime.NewEnv(ctx, step))
	exec, err := newHarness(ctx, step)
	require.NoError(t, err)
	var out, errOut strings.Builder
	exec.SetStdout(&out)
	exec.SetStderr(&errOut)
	err = exec.Run(ctx)
	return out.String(), errOut.String(), err
}

// echoArgs prints each of its arguments on a line, then its stdin.
const echoArgs = `printf '%s\n' "$@"; cat`

// A text agent gets the args of its attempt before the arguments that Dagu
// builds, and the stdin of the step after the prompt, a blank line apart. A
// failed attempt starts the next entry of fallback, with the args of the
// entry, after a line that names both providers (Spec 091, "Fallback").
func TestAgentRunFallback(t *testing.T) {
	t.Parallel()
	step := agentRunStepOf("broken", ir.AgentRun{
		Prompt: "Review the notes.", Stdin: "the diff", Args: []string{"--step"},
		Fallback: []ir.AgentRunFallback{{Provider: "echoer", Args: []string{"--entry"}}},
	})
	stdout, stderr, err := textAgentRun(t, step, map[string]string{"broken": "cat >/dev/null; exit 3", "echoer": echoArgs})
	require.NoError(t, err)
	assert.Equal(t, "--entry\nReview the notes.\n\nthe diff\n", stdout)
	assert.Contains(t, stderr, "agent: attempt 1/2 with broken failed; trying fallback 2/2 with echoer\n")

	// A CLI that exits with 0 ended its task, so a reply above the 64 MiB
	// that Dagu reads starts no entry.
	step = agentRunStepOf("flood", ir.AgentRun{Prompt: "Review the notes.", Fallback: []ir.AgentRunFallback{{Provider: "echoer"}}})
	_, stderr, err = textAgentRun(t, step, map[string]string{"flood": "cat >/dev/null; head -c 67108865 /dev/zero", "echoer": echoArgs})
	agentErr, ok := executor.AsAgentError(err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, reasonStdout, agentErr.Reason)
	assert.NotContains(t, stderr, "trying fallback")
}

// typist records each prompt that it gets in the folder $1, and replies as
// $2 says: in JSON to a correction for correct, in JSON at once for json,
// with nothing for empty, and in prose otherwise. The script is an argument
// of the CLI, which holds no secret of the run, so it spells its prose
// reply, which the secret case of TestAgentRunTypedReply takes as a secret,
// in two parts.
const typist = `n=$(ls "$1" | wc -l | tr -d ' '); cat > "$1/prompt.$n"
case "$2:$(cat "$1/prompt.$n")" in
  correct:*"was rejected"*|json:*) echo '{"verdict":"accept"}' ;;
  empty:*) ;;
  *) echo "The verdict $(printf is) accept." ;;
esac`

// A provider with no schema input gets the schema at the end of its prompt,
// and a reply that does not match it gets one correction, which holds the
// reply and not the task. An empty reply and one that holds a secret of the
// run get none, and neither does a text agent with an option that makes its
// CLI write JSON of its own form, whose reply is checked as it is. A reply
// that does not match fails the step with the reason of the check and starts
// no fallback attempt (Spec 091, "Typed result").
func TestAgentRunTypedReply(t *testing.T) {
	t.Parallel()
	const verdict = `{"verdict":"accept"}` + "\n"
	for name, tc := range map[string]struct {
		// scenario tells typist how to reply, and option is one more arg.
		scenario, option string
		opts             []runtime.ContextOption
		stdout, reason   string
		// typed tells whether the prompt asks for the format, and corrected
		// whether the reply gets a correction.
		typed, corrected bool
	}{
		"corrected": {scenario: "correct", stdout: verdict, typed: true, corrected: true},
		"prose":     {scenario: "prose", reason: "invalid_json", typed: true, corrected: true},
		"empty":     {scenario: "empty", reason: "no_result", typed: true},
		"secret": {scenario: "prose", reason: "invalid_json", typed: true,
			opts: []runtime.ContextOption{runtime.WithSecrets([]string{"VERDICT=verdict is accept"})}},
		"own JSON": {scenario: "json", option: "--output-format=json", stdout: verdict},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			prompts := t.TempDir()
			args := []string{prompts, tc.scenario}
			if tc.option != "" {
				args = append(args, tc.option)
			}
			step := agentRunStepOf("typist", ir.AgentRun{
				Prompt: "Review the notes.", Stdin: "the diff", Args: args,
				Fallback: []ir.AgentRunFallback{{Provider: "echoer"}},
			})
			step.OutputSchema = map[string]any{
				"type": "object", "additionalProperties": false, "required": []any{"verdict"},
				"properties": map[string]any{"verdict": map[string]any{"type": "string", "enum": []any{"accept", "reject"}}},
			}
			stdout, stderr, err := textAgentRun(t, step, map[string]string{"typist": typist, "echoer": echoArgs}, tc.opts...)
			assert.Equal(t, tc.stdout, stdout)
			assert.NotContains(t, stderr, "trying fallback")
			if tc.reason == "" {
				require.NoError(t, err)
			} else {
				agentErr, ok := executor.AsAgentError(err)
				require.True(t, ok, "%v", err)
				assert.Equal(t, tc.reason, agentErr.Reason)
				assert.Equal(t, 1, strings.Count(stderr, "agent: attempt ended error\n"))
			}

			task, err := os.ReadFile(filepath.Join(prompts, "prompt.0"))
			require.NoError(t, err)
			// The stdin follows the prompt, as in harness.run.
			if tc.typed {
				assert.True(t, strings.HasPrefix(string(task), "Review the notes.\n\n## Reply Format\n"), string(task))
				assert.True(t, strings.HasSuffix(string(task), "\n\nthe diff"), string(task))
			} else {
				assert.Equal(t, "Review the notes.\n\nthe diff", string(task))
			}
			if !tc.corrected {
				assert.NotContains(t, stderr, "does not match output_schema")
				assert.NoFileExists(t, filepath.Join(prompts, "prompt.1"))
				return
			}
			assert.Contains(t, stderr, "agent: the reply of typist does not match output_schema")
			correction, err := os.ReadFile(filepath.Join(prompts, "prompt.1"))
			require.NoError(t, err)
			assert.Contains(t, string(correction), "The verdict is accept.")
			assert.NotContains(t, string(correction), "Review the notes.")
		})
	}
}

// workerLogs stands in for the log stream of a run on a worker to its
// coordinator.
type workerLogs struct{}

func (workerLogs) NewStepWriter(context.Context, string, int) io.WriteCloser {
	return nopWriteCloser{io.Discard}
}

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }

// An agent.run step fails before its CLI starts on a worker whose
// coordinator does not state that it runs agent.run there, whatever the
// worker's ID (Spec 091), and sets up on one whose coordinator does; and
// when its resolved prompt or system text holds a secret of the run, since
// the arguments of the CLI hold no secret (Spec 091).
func TestAgentRunClaudeRefused(t *testing.T) {
	t.Parallel()
	step := agentRunStep(ir.AgentRun{Connection: "anthropic-main", Model: "m", Prompt: "Review ${PATCH}."})
	_, err := setUpStep(t, "claude", step, nil, runtime.WithWorkerID("local"), runtime.WithLogWriterFactory(workerLogs{}))
	require.ErrorIs(t, err, runtime.ErrAgentRunWithoutCoordinator)
	require.EqualError(t, err, `step "review": the coordinator that sent this run does not run agent.run on a worker; upgrade the coordinator`)
	_, err = setUpStep(t, "claude", step, nil, runtime.WithWorkerID("local"), runtime.WithLogWriterFactory(workerLogs{}),
		runtime.WithAgentRunOnWorker(true))
	require.NoError(t, err)

	run, err := setUpStep(t, "claude", step, nil, runtime.WithEnvVars("PATCH=1 s3cr3t-value"), runtime.WithSecrets([]string{"TOKEN=s3cr3t-value"}))
	require.NoError(t, err)
	err = run.exec.Run(run.ctx)
	require.EqualError(t, err, "agent.run: the prompt holds the value of a secret of the run, which never goes in the arguments of the CLI")
	assert.NoFileExists(t, filepath.Join(run.out, "args"), "the CLI did not start")

	// A shell pattern passes as written, so it cannot hold a secret either.
	shell := agentRunStep(ir.AgentRun{Connection: "anthropic-main", Model: "m", Prompt: "Review.", CLI: &ir.AgentCLIConfig{
		Builtin: &ir.BuiltinTools{Shell: &ir.BuiltinShell{Allow: []string{"git diff *"}, Deny: []string{"git push s3cr3t-value"}}},
	}})
	run, err = setUpStep(t, "claude", shell, nil, runtime.WithSecrets([]string{"TOKEN=s3cr3t-value"}))
	require.NoError(t, err)
	err = run.exec.Run(run.ctx)
	require.EqualError(t, err, "agent.run: the tools.builtin.shell.deny[0] holds the value of a secret of the run, which never goes in the arguments of the CLI")
	assert.NoFileExists(t, filepath.Join(run.out, "args"), "the CLI did not start")

	// The record and the allow rules hold the tool and DAG names, so the
	// name that a tool DAG declares cannot hold a secret either.
	tools := agentRunStep(ir.AgentRun{Connection: "anthropic-main", Model: "m", Prompt: "Review.", CLI: &ir.AgentCLIConfig{
		Tools: []ir.ToolEntry{{Kind: ir.ToolEntryDAG, Name: "lookup", DAG: "lookup"}},
	}})
	run, err = setUpStep(t, "claude", tools, nil, runtime.WithSecrets([]string{"TOKEN=s3cr3t-value"}),
		runtime.WithDAGLoader(toolDAGs{"lookup": {Name: "dag-s3cr3t-value", YamlData: []byte("steps:\n  - run: echo\n")}}))
	require.NoError(t, err)
	err = run.exec.Run(run.ctx)
	require.EqualError(t, err, "agent.run: a tool or DAG name of with.dags[0] holds the value of a secret of the run, which Dagu never records or passes to the CLI")
	assert.NoFileExists(t, filepath.Join(run.out, "args"), "the CLI did not start")

	// The tool name that Dagu derives from the entry name is checked too.
	tools = agentRunStep(ir.AgentRun{Connection: "anthropic-main", Model: "m", Prompt: "Review.", CLI: &ir.AgentCLIConfig{
		Tools: []ir.ToolEntry{{Kind: ir.ToolEntryDAG, Name: "ops.lookup", DAG: "lookup"}},
	}})
	run, err = setUpStep(t, "claude", tools, nil, runtime.WithSecrets([]string{"TOKEN=ops_lookup"}),
		runtime.WithDAGLoader(toolDAGs{"lookup": {Name: "lookup", YamlData: []byte("steps:\n  - run: echo\n")}}))
	require.NoError(t, err)
	err = run.exec.Run(run.ctx)
	require.EqualError(t, err, "agent.run: a tool or DAG name of with.dags[0] holds the value of a secret of the run, which Dagu never records or passes to the CLI")
	assert.NoFileExists(t, filepath.Join(run.out, "args"), "the CLI did not start")

	// The bridge serves the description of each tool to the CLI, so it
	// cannot hold a secret either.
	tools = agentRunStep(ir.AgentRun{Connection: "anthropic-main", Model: "m", Prompt: "Review.", CLI: &ir.AgentCLIConfig{
		Tools: []ir.ToolEntry{{Kind: ir.ToolEntryDAG, Name: "lookup", DAG: "lookup"}},
	}})
	run, err = setUpStep(t, "claude", tools, nil, runtime.WithSecrets([]string{"TOKEN=s3cr3t-value"}),
		runtime.WithDAGLoader(toolDAGs{"lookup": {Name: "lookup", Description: "Looks up s3cr3t-value.", YamlData: []byte("steps:\n  - run: echo\n")}}))
	require.NoError(t, err)
	err = run.exec.Run(run.ctx)
	require.EqualError(t, err, `agent.run: the description or input schema of the tool "lookup" holds the value of a secret of the run, which Dagu never passes to the CLI`)
	assert.NoFileExists(t, filepath.Join(run.out, "args"), "the CLI did not start")

	// An input that the entry leaves to the agent joins the served schema,
	// with its default and its from_ai description, so neither can hold a
	// secret.
	for name, entry := range map[string]ir.ToolEntry{
		"default": {Kind: ir.ToolEntryDAG, Name: "lookup", DAG: "lookup"},
		"from_ai description": {Kind: ir.ToolEntryDAG, Name: "lookup", DAG: "lookup",
			Params: map[string]ir.ToolParam{"QUERY": {FromAI: true, Description: "Ask for s3cr3t-value."}}},
	} {
		def := ir.ParamDef{Name: "QUERY", Type: ir.ParamDefTypeString}
		if name == "default" {
			def.Default = "s3cr3t-value"
		}
		tools = agentRunStep(ir.AgentRun{Connection: "anthropic-main", Model: "m", Prompt: "Review.", CLI: &ir.AgentCLIConfig{
			Tools: []ir.ToolEntry{entry},
		}})
		run, err = setUpStep(t, "claude", tools, nil, runtime.WithSecrets([]string{"TOKEN=s3cr3t-value"}),
			runtime.WithDAGLoader(toolDAGs{"lookup": {Name: "lookup", ParamDefs: []ir.ParamDef{def}, YamlData: []byte("steps:\n  - run: echo\n")}}))
		require.NoError(t, err, name)
		err = run.exec.Run(run.ctx)
		require.EqualError(t, err, `agent.run: the description or input schema of the tool "lookup" holds the value of a secret of the run, which Dagu never passes to the CLI`, name)
		assert.NoFileExists(t, filepath.Join(run.out, "args"), "the CLI did not start: %s", name)
	}
}

// The stdin, the args of the step and of each entry of fallback, and the
// model of each entry go to a CLI, so none of them can hold a secret of the
// run, and no CLI starts (Spec 091, "Arguments").
func TestAgentRunClaudeInputSecrets(t *testing.T) {
	t.Parallel()
	for field, change := range map[string]func(*ir.AgentRun){
		"stdin":               func(run *ir.AgentRun) { run.Stdin = "Patch ${PATCH}." },
		"args[0]":             func(run *ir.AgentRun) { run.Args = []string{"--name=${PATCH}"} },
		"fallback[0].args[1]": func(run *ir.AgentRun) { run.Fallback[0].Args = []string{"-v", "${PATCH}"} },
		"fallback[0].model":   func(run *ir.AgentRun) { run.Fallback[0].Model = "s3cr3t-value" },
	} {
		t.Run(field, func(t *testing.T) {
			t.Parallel()
			run := ir.AgentRun{Connection: "anthropic-main", Model: "m", Prompt: "Review.",
				Fallback: []ir.AgentRunFallback{{Provider: "claude", Connection: "anthropic-main", Model: "m"}}}
			change(&run)
			cli, err := setUpStep(t, "claude", agentRunStep(run), nil,
				runtime.WithEnvVars("PATCH=1 s3cr3t-value"), runtime.WithSecrets([]string{"TOKEN=s3cr3t-value"}))
			require.NoError(t, err)
			err = cli.exec.Run(cli.ctx)
			require.EqualError(t, err, "agent.run: the "+field+" holds the value of a secret of the run, which never goes in the arguments of the CLI")
			assert.NoFileExists(t, filepath.Join(cli.out, "args"), "no CLI started")
		})
	}
}

// An attempt of a driven CLI that fails with auth_required, or whose agent
// never reached its tool bridge, starts the next entry of fallback. One whose
// agent ended its task with success and that then fails the check of its
// result or the save of its stream starts none, since a new attempt would
// repeat the task, and neither does a stop or a timeout of the step (Spec
// 091, "Fallback"). The entry runs the same fake CLI, which ends as the
// first attempt did.
func TestAgentRunClaudeFallback(t *testing.T) {
	t.Parallel()
	const success = `{"type":"result","subtype":"success","is_error":false,"result":"done"}`
	for name, tc := range map[string]struct {
		// tools gives the step a DAG tool, and so a tool bridge, schema an
		// output_schema, and saveFails a stream that the coordinator does
		// not keep.
		tools, schema, saveFails bool
		// stream and exit end the CLI, unless end ends the step first.
		stream, exit string
		end          func(run *cliRun, cancel context.CancelFunc) error
		// reason is the reason of the failure, or "" to leave it unchecked.
		reason   string
		fallback bool
	}{
		"auth_required": {
			stream: `{"type":"result","subtype":"success","is_error":true,"api_error_status":401}`, exit: "1",
			reason: "auth_required", fallback: true,
		},
		"bridge_unavailable": {
			tools: true, stream: `{"type":"system","subtype":"init","mcp_servers":[]}` + "\n" + success, exit: "0",
			reason: "bridge_unavailable", fallback: true,
		},
		"result check": {
			schema: true, stream: `{"type":"result","subtype":"success","is_error":false,"structured_output":{"verdict":"maybe"}}`, exit: "0",
			reason: "schema_mismatch",
		},
		"stream save": {saveFails: true, stream: success, exit: "0", reason: reasonStdout},
		"stop":        {end: func(run *cliRun, _ context.CancelFunc) error { return run.exec.Kill(syscall.SIGTERM) }},
		// A timeout of the step ends its context.
		"timeout": {end: func(_ *cliRun, cancel context.CancelFunc) error { cancel(); return nil }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			step := agentRunStep(ir.AgentRun{Connection: "anthropic-main", Model: "claude-sonnet-4-6", Prompt: "Review.",
				Fallback: []ir.AgentRunFallback{{Provider: "claude", Connection: "anthropic-main", Model: "claude-sonnet-4-6"}}})
			var opts []runtime.ContextOption
			if tc.tools {
				step.AgentRun.CLI = &ir.AgentCLIConfig{Tools: []ir.ToolEntry{{Kind: ir.ToolEntryDAG, Name: "lookup", DAG: "lookup"}}}
				opts = append(opts, runtime.WithDAGLoader(toolDAGs{"lookup": {Name: "lookup", YamlData: []byte("steps:\n  - run: echo\n")}}))
			}
			if tc.schema {
				step.OutputSchema = map[string]any{
					"type": "object", "additionalProperties": false, "required": []any{"verdict"},
					"properties": map[string]any{"verdict": map[string]any{"type": "string", "enum": []any{"accept", "reject"}}},
				}
			}
			run, err := setUpStep(t, "claude", step, nil, opts...)
			require.NoError(t, err)
			ctx, cancel := context.WithCancel(run.ctx)
			defer cancel()
			if tc.saveFails {
				run.exec.(executor.StdoutLogAware).SetStdoutLog(filepath.Join(t.TempDir(), "review.out"))
				rCtx := runtime.GetDAGContext(ctx)
				rCtx.LogWriterFactory = streamLogs{err: errors.New("coordinator unavailable"), records: make(chan string, 2)}
				ctx = runtime.WithDAGContext(ctx, rCtx)
			}
			_, done := run.start(t, ctx)
			if tc.end != nil {
				require.NoError(t, tc.end(run, cancel))
				// An attempt that starts after the end exits at once.
				run.exit(t, "1")
			} else {
				run.finish(t, tc.stream, tc.exit)
			}

			err = <-done
			require.Error(t, err)
			if tc.reason != "" {
				agentErr, ok := executor.AsAgentError(err)
				require.True(t, ok, "%v", err)
				assert.Equal(t, tc.reason, agentErr.Reason)
			}
			stderr := run.stderr.String()
			if !tc.fallback {
				assert.NotContains(t, stderr, "trying fallback")
				return
			}
			assert.Contains(t, stderr, "agent: attempt 1/2 with claude failed; trying fallback 2/2 with claude\n")
			assert.Equal(t, 2, strings.Count(stderr, "agent: attempt ended "), stderr)
		})
	}
}

// The bridge serves the input schema of each tool to the CLI, so a schema
// that holds a secret refuses the catalog, also when the name and the
// description of the tool are clean.
func TestCheckServedToolsSchema(t *testing.T) {
	t.Parallel()
	tool := func(def string) llm.Tool {
		return llm.Tool{Type: "function", Function: llm.ToolFunction{
			Name:        "lookup",
			Description: "Looks up a record.",
			Parameters: map[string]any{"type": "object", "properties": map[string]any{
				"key": map[string]any{"type": "string", "default": def},
			}},
		}}
	}
	secrets := []string{"s3cr3t-value"}
	require.NoError(t, checkServedTools([]llm.Tool{tool("plain")}, secrets))
	require.EqualError(t, checkServedTools([]llm.Tool{tool("s3cr3t-value")}, secrets),
		`agent.run: the description or input schema of the tool "lookup" holds the value of a secret of the run, which Dagu never passes to the CLI`)
}

// Each attempt's stream ends with a line end in the stream file, also after a
// masked secret that has one itself.
func TestSaveStream(t *testing.T) {
	t.Parallel()
	stdoutLog := filepath.Join(t.TempDir(), "review.out")
	masker := masking.NewValueMasker([]string{"s3cr3t\n"})
	for _, stream := range []string{"{\"type\":\"system\"}\nlast s3cr3t", "{\"type\":\"result\"}\n"} {
		spool, err := os.CreateTemp(t.TempDir(), "spool")
		require.NoError(t, err)
		_, err = spool.WriteString(stream)
		require.NoError(t, err)
		require.NoError(t, saveStream(context.Background(), "review", stdoutLog, spool, masker))
		_ = spool.Close()
	}
	data, err := os.ReadFile(stdoutLog + agentStreamSuffix)
	require.NoError(t, err)
	assert.NotContains(t, string(data), "s3cr3t")
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	require.Len(t, lines, 3, "%q", data)
	assert.Equal(t, `{"type":"result"}`, lines[2], "the next attempt starts a new record")
}

// streamLogs stands in for the log stream of a run on a worker to a
// coordinator that keeps the stream file of each agent.run step. It records
// each record that it gets, and fails each save with err when it is set.
type streamLogs struct {
	workerLogs
	err     error
	records chan string
}

func (s streamLogs) SaveAgentStream(_ context.Context, step string, record io.Reader) error {
	data, err := io.ReadAll(record)
	if err != nil {
		return err
	}
	s.records <- step + ": " + string(data)
	return s.err
}

// When the logs of the run go to a coordinator, as on a worker, the stream of
// an attempt goes there too, masked, as one record of the stream file of the
// step, also for a failed execution, and no file of this host keeps it. A
// stream that the coordinator does not keep fails an otherwise successful
// attempt with the reason stdout, as in a local run, also when the
// coordinator keeps no stream file at all. The attempt gets the logs of a
// worker after its setup. TestRemoteReporterSavesAgentStream covers the
// factory of a worker.
func TestAgentRunWorkerStream(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		logs runtime.LogWriterFactory
		// failed makes the CLI report a failed execution and exit with 1.
		failed bool
		// reason is the reason of the failed attempt, or "" for success.
		reason string
	}{
		{name: "Saved", logs: streamLogs{records: make(chan string, 1)}},
		{name: "CLIFailed", logs: streamLogs{records: make(chan string, 1)}, failed: true, reason: "error_during_execution"},
		{name: "SaveFailed", logs: streamLogs{err: errors.New("coordinator unavailable"), records: make(chan string, 1)}, reason: reasonStdout},
		{name: "NoStreamFile", logs: workerLogs{}, reason: reasonStdout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stdoutLog := filepath.Join(t.TempDir(), "review.out")
			run := newAgentRun(t, ir.AgentRun{Connection: "anthropic-main", Model: "claude-sonnet-4-6", Prompt: "Review."}, nil)
			run.exec.(executor.StdoutLogAware).SetStdoutLog(stdoutLog)
			rCtx := runtime.GetDAGContext(run.ctx)
			rCtx.LogWriterFactory = tc.logs
			env, done := run.start(t, runtime.WithDAGContext(run.ctx, rCtx))

			secret := env["ANTHROPIC_API_KEY"]
			result, code := `{"type":"result","subtype":"success","is_error":false,"result":"Looks good."}`, "0"
			if tc.failed {
				result, code = `{"type":"result","subtype":"error_during_execution","is_error":true,"result":"Looks good."}`, "1"
			}
			run.finish(t, `{"type":"system","subtype":"init","apiKeySource":"`+secret+`"}
`+result, code)
			err := <-done
			assert.NoFileExists(t, stdoutLog+agentStreamSuffix, "no file of this host keeps the stream")
			if logs, ok := tc.logs.(streamLogs); ok {
				// The attempt saves its stream before it ends.
				var record string
				select {
				case record = <-logs.records:
				default:
					require.FailNow(t, "the coordinator got no record")
				}
				assert.True(t, strings.HasPrefix(record, `review: {"type":"system"`), record)
				assert.Contains(t, record, `"result":"Looks good."`)
				assert.True(t, strings.HasSuffix(record, "\n"), "the record ends its last line")
				assert.NotContains(t, record, secret)
			}
			if tc.reason == "" {
				require.NoError(t, err)
				assert.Equal(t, "Looks good.\n", run.stdout.String())
				return
			}
			agentErr, ok := executor.AsAgentError(err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, tc.reason, agentErr.Reason)
			assert.Empty(t, run.stdout.String(), "a failed attempt publishes no result")
		})
	}
}
