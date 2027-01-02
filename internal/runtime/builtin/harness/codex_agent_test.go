// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/internal/cmn/cmdutil"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	"github.com/dagucloud/dagu/v3/internal/runtime/executor"
	"github.com/dagucloud/dagu/v3/internal/runtime/modelusage"
)

// codexBridgeAuthVar names the variable from which codex reads the secret of
// the tool bridge (Spec 091, "Tool bridge of codex").
const codexBridgeAuthVar = "TOOL_BRIDGE_AUTH"

// newCodexAgentRun prepares an agent.run step of the fake codex with run.
func newCodexAgentRun(t *testing.T, run ir.AgentRun, allowedModels []string) *cliRun {
	t.Helper()
	cli, err := setUpStep(t, "codex", agentRunStepOf("codex", run), allowedModels)
	require.NoError(t, err)
	return cli
}

// An attempt runs codex exec on the relay of its attempt with the settings of
// Spec 091 in the config profile of its CODEX_HOME and the prompt on stdin. The last agent
// message is the stdout of the step, the stream goes to the file next to the
// stdout log, the step publishes the MCP tool calls, and the step records
// the token counts of the turn.
func TestAgentRunCodex(t *testing.T) {
	t.Parallel()
	stdoutLog := filepath.Join(t.TempDir(), "review.out")
	run := newCodexAgentRun(t, ir.AgentRun{
		Connection: "anthropic-main", Model: "gpt-5", Effort: "high",
		Prompt: "-p Review.", System: "Be \"brief\".\n\tNo\x01 nits.",
	}, nil)
	run.exec.(executor.StdoutLogAware).SetStdoutLog(stdoutLog)
	meter := modelusage.NewMeter(nil)
	env, done := run.start(t, modelusage.WithMeter(run.ctx, meter))

	args := run.file(t, "args")
	argv := strings.Split(strings.TrimSuffix(args, "\n"), "\n")
	assert.Equal(t, []string{
		"exec", "--json", "--ephemeral", "--skip-git-repo-check", "--strict-config", "--profile", "dagu",
		"--cd", argv[8],
		"--model", "gpt-5",
		"--", "-",
	}, argv)
	assert.Contains(t, codexConfigOf(t, env), `model_reasoning_effort="high"`)
	profile := codexProfileOf(t, env)
	catalog := codexCatalogSetting.FindString(profile)
	require.NotEmpty(t, catalog, profile)
	assert.Equal(t, strings.Join([]string{
		catalog,
		`web_search="disabled"`,
		`project_doc_max_bytes=0`,
		`check_for_update_on_startup=false`,
		`features.view_image=false`,
		`features.goals=false`,
		`features.sleep_tool=false`,
		`features.plugins=false`,
		`features.statsig_gates=false`,
		`features.apps=false`,
		`features.image_generation=false`,
		`agents.enabled=false`,
		`tools.experimental_request_user_input.enabled=false`,
		`skills.include_instructions=false`,
		`skills.bundled.enabled=false`,
		`analytics.enabled=false`,
		`feedback.enabled=false`,
		`otel.metrics_exporter="none"`,
		`history.persistence="none"`,
		`project_root_markers=[]`,
		`approval_policy="never"`,
		`default_permissions="dagu"`,
		`permissions.dagu.filesystem={":root"="deny"}`,
		`model_reasoning_effort="high"`,
		// The system text is one TOML string, also with a quote, a line end
		// and a control character.
		`developer_instructions="Be \"brief\".\n\tNo\u0001 nits."`,
	}, "\n")+"\n", profile)
	assert.Equal(t, "-p Review.", run.file(t, "stdin"), "the prompt is the whole stdin, which ends")
	secret := env["MODEL_RELAY_API_KEY"]
	assert.NotContains(t, args, secret)
	assert.Equal(t, "config.toml\ndagu.config.toml\n", run.file(t, "config"), "CODEX_HOME holds no login and no other config")
	assert.Equal(t, env["CODEX_HOME"], env["HOME"], "HOME is the folder of the attempt")
	// A step with no built-in tool runs the CLI in an empty folder of the
	// attempt, which --cd names (Spec 091, "Working directory").
	workDir := strings.TrimSpace(run.file(t, "pwd"))
	assert.True(t, strings.HasPrefix(filepath.Base(workDir), "dagu-codex-work-"), workDir)
	assert.Equal(t, filepath.Base(workDir), filepath.Base(argv[8]))

	run.finish(t, `{"type":"thread.started","thread_id":"t-1"}
{"type":"item.completed","item":{"id":"item_0","type":"error","message":"Model metadata for gpt-5 not found."}}
{"type":"turn.started"}
{"type":"item.started","item":{"id":"item_1","type":"mcp_tool_call","server":"codex","tool":"list_mcp_resources","status":"in_progress"}}
{"type":"item.completed","item":{"id":"item_1","type":"mcp_tool_call","server":"codex","tool":"list_mcp_resources","status":"completed"}}
{"type":"item.completed","item":{"id":"item_2","type":"agent_message","text":"`+secret+`"}}
{"type":"item.completed","item":{"id":"item_3","type":"agent_message","text":"Looks good."}}
{"type":"turn.completed","usage":{"input_tokens":88,"cached_input_tokens":8,"cache_write_input_tokens":2,"output_tokens":56,"reasoning_output_tokens":6}}`, "0")
	require.NoError(t, <-done)
	assert.Equal(t, "Looks good.\n", run.stdout.String(), "the last agent message is the text result")
	assert.NoDirExists(t, workDir, "the folder ends with the attempt")
	assert.Equal(t, map[string]any{"tool_calls": []string{"codex/list_mcp_resources"}}, run.exec.(executor.OutputsProvider).GetOutputs())
	stream, err := os.ReadFile(stdoutLog + ".stream.jsonl")
	require.NoError(t, err)
	assert.Contains(t, string(stream), `"type":"turn.completed"`)
	assert.NotContains(t, string(stream), secret)
	assert.Equal(t, &ir.StepModelUsage{Models: []ir.ModelUsage{{
		Provider: "codex", Model: "gpt-5", Calls: 1,
		InputTokens: 88, CachedInputTokens: 8, CacheWriteTokens: 2, OutputTokens: 56, ReasoningTokens: 6,
	}}}, meter.Snapshot())
}

// An attempt of codex that does not end with an agent message of a completed
// turn fails with the kind error, or with the kind and reason of the relay of
// the attempt when the gateway failed its latest request. auth_required gives
// the exit code 77 (Spec 091, "Detection with codex").
func TestAgentRunCodexFailure(t *testing.T) {
	t.Parallel()
	const failed = `{"type":"turn.started"}` + "\n" +
		`{"type":"turn.failed","error":{"message":"unexpected status 401 Unauthorized"}}`
	for name, tc := range map[string]struct {
		stream, exit string
		// status, when set, is the status of the provider's answer to a
		// request through the relay.
		status   int
		kind     ir.AgentFailureKind
		reason   string
		exitCode int
	}{
		"turn failed": {
			stream: `{"type":"turn.failed","error":{"message":"stream disconnected before completion"}}`, exit: "1",
			kind: ir.AgentKindError, reason: "turn_failed", exitCode: 1,
		},
		"failed start": {exit: "1", kind: ir.AgentKindError, reason: "exit", exitCode: 1},
		"no message": {
			stream: `{"type":"turn.started"}` + "\n" + `{"type":"turn.completed","usage":{"input_tokens":1}}`, exit: "0",
			kind: ir.AgentKindError, reason: "no_result", exitCode: 1,
		},
		"key rejected": {
			stream: failed, exit: "1", status: http.StatusUnauthorized,
			kind: ir.AgentKindAuthRequired, reason: "key_rejected", exitCode: 77,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run := newCodexAgentRun(t, ir.AgentRun{Connection: "anthropic-main", Model: "gpt-5", Prompt: "Review."}, nil)
			env, done := run.start(t, run.ctx)
			if tc.status != 0 {
				run.status.Store(int32(tc.status))
				resp := respond(t, codexRelayOf(t, env), env["MODEL_RELAY_API_KEY"], "gpt-5")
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
			assert.Contains(t, run.stderr.String(), "agent: attempt ended "+string(tc.kind)+"\n")
			assert.Empty(t, run.stdout.String())
			assert.Nil(t, run.exec.(executor.OutputsProvider).GetOutputs())
		})
	}
}

// On a model connection, the relay reads the usage of each answer, under the
// connection's preset and the model that the answer names, and what codex
// reports of the same calls does not count again.
func TestAgentRunCodexRelayUsage(t *testing.T) {
	t.Parallel()
	run := newCodexAgentRun(t, ir.AgentRun{Connection: "anthropic-main", Model: "gpt-5", Prompt: "Review."}, nil)
	answer := `{"model":"gpt-5-2025-08-07","usage":{"input_tokens":30,"output_tokens":4,"total_tokens":34}}`
	run.answer.Store(&answer)
	meter := modelusage.NewMeter(nil)
	env, done := run.start(t, modelusage.WithMeter(run.ctx, meter))

	resp := respond(t, codexRelayOf(t, env), env["MODEL_RELAY_API_KEY"], "gpt-5")
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	run.finish(t, `{"type":"turn.started"}
{"type":"item.completed","item":{"id":"item_0","type":"agent_message","text":"Looks good."}}
{"type":"turn.completed","usage":{"input_tokens":88,"output_tokens":56}}`, "0")
	require.NoError(t, <-done)
	assert.Equal(t, &ir.StepModelUsage{Models: []ir.ModelUsage{{
		Provider: "custom", Model: "gpt-5-2025-08-07", Calls: 1, InputTokens: 30, OutputTokens: 4,
	}}}, meter.Snapshot())
}

// A stop of the step after a turn of codex completed still records the
// token counts of that turn, and the attempt ends interrupted.
func TestAgentRunCodexStopKeepsUsage(t *testing.T) {
	t.Parallel()
	run := newCodexAgentRun(t, ir.AgentRun{Connection: "anthropic-main", Model: "gpt-5", Prompt: "Review."}, nil)
	require.NoError(t, os.WriteFile(filepath.Join(run.out, "init"),
		[]byte(`{"type":"turn.completed","usage":{"input_tokens":11,"output_tokens":7}}`+"\n"), 0o600))
	meter := modelusage.NewMeter(nil)
	ctx, cancel := context.WithCancel(modelusage.WithMeter(run.ctx, meter))
	_, done := run.start(t, ctx)
	require.Eventually(t, func() bool {
		_, err := os.Stat(filepath.Join(run.out, "init.done"))
		return err == nil
	}, 10*time.Second, 20*time.Millisecond, "the CLI printed the turn")
	cancel()

	agentErr, ok := executor.AsAgentError(<-done)
	require.True(t, ok)
	assert.Equal(t, reasonInterrupted, agentErr.Reason)
	assert.Equal(t, &ir.StepModelUsage{Models: []ir.ModelUsage{{
		Provider: "codex", Model: "gpt-5", Calls: 1, InputTokens: 11, OutputTokens: 7,
	}}}, meter.Snapshot())
}

// newCodexBridgeRun prepares an agent.run step of the fake codex with
// max_tool_calls and timeout, in a run whose environment already has the
// variable of the bridge secret. Its DAG tool lookup fixes its input TICKET,
// and each of names is one more DAG tool of a DAG of that name.
func newCodexBridgeRun(t *testing.T, maxToolCalls int, timeout time.Duration, names ...string) *cliRun {
	t.Helper()
	tools := []ir.ToolEntry{{Kind: ir.ToolEntryDAG, Name: "lookup", DAG: "lookup",
		Params: map[string]ir.ToolParam{"TICKET": {Value: "t-42"}}}}
	dags := toolDAGs{"lookup": {Name: "lookup", Description: "Look up a ticket",
		ParamDefs: []ir.ParamDef{{Name: "TICKET", Type: ir.ParamDefTypeString}},
		YamlData:  []byte("name: lookup\nparams: [TICKET]\nsteps:\n  - run: echo $TICKET\n")}}
	for _, name := range names {
		tools = append(tools, ir.ToolEntry{Kind: ir.ToolEntryDAG, Name: name, DAG: name})
		dags[name] = &ir.DAG{Name: name, YamlData: []byte("steps:\n  - run: echo\n")}
	}
	step := agentRunStepOf("codex", ir.AgentRun{
		Connection: "anthropic-main", Model: "gpt-5", Prompt: "Review.", System: "Be brief.", MaxToolCalls: maxToolCalls,
		CLI: &ir.AgentCLIConfig{Tools: tools},
	})
	step.Timeout = timeout
	cli, err := setUpStep(t, "codex", step, nil,
		runtime.WithEnvVars(codexBridgeAuthVar+"=stale"),
		runtime.WithDAGLoader(dags),
		runtime.WithRootDAGRun(ir.NewDAGRunRef("release", "run-1")))
	require.NoError(t, err)
	return cli
}

// codexCatalogSetting matches the setting of the model catalog of an
// attempt, a file that the attempt writes.
var codexCatalogSetting = regexp.MustCompile(`(?m)^model_catalog_json=".+"$`)

// codexProfileOf returns the config profile of the attempt in the
// CODEX_HOME of env, which the attempt keeps while its CLI runs.
func codexProfileOf(t *testing.T, env map[string]string) string {
	t.Helper()
	profile, err := os.ReadFile(filepath.Join(env["CODEX_HOME"], "dagu.config.toml")) //nolint:gosec // the test's own folder
	require.NoError(t, err)
	return string(profile)
}

// codexBridgeServer matches the setting of the server of the tool bridge,
// and gives its URL and the time limit of a call.
var codexBridgeServer = regexp.MustCompile(`^mcp_servers\.dagu=\{url="(http://127\.0\.0\.1:[0-9]+/mcp)",bearer_token_env_var="TOOL_BRIDGE_AUTH",required=true,default_tools_approval_mode="approve",tool_timeout_sec=([0-9]+)\}$`)

// bridgeOfCodex returns the URL of the tool bridge in the config profile of
// the attempt in the CODEX_HOME of env, after the fixed settings and before
// the system text, with callTimeout, the time limit of a call in seconds.
func bridgeOfCodex(t *testing.T, env map[string]string, callTimeout string) string {
	t.Helper()
	settings := strings.Split(strings.TrimSuffix(codexProfileOf(t, env), "\n"), "\n")
	require.GreaterOrEqual(t, len(settings), 3)
	tail := settings[len(settings)-3:]
	match := codexBridgeServer.FindStringSubmatch(tail[1])
	require.NotNil(t, match, "the server of the bridge in %q", tail)
	assert.Equal(t, callTimeout, match[2], "the time limit of a call")
	assert.Equal(t, []string{`permissions.dagu.filesystem={":root"="deny"}`, tail[1], `developer_instructions="Be brief."`}, tail)
	return match[1]
}

// connectCodexBridge opens an MCP session with the bridge at url and the
// secret in env, as the CLI does.
func connectCodexBridge(t *testing.T, ctx context.Context, url string, env map[string]string) *mcpsdk.ClientSession {
	t.Helper()
	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "codex-mcp-client", Version: "v0"}, nil)
	session, err := client.Connect(ctx, &mcpsdk.StreamableClientTransport{
		Endpoint: url, HTTPClient: &http.Client{Transport: bearerTransport{token: env[codexBridgeAuthVar]}},
		DisableStandaloneSSE: true, MaxRetries: -1,
	}, nil)
	require.NoError(t, err)
	return session
}

// An attempt of a step with dags gives codex the tool bridge as the MCP
// server dagu of its config, required and with each call approved, and the
// secret of the attempt in a variable, never in an argument. A step with no
// timeout gives a call the ceiling of one year. A call through the bridge
// runs the DAG as a child run, and a call over max_tool_calls gets an error
// result. tool_calls lists each call that the bridge admitted, also one that
// the stream dropped, and each other MCP tool call of the stream as
// <server>/<tool>. The record holds the catalog and the child run. The
// bridge ends with the attempt (Spec 091, "Tool bridge", "The provider
// codex").
func TestAgentRunCodexToolBridge(t *testing.T) {
	t.Parallel()
	stdoutLog := filepath.Join(t.TempDir(), "review.out")
	run := newCodexBridgeRun(t, 1, 0)
	run.exec.(executor.StdoutLogAware).SetStdoutLog(stdoutLog)
	runs := toolRuns{params: make(chan string, 1)}
	env, done := run.start(t, executor.WithSubWorkflowRunner(run.ctx, runs))

	url := bridgeOfCodex(t, env, "31536000")
	secret := env[codexBridgeAuthVar]
	require.Len(t, secret, 43, "32 random bytes, in place of the variable of the run")
	assert.NotContains(t, run.file(t, "args"), secret, "the secret is in no argument")
	assert.NotContains(t, codexProfileOf(t, env), secret, "the secret is in no file")
	run.maskMu.Lock()
	assert.Contains(t, run.masked, secret, "the step's logs mask the secret")
	run.maskMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	session := connectCodexBridge(t, ctx, url, env)
	result, err := session.CallTool(ctx, &mcpsdk.CallToolParams{Name: "lookup"})
	require.NoError(t, err)
	assert.False(t, result.IsError)
	assert.JSONEq(t, `{"answer":"42"}`, result.Content[0].(*mcpsdk.TextContent).Text)
	assert.Equal(t, `{"TICKET":"t-42"}`, <-runs.params)
	result, err = session.CallTool(ctx, &mcpsdk.CallToolParams{Name: "lookup"})
	require.NoError(t, err)
	assert.True(t, result.IsError)
	assert.Equal(t, "tool call refused: the attempt reached the limit of 1 tool calls", result.Content[0].(*mcpsdk.TextContent).Text)
	_ = session.Close()

	// The stream dropped the item of the first call.
	run.finish(t, `{"type":"thread.started","thread_id":"t-1"}
{"type":"turn.started"}
{"type":"item.started","item":{"id":"item_0","type":"mcp_tool_call","server":"codex","tool":"list_mcp_resources","status":"in_progress"}}
{"type":"item.started","item":{"id":"item_1","type":"mcp_tool_call","server":"dagu","tool":"lookup","arguments":{"key":"`+secret+`"},"status":"in_progress"}}
{"type":"item.completed","item":{"id":"item_1","type":"mcp_tool_call","server":"dagu","tool":"lookup","arguments":{"key":"`+secret+`"},"status":"failed"}}
{"type":"item.completed","item":{"id":"item_2","type":"agent_message","text":"done"}}
{"type":"turn.completed","usage":{"input_tokens":3,"output_tokens":2}}`, "0")
	require.NoError(t, <-done)
	assert.Equal(t, "done\n", run.stdout.String())
	assert.Equal(t, map[string]any{"tool_calls": []string{"codex/list_mcp_resources", "lookup", "lookup"}}, run.exec.(executor.OutputsProvider).GetOutputs())
	tools := run.exec.(executor.ToolDefinitionProvider).GetToolDefinitions()
	require.Len(t, tools, 1)
	assert.Equal(t, "dag:lookup", tools[0].Source)
	subRuns := run.exec.(executor.SubRunProvider).GetSubRuns()
	require.Len(t, subRuns, 1, "the refused call started no child run")
	assert.Equal(t, "lookup", subRuns[0].DAGName)
	stream, err := os.ReadFile(stdoutLog + agentStreamSuffix)
	require.NoError(t, err)
	assert.NotContains(t, string(stream), secret)
	requireBridgeClosed(t, url, secret)
}

// A call of the bridge gets the timeout of the step as its time limit in the
// CLI. The longest tool name of Spec 090 fits the names of the CLI, and the
// tools a-b and a_b, whose names the CLI shows the model alike, each reach
// their own DAG. tool_calls lists each by its tool name, also when the
// stream names none (Spec 091, "Tool bridge of codex").
func TestAgentRunCodexToolNames(t *testing.T) {
	t.Parallel()
	longest := strings.Repeat("a", ir.MaxToolNameLen)
	run := newCodexBridgeRun(t, 0, 90*time.Second, longest, "a-b", "a_b")
	runs := toolRuns{params: make(chan string, 3)}
	env, done := run.start(t, executor.WithSubWorkflowRunner(run.ctx, runs))
	url := bridgeOfCodex(t, env, "90")

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	session := connectCodexBridge(t, ctx, url, env)
	listed, err := session.ListTools(ctx, nil)
	require.NoError(t, err)
	var names []string
	for _, tool := range listed.Tools {
		names = append(names, tool.Name)
	}
	assert.ElementsMatch(t, []string{"lookup", longest, "a-b", "a_b"}, names)
	for _, name := range []string{"a_b", longest, "a-b"} {
		result, err := session.CallTool(ctx, &mcpsdk.CallToolParams{Name: name})
		require.NoError(t, err)
		assert.False(t, result.IsError, name)
	}
	_ = session.Close()

	run.finish(t, `{"type":"turn.started"}
{"type":"item.completed","item":{"id":"item_0","type":"agent_message","text":"done"}}
{"type":"turn.completed","usage":{"input_tokens":1}}`, "0")
	require.NoError(t, <-done)
	assert.Equal(t, map[string]any{"tool_calls": []string{"a_b", longest, "a-b"}}, run.exec.(executor.OutputsProvider).GetOutputs())
	var children []string
	for _, sub := range run.exec.(executor.SubRunProvider).GetSubRuns() {
		children = append(children, sub.DAGName)
	}
	assert.Equal(t, []string{"a_b", longest, "a-b"}, children)
}

// An attempt of codex that failed and whose CLI sent no request with the
// secret to the tool bridge fails with bridge_unavailable: a failed start of
// the CLI writes no event. A successful attempt that called no tool stays a
// success. A failure of the kind auth_required keeps its kind, and an attempt
// that reached the bridge keeps the reason of its stream (Spec 091, "Check
// at start").
func TestAgentRunCodexBridgeUnreached(t *testing.T) {
	t.Parallel()
	const answered = `{"type":"turn.started"}` + "\n" +
		`{"type":"item.completed","item":{"id":"item_0","type":"agent_message","text":"done"}}` + "\n" +
		`{"type":"turn.completed","usage":{"input_tokens":1}}`
	const failed = `{"type":"turn.started"}` + "\n" + `{"type":"turn.failed","error":{"message":"boom"}}`
	for name, tc := range map[string]struct {
		stream, exit string
		// status, when set, is the status of the provider's answer to a
		// request through the relay.
		status int
		// reach makes the CLI open an MCP session with the bridge.
		reach bool
		// kind is empty for a successful attempt.
		kind     ir.AgentFailureKind
		reason   string
		exitCode int
	}{
		"failed start":              {exit: "1", kind: ir.AgentKindError, reason: "bridge_unavailable", exitCode: 1},
		"success with no tool call": {stream: answered, exit: "0"},
		"auth_required keeps its kind": {
			stream: failed, exit: "1", status: http.StatusUnauthorized,
			kind: ir.AgentKindAuthRequired, reason: "key_rejected", exitCode: 77,
		},
		"reached then failed": {stream: failed, exit: "1", reach: true, kind: ir.AgentKindError, reason: "turn_failed", exitCode: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run := newCodexBridgeRun(t, 0, 0)
			env, done := run.start(t, run.ctx)
			url := bridgeOfCodex(t, env, "31536000")
			if tc.status != 0 {
				run.status.Store(int32(tc.status))
				resp := respond(t, codexRelayOf(t, env), env["MODEL_RELAY_API_KEY"], "gpt-5")
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
			}
			if tc.reach {
				_ = connectCodexBridge(t, t.Context(), url, env).Close()
			}
			run.finish(t, tc.stream, tc.exit)

			err := <-done
			defer requireBridgeClosed(t, url, env[codexBridgeAuthVar])
			if tc.kind == "" {
				require.NoError(t, err)
				assert.Equal(t, map[string]any{"tool_calls": []string{}}, run.exec.(executor.OutputsProvider).GetOutputs())
				return
			}
			agentErr, ok := executor.AsAgentError(err)
			require.True(t, ok)
			assert.Equal(t, tc.kind, agentErr.Kind)
			assert.Equal(t, tc.reason, agentErr.Reason)
			assert.Equal(t, tc.exitCode, run.exec.(executor.ExitCoder).ExitCode())
			assert.Contains(t, run.stderr.String(), "agent: attempt ended "+string(tc.kind)+"\n")
			assert.Nil(t, run.exec.(executor.OutputsProvider).GetOutputs())
		})
	}
}

// A step of codex fails before its CLI starts when a skill name holds the
// value of a secret of the run, since the tools and the record of the step
// name each skill; when the system text joined with the list of the skills
// spells one that neither part holds; and when a file of the attempt, such
// as the profile with the system text as a TOML string, spells one that the
// text does not. No error names the value (Spec 103).
func TestAgentRunCodexSkillSecrets(t *testing.T) {
	t.Parallel()
	skillsDir := t.TempDir()
	tone := writeSkillFolder(t, skillsDir, "tone", map[string]string{
		"SKILL.md": "---\nname: tone\ndescription: Voice of the reply.\n---\nBe kind.\n",
	})
	skills := []ir.SkillEntry{tone}
	for _, tc := range []struct {
		name, system, secret, want string
		skills                     []ir.SkillEntry
	}{
		{"skill name", "", "tone", "agent.run: the name of with.skills[0] holds the value of a secret of the run, which Dagu never records or passes to the CLI", skills},
		{"joined", "Be brief.", "brief.\n\n## Skills", "agent.run: the system text with the list of the skills holds the value of a secret of the run, which never goes in the arguments of the CLI", skills},
		{"encoded", "Use tab\there.", `tab\there`, `agent step "review": the file dagu.config.toml that the process reads holds the value of a secret of the run; the process does not start`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			step := agentRunStepOf("codex", ir.AgentRun{
				Connection: "anthropic-main", Model: "gpt-5", Prompt: "Review.", System: tc.system,
				CLI: &ir.AgentCLIConfig{Skills: tc.skills},
			})
			run, err := setUpStep(t, "codex", step, nil,
				runtime.WithSecrets([]string{"TOKEN=" + tc.secret}),
				runtime.WithRootDAGRun(ir.NewDAGRunRef("release", "run-1")),
				runtime.WithSkillsDir(skillsDir))
			require.NoError(t, err)
			require.EqualError(t, run.exec.Run(run.ctx), tc.want)
			assert.NoFileExists(t, filepath.Join(run.out, "args"), "the CLI did not start")
		})
	}
}

// waitingSkillFiles is a source of skill files that answers no request: it
// closes asked at the first one and waits for the end of its context.
type waitingSkillFiles struct{ asked chan struct{} }

func (w waitingSkillFiles) SkillsDir(ctx context.Context, _, _, _ string) (string, error) {
	close(w.asked)
	<-ctx.Done()
	return "", ctx.Err()
}

// The tools of a codex step read its skills as the claude mount does: a
// skill that is gone fails the attempt with skills_mount before the CLI
// starts, and a graceful stop ends a read that waits for the coordinator
// with the reason interrupted (Spec 091, "Skills").
func TestAgentRunCodexSkillFailure(t *testing.T) {
	t.Parallel()
	skillsDir := t.TempDir()
	tone := writeSkillFolder(t, skillsDir, "tone", map[string]string{
		"SKILL.md": "---\nname: tone\ndescription: Voice of the reply.\n---\nBe kind.\n",
	})
	step := agentRunStepOf("codex", ir.AgentRun{
		Connection: "anthropic-main", Model: "gpt-5", Prompt: "Review.",
		CLI: &ir.AgentCLIConfig{Skills: []ir.SkillEntry{tone}},
	})

	t.Run("removed", func(t *testing.T) {
		t.Parallel()
		run, err := setUpStep(t, "codex", step, nil, runtime.WithSkillsDir(t.TempDir()))
		require.NoError(t, err)
		err = run.exec.Run(run.ctx)
		agentErr, ok := executor.AsAgentError(err)
		require.True(t, ok, "%v", err)
		assert.Equal(t, reasonSkillsMount, agentErr.Reason)
		assert.ErrorContains(t, err, `skill "tone" no longer exists in the skills directory`)
		assert.NoFileExists(t, filepath.Join(run.out, "args"), "the CLI did not start")
	})

	t.Run("stopped", func(t *testing.T) {
		t.Parallel()
		source := waitingSkillFiles{asked: make(chan struct{})}
		run, err := setUpStep(t, "codex", step, nil, runtime.WithSkillFiles(source))
		require.NoError(t, err)
		done := make(chan error, 1)
		go func() { done <- run.exec.Run(run.ctx) }()
		select {
		case <-source.asked:
		case <-time.After(10 * time.Second):
			t.Fatal("the step did not ask for its skill")
		}
		stopper := run.exec.(interface {
			Stop(cmdutil.TerminationIntent) error
		})
		require.NoError(t, stopper.Stop(cmdutil.GracefulTermination(syscall.SIGTERM)))
		select {
		case err = <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("the stop did not end the read of the skill")
		}
		agentErr, ok := executor.AsAgentError(err)
		require.True(t, ok, "%v", err)
		assert.Equal(t, reasonInterrupted, agentErr.Reason)
		assert.NoFileExists(t, filepath.Join(run.out, "args"), "the CLI did not start")
	})
}

// A step whose codex is not installed fails before the CLI starts, with an
// error that names the CLI.
func TestAgentRunCodexNotInstalled(t *testing.T) {
	t.Parallel()
	cli, err := setUpStep(t, "codex", agentRunStepOf("codex", ir.AgentRun{Connection: "anthropic-main", Model: "gpt-5", Prompt: "Review."}),
		nil, runtime.WithEnvVars("PATH="+t.TempDir()))
	require.NoError(t, err)
	err = cli.exec.Run(cli.ctx)
	require.ErrorContains(t, err, `"codex"`)
	assert.NoFileExists(t, filepath.Join(cli.out, "args"), "the CLI did not start")
}

// A step of codex with output_schema passes the schema as a file of the
// attempt, which ends with the attempt. The last agent message is the typed
// result, which Dagu checks and writes as one line of JSON; an earlier
// message is not, and a last message that fails the check fails the attempt
// (Spec 091, "Stream of codex").
func TestAgentRunCodexTypedResult(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		// text is the JSON string of the last agent message, or "" for
		// message as one.
		message, text, stdout, reason string
	}{
		"typed":     {message: `{ "verdict" : "accept" }`, stdout: `{"verdict":"accept"}` + "\n"},
		"mismatch":  {message: `{"verdict":"maybe"}`, reason: "schema_mismatch"},
		"text":      {message: "Looks good.", reason: "invalid_json"},
		"null":      {message: " null\n", reason: "no_result"},
		"not UTF-8": {text: "\"{\\\"verdict\\\":\\\"acc\xffept\\\"}\"", reason: "invalid_json"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			step := agentRunStepOf("codex", ir.AgentRun{Connection: "anthropic-main", Model: "gpt-5", Prompt: "Review."})
			step.OutputSchema = map[string]any{
				"type": "object", "additionalProperties": false, "required": []any{"verdict"},
				"properties": map[string]any{"verdict": map[string]any{"type": "string", "enum": []any{"accept", "reject"}}},
			}
			run, err := setUpStep(t, "codex", step, nil)
			require.NoError(t, err)
			_, done := run.start(t, run.ctx)
			args := strings.Split(strings.TrimSuffix(run.file(t, "args"), "\n"), "\n")
			require.Greater(t, len(args), 4)
			schemaFile := args[len(args)-3]
			assert.Equal(t, []string{"--output-schema", schemaFile, "--", "-"}, args[len(args)-4:])
			schema, err := os.ReadFile(schemaFile)
			require.NoError(t, err)
			assert.Equal(t, `{"additionalProperties":false,"properties":{"verdict":{"enum":["accept","reject"],"type":"string"}},"required":["verdict"],"type":"object"}`, string(schema))

			message := []byte(tc.text)
			if tc.text == "" {
				message, err = json.Marshal(tc.message)
				require.NoError(t, err)
			}
			run.finish(t, `{"type":"turn.started"}
{"type":"item.completed","item":{"id":"item_1","type":"agent_message","text":"{\"verdict\":\"reject\"}"}}
{"type":"item.completed","item":{"id":"item_2","type":"agent_message","text":`+string(message)+`}}
{"type":"turn.completed","usage":{"input_tokens":1}}`, "0")
			err = <-done
			assert.NoFileExists(t, schemaFile, "the schema file ends with the attempt")
			assert.Equal(t, tc.stdout, run.stdout.String())
			if tc.reason == "" {
				require.NoError(t, err)
				assert.Equal(t, map[string]any{"tool_calls": []string{}}, run.exec.(executor.OutputsProvider).GetOutputs())
				return
			}
			agentErr, ok := executor.AsAgentError(err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, ir.AgentKindError, agentErr.Kind)
			assert.Equal(t, tc.reason, agentErr.Reason)
		})
	}
}
