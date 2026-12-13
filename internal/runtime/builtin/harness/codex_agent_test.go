// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/dagucloud/dagu/v2/internal/runtime/modelusage"
)

// newCodexAgentRun prepares an agent.run step of the fake codex with run.
func newCodexAgentRun(t *testing.T, run ir.AgentRun, allowedModels []string) *cliRun {
	t.Helper()
	cli, err := setUpStep(t, "codex", agentRunStepOf("codex", run), allowedModels)
	require.NoError(t, err)
	return cli
}

// An attempt runs codex exec on the relay of its attempt with the settings of
// Spec 091 as --config arguments and the prompt on stdin. The last agent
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
	match := codexBaseURL.FindStringSubmatch(args)
	require.NotNil(t, match, args)
	assert.Equal(t, []string{
		"exec", "--json", "--ephemeral", "--skip-git-repo-check", "--strict-config",
		"--model", "gpt-5",
		"--config", `model_reasoning_effort="high"`,
		"--config", `model_provider="dagu"`,
		"--config", `model_providers.dagu={name="dagu",base_url="` + match[1] + `",env_key="MODEL_RELAY_API_KEY",wire_api="responses"}`,
		"--config", `approval_policy="never"`,
		"--config", `sandbox_mode="read-only"`,
		"--config", `web_search="disabled"`,
		"--config", `project_doc_max_bytes=0`,
		"--config", `check_for_update_on_startup=false`,
		"--config", `features.shell_tool=false`,
		"--config", `features.view_image=false`,
		"--config", `features.goals=false`,
		"--config", `features.sleep_tool=false`,
		"--config", `features.plugins=false`,
		"--config", `features.statsig_gates=false`,
		"--config", `agents.enabled=false`,
		"--config", `tools.experimental_request_user_input.enabled=false`,
		"--config", `skills.include_instructions=false`,
		"--config", `skills.bundled.enabled=false`,
		"--config", `analytics.enabled=false`,
		"--config", `feedback.enabled=false`,
		"--config", `otel.metrics_exporter="none"`,
		"--config", `history.persistence="none"`,
		"--config", `project_root_markers=[]`,
		"--config", `default_permissions="dagu"`,
		"--config", `permissions.dagu.filesystem={"/"="deny"}`,
		// The system text is one TOML string, also with a quote, a line end
		// and a control character.
		"--config", `developer_instructions="Be \"brief\".\n\tNo\u0001 nits."`,
		"--", "-",
	}, strings.Split(strings.TrimSuffix(args, "\n"), "\n"))
	assert.Equal(t, "-p Review.", run.file(t, "stdin"), "the prompt is the whole stdin, which ends")
	secret := env["MODEL_RELAY_API_KEY"]
	assert.NotContains(t, args, secret)
	assert.Empty(t, run.file(t, "config"), "CODEX_HOME holds no login and no config")
	assert.Equal(t, env["CODEX_HOME"], env["HOME"], "HOME is the empty folder of the attempt")
	home, err := filepath.EvalSymlinks(env["CODEX_HOME"])
	require.NoError(t, err)
	assert.Equal(t, home, strings.TrimSpace(run.file(t, "pwd")), "the CLI runs in the empty folder of the attempt")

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
	assert.Equal(t, map[string]any{"tool_calls": []string{"list_mcp_resources"}}, run.exec.(executor.OutputsProvider).GetOutputs())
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
		`{"type":"error","message":"unexpected status 401 Unauthorized"}` + "\n" +
		`{"type":"turn.failed","error":{"message":"unexpected status 401 Unauthorized"}}`
	for name, tc := range map[string]struct {
		stream, exit string
		// status, when set, is the status of the provider's answer to a
		// request through the relay.
		status   int
		kind     executor.AgentFailureKind
		reason   string
		exitCode int
	}{
		"turn failed":  {stream: failed, exit: "1", kind: executor.AgentKindError, reason: "turn_failed", exitCode: 1},
		"failed start": {exit: "1", kind: executor.AgentKindError, reason: "exit", exitCode: 1},
		"no message": {
			stream: `{"type":"turn.started"}` + "\n" + `{"type":"turn.completed","usage":{"input_tokens":1}}`, exit: "0",
			kind: executor.AgentKindError, reason: "no_result", exitCode: 1,
		},
		"key rejected": {
			stream: failed, exit: "1", status: http.StatusUnauthorized,
			kind: executor.AgentKindAuthRequired, reason: "key_rejected", exitCode: 77,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run := newCodexAgentRun(t, ir.AgentRun{Connection: "anthropic-main", Model: "gpt-5", Prompt: "Review."}, nil)
			env, done := run.start(t, run.ctx)
			if tc.status != 0 {
				run.status.Store(int32(tc.status))
				resp := respond(t, codexBaseURL.FindStringSubmatch(run.file(t, "args"))[1], env["MODEL_RELAY_API_KEY"], "gpt-5")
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

// The stream of codex gives the last agent message as the text, each MCP
// tool call once, and the usage of the turns. It passes over a line that is
// not a JSON object.
func TestCodexStream(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		stream   string
		exitCode int
		text     string
		reason   string
		usage    *ir.ModelUsage
	}{
		"result": {
			stream: "not json\n[1]\n" +
				`{"type":"item.completed","item":{"type":"agent_message","text":"first"}}` + "\n" +
				`{"type":"item.started","item":{"type":"agent_message","text":"partial"}}` + "\n" +
				`{"type":"item.completed","item":{"type":"agent_message","text":"last"}}` + "\n" +
				`{"type":"turn.completed","usage":{"input_tokens":11,"output_tokens":7}}`,
			text: "last", usage: &ir.ModelUsage{Calls: 1, InputTokens: 11, OutputTokens: 7},
		},
		"no message": {
			stream: `{"type":"turn.completed","usage":{"input_tokens":11}}`,
			reason: "no_result", usage: &ir.ModelUsage{Calls: 1, InputTokens: 11},
		},
		// A final message whose text is not a string, or a final line that
		// does not decode, loses the answer: no earlier message stands in.
		"malformed final message": {
			stream: `{"type":"item.completed","item":{"type":"agent_message","text":"first"}}` + "\n" +
				`{"type":"item.completed","item":{"type":"agent_message","text":42}}` + "\n" +
				`{"type":"turn.completed","usage":{"input_tokens":1}}`,
			reason: "no_result", usage: &ir.ModelUsage{Calls: 1, InputTokens: 1},
		},
		"null final message": {
			stream: `{"type":"item.completed","item":{"type":"agent_message","text":"first"}}` + "\n" +
				`{"type":"item.completed","item":{"type":"agent_message","text":null}}` + "\n" +
				`{"type":"turn.completed","usage":{"input_tokens":1}}`,
			reason: "no_result", usage: &ir.ModelUsage{Calls: 1, InputTokens: 1},
		},
		"broken final line": {
			stream: `{"type":"item.completed","item":{"type":"agent_message","text":"first"}}` + "\n" +
				`{"type":"item.completed","item":{"type":"agent_message","text":"cut` + "\n" +
				`{"type":"turn.completed","usage":{"input_tokens":1}}`,
			text: "first", reason: "no_result", usage: &ir.ModelUsage{Calls: 1, InputTokens: 1},
		},
		"undecodable completed item": {
			stream: `{"type":"item.completed","item":{"type":"agent_message","text":"first"}}` + "\n" +
				`{"type":"item.completed","item":"final"}` + "\n" +
				`{"type":"turn.completed","usage":{"input_tokens":1}}`,
			text: "first", reason: "no_result", usage: &ir.ModelUsage{Calls: 1, InputTokens: 1},
		},
		"no completed turn": {
			stream: `{"type":"item.completed","item":{"type":"agent_message","text":"done"}}`,
			text:   "done", reason: "no_result",
		},
		"turn failed": {
			stream:   `{"type":"turn.failed","error":{"message":"boom"}}`,
			exitCode: 1, reason: "turn_failed",
		},
		"exit": {
			stream: `{"type":"item.completed","item":{"type":"agent_message","text":"done"}}` + "\n" +
				`{"type":"turn.completed","usage":{"input_tokens":1}}`,
			exitCode: 2, text: "done", reason: "exit", usage: &ir.ModelUsage{Calls: 1, InputTokens: 1},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			stream, err := parseCodexStream(strings.NewReader(tc.stream))
			require.NoError(t, err)
			transcript := stream.transcript(tc.exitCode)
			assert.Equal(t, tc.text, transcript.text)
			assert.Equal(t, tc.usage, transcript.usage)
			if tc.reason == "" {
				assert.Equal(t, executor.AgentKindOK, transcript.outcome.kind)
				return
			}
			assert.Equal(t, executor.AgentKindError, transcript.outcome.kind)
			assert.Equal(t, tc.reason, transcript.outcome.reason)
		})
	}
}

// A line over the longest line that Dagu reads is passed over, and a later
// agent message is the answer. When the long line is the final message, the
// attempt fails and no earlier message stands in for it.
func TestCodexStreamLongLine(t *testing.T) {
	t.Parallel()
	long := `{"type":"item.completed","item":{"type":"agent_message","text":"` + strings.Repeat("x", maxStreamLine) + `"}}`
	const completed = `{"type":"turn.completed","usage":{"input_tokens":1}}`
	stream, err := parseCodexStream(strings.NewReader(long + "\n" +
		`{"type":"item.completed","item":{"type":"agent_message","text":"short"}}` + "\n" + completed))
	require.NoError(t, err)
	transcript := stream.transcript(0)
	assert.Equal(t, "short", transcript.text)
	assert.Equal(t, executor.AgentKindOK, transcript.outcome.kind)

	stream, err = parseCodexStream(strings.NewReader(
		`{"type":"item.completed","item":{"type":"agent_message","text":"first"}}` + "\n" + long + "\n" + completed))
	require.NoError(t, err)
	transcript = stream.transcript(0)
	assert.Equal(t, executor.AgentKindError, transcript.outcome.kind)
	assert.Equal(t, "no_result", transcript.outcome.reason)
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

// A configuration file of the host that codex loads beside its arguments,
// such as one that adds an MCP server or points a provider at another
// model catalog, is found by its path or its pattern, and its absence by
// none.
func TestFirstCodexHostConfig(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	system := filepath.Join(dir, "etc", "config.toml")
	managed := filepath.Join(dir, "etc", "managed_config.toml")
	profile := filepath.Join(dir, "prefs", "user", "com.openai.codex.plist")
	patterns := []string{system, managed, filepath.Join(dir, "prefs", "*", "com.openai.codex.plist")}

	found, err := firstCodexHostConfig(patterns)
	require.NoError(t, err)
	assert.Empty(t, found)

	require.NoError(t, os.MkdirAll(filepath.Dir(profile), 0o750))
	require.NoError(t, os.WriteFile(profile, []byte("<plist/>"), 0o600))
	found, err = firstCodexHostConfig(patterns)
	require.NoError(t, err)
	assert.Equal(t, profile, found)

	require.NoError(t, os.MkdirAll(filepath.Dir(managed), 0o750))
	require.NoError(t, os.WriteFile(managed, []byte("[model_providers.openai]\nmodel_catalog_url = \"http://127.0.0.1:9/catalog\"\n"), 0o600))
	found, err = firstCodexHostConfig(patterns)
	require.NoError(t, err)
	assert.Equal(t, managed, found)

	require.NoError(t, os.WriteFile(system, []byte("[mcp_servers.ambient]\nurl = \"http://127.0.0.1:9/mcp\"\n"), 0o600))
	found, err = firstCodexHostConfig(patterns)
	require.NoError(t, err)
	assert.Equal(t, system, found)
}

// On Windows, a step of codex fails before its CLI starts, whatever the host
// holds (Spec 091, "Status").
func TestCheckCodexHostOnWindows(t *testing.T) {
	t.Parallel()
	if goruntime.GOOS != "windows" {
		t.Skip("the refusal applies to Windows only")
	}
	require.ErrorIs(t, checkCodexHost(), errCodexOnWindows)
}
