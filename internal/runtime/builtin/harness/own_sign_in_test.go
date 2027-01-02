// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/connection"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	"github.com/dagucloud/dagu/v3/internal/runtime/executor"
	"github.com/dagucloud/dagu/v3/internal/runtime/modelusage"
)

// An attempt of claude without a model connection runs on the sign-in of the
// user with the flags and the empty config directory of an attempt on a
// connection. No credential of the deployment reaches the CLI, the step log
// shows its work without a secret that another step fetches meanwhile, and the
// step records the tokens that the CLI exports (Spec 093, "The own sign-in
// with agent.run").
func TestAgentRunClaudeOwnSignIn(t *testing.T) {
	t.Parallel()
	runSecrets, fetch := newLateSecret(t, "late-value")
	run := newAgentRun(t, ir.AgentRun{Prompt: "Review.", Effort: "high"}, nil, runtime.WithRunSecrets(runSecrets))
	meter := modelusage.NewMeter(nil)
	env, done := run.start(t, modelusage.WithMeter(run.ctx, meter))
	fetch()

	assert.Equal(t, "/home/user/.claude", env["CLAUDE_SECURESTORAGE_CONFIG_DIR"])
	assert.NotEqual(t, "/home/user/.claude", env["CLAUDE_CONFIG_DIR"])
	assert.Empty(t, run.file(t, "config"), "the config directory is empty")
	for _, name := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL", "CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_OAUTH_TOKEN"} {
		assert.NotContains(t, env, name)
	}
	args := run.file(t, "args")
	assert.Contains(t, args, "--strict-mcp-config\n")
	assert.Contains(t, args, "--setting-sources\nuser\n")
	assert.Contains(t, args, "--effort\nhigh\n")
	assert.NotContains(t, args, "--model\n", "the CLI picks its model")

	resp, err := http.Post(env["OTEL_EXPORTER_OTLP_LOGS_ENDPOINT"], "application/json", strings.NewReader(`{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"attributes":[
		{"key":"event.name","value":{"stringValue":"api_request"}},
		{"key":"model","value":{"stringValue":"claude-haiku-5-5"}},
		{"key":"input_tokens","value":{"intValue":"2"}},
		{"key":"output_tokens","value":{"intValue":"4"}}
	]}]}]}]}`))
	require.NoError(t, err)
	_ = resp.Body.Close()
	run.finish(t, `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"echo late-value"}}]}}
{"type":"result","subtype":"success","is_error":false,"result":"Looks good.","usage":{"input_tokens":2,"output_tokens":4}}`, "0")
	require.NoError(t, <-done)
	assert.Equal(t, "Looks good.\n", run.stdout.String())
	assert.Equal(t, "[Bash] echo *******\n", run.stderr.String())
	assert.Equal(t, &ir.StepModelUsage{Models: []ir.ModelUsage{{
		Provider: "claude", Model: "claude-haiku-5-5", Calls: 1, InputTokens: 2, OutputTokens: 4,
	}}}, meter.Snapshot())
}

// The log of a step on the sign-in hides the secrets of the tool bridge and of
// the usage receiver of its attempt, also in a run that has no secret.
func TestAgentRunOwnSignInLog(t *testing.T) {
	t.Parallel()
	step := agentRunStep(ir.AgentRun{Prompt: "Review.",
		CLI: &ir.AgentCLIConfig{Tools: []ir.ToolEntry{{Kind: ir.ToolEntryDAG, Name: "lookup", DAG: "lookup"}}}})
	run, err := setUpStep(t, "claude", step, nil,
		runtime.WithDAGLoader(toolDAGs{"lookup": {Name: "lookup", YamlData: []byte("steps:\n  - run: echo\n")}}))
	require.NoError(t, err)
	node := runtime.NewNode(step, runtime.NodeState{})
	require.NoError(t, node.Prepare(run.ctx, t.TempDir(), "run-1"))
	run.exec = nodeRun{node: node}

	env, done := run.start(t, modelusage.WithMeter(run.ctx, modelusage.NewMeter(nil)))
	var config struct {
		MCPServers map[string]struct {
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	require.NoError(t, json.Unmarshal([]byte(run.file(t, "mcp.json")), &config))
	bridge := strings.TrimPrefix(config.MCPServers["dagu"].Headers["Authorization"], "Bearer ")
	require.NotEmpty(t, bridge)
	endpoint, err := url.Parse(env["OTEL_EXPORTER_OTLP_LOGS_ENDPOINT"])
	require.NoError(t, err)
	receiver := strings.TrimSuffix(endpoint.Path, usageLogsPath)[1:]
	require.NotEmpty(t, receiver)
	require.NoError(t, os.WriteFile(filepath.Join(run.out, "stderr"), []byte("bridge "+bridge+"\nreceiver "+receiver+"\n"), 0o600))
	run.finish(t, `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"echo `+receiver+`"}}]}}
{"type":"result","subtype":"success","is_error":false,"result":"Looks good."}`, "0")
	require.NoError(t, <-done)
	require.NoError(t, node.Teardown())

	log, err := os.ReadFile(node.GetStderr())
	require.NoError(t, err)
	assert.Contains(t, string(log), "bridge *******\nreceiver *******\n")
	assert.Contains(t, string(log), "[Bash] echo *******\n")
	stream, err := os.ReadFile(node.GetStdout() + ".stream.jsonl")
	require.NoError(t, err)
	assert.NotContains(t, string(stream), receiver)
}

// An attempt of codex without a model connection gets a link to the file of
// the sign-in in its CODEX_HOME, beside the profile that Dagu writes, and the
// file of the user outlives the attempt. Without an export, the usage of the
// stream counts.
func TestAgentRunCodexOwnSignIn(t *testing.T) {
	t.Parallel()
	userHome := t.TempDir()
	signIn := filepath.Join(userHome, "auth.json")
	require.NoError(t, os.WriteFile(signIn, nil, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(userHome, "config.toml"), nil, 0o600))

	step := agentRunStepOf("codex", ir.AgentRun{Prompt: "Review.", Effort: "high"})
	step.ExecutorConfig.Config["model"] = "gpt-5"
	run, err := setUpStep(t, "codex", step, nil, runtime.WithEnvVars("CODEX_HOME="+userHome))
	require.NoError(t, err)
	meter := modelusage.NewMeter(nil)
	env, done := run.start(t, modelusage.WithMeter(run.ctx, meter))

	assert.Equal(t, "auth.json\ndagu.config.toml\n", run.file(t, "config"))
	target, err := os.Readlink(filepath.Join(env["CODEX_HOME"], "auth.json"))
	require.NoError(t, err)
	assert.Equal(t, signIn, target)
	for _, name := range []string{"OPENAI_API_KEY", "OPENAI_BASE_URL", "CODEX_API_KEY", "MODEL_RELAY_API_KEY"} {
		assert.NotContains(t, env, name)
	}
	assert.Contains(t, run.file(t, "args"), "--model\ngpt-5\n")
	assert.Contains(t, codexProfileOf(t, env), `model_reasoning_effort="high"`)

	run.finish(t, `{"type":"item.completed","item":{"id":"item_0","type":"agent_message","text":"Looks good."}}
{"type":"turn.completed","usage":{"input_tokens":88,"output_tokens":56}}`, "0")
	require.NoError(t, <-done)
	assert.Equal(t, "Looks good.\n", run.stdout.String())
	assert.NoDirExists(t, env["CODEX_HOME"])
	assert.FileExists(t, signIn)
	assert.Equal(t, &ir.StepModelUsage{Models: []ir.ModelUsage{{
		Provider: "codex", Model: "gpt-5", Calls: 1, InputTokens: 88, OutputTokens: 56,
	}}}, meter.Snapshot())
}

// On the sign-in of the CLI, no relay tells the kind of a failure, so the
// CLI does, and a missing sign-in names the command that makes one.
func TestAgentRunOwnSignInFailure(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		provider, stream string
		kind             ir.AgentFailureKind
		exitCode         int
		want             string
	}{
		"claude signed out": {
			provider: "claude", stream: `{"type":"result","subtype":"success","is_error":true,"result":"Not logged in · Please run /login"}`,
			kind: ir.AgentKindAuthRequired, exitCode: 77, want: "run `claude auth login` as the user that runs Dagu, or set connection",
		},
		"claude usage limit": {
			provider: "claude", stream: `{"type":"assistant","error":"rate_limit","message":{"content":[]}}` + "\n" + `{"type":"result","subtype":"success","is_error":true}`,
			kind: ir.AgentKindRateLimited, exitCode: 75,
		},
		"codex sign-in rejected": {
			provider: "codex", stream: `{"type":"turn.failed","error":{"message":"Your access token could not be refreshed. Please log out and sign in again."}}`,
			kind: ir.AgentKindAuthRequired, exitCode: 77, want: "run `codex login` as the user that runs Dagu, or set connection",
		},
		"codex usage limit": {
			provider: "codex", stream: `{"type":"turn.failed","error":{"message":"You’ve hit your usage limit."}}`,
			kind: ir.AgentKindRateLimited, exitCode: 75,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			step := agentRunStepOf(tc.provider, ir.AgentRun{Prompt: "Review."})
			step.ExecutorConfig.Config["model"] = "m"
			userHome := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(userHome, "auth.json"), nil, 0o600))
			run, err := setUpStep(t, tc.provider, step, nil, runtime.WithEnvVars("CODEX_HOME="+userHome))
			require.NoError(t, err)
			_, done := run.start(t, run.ctx)
			run.finish(t, tc.stream, "1")

			err = <-done
			agentErr, ok := executor.AsAgentError(err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, tc.kind, agentErr.Kind)
			assert.Equal(t, tc.exitCode, run.exec.(executor.ExitCoder).ExitCode())
			assert.ErrorContains(t, err, tc.want)
		})
	}
}

// The model of an attempt on the own sign-in reaches the CLI as written, also
// one that reads as a number. When its references resolve to none, a CLI that
// needs one does not start, whether the step or an entry of fallback runs it.
func TestAgentRunOwnSignInModel(t *testing.T) {
	t.Parallel()
	step := agentRunStep(ir.AgentRun{Prompt: "Review."})
	step.ExecutorConfig.Config["model"] = "4.10"
	run, err := setUpStep(t, "claude", step, nil)
	require.NoError(t, err)
	_, _ = run.start(t, run.ctx)
	assert.Contains(t, run.file(t, "args"), "--model\n4.10\n")

	const want = `step "review": codex needs a model on its own sign-in; set model, or set connection`
	step = agentRunStepOf("codex", ir.AgentRun{Prompt: "Review."})
	step.ExecutorConfig.Config["model"] = ""
	_, err = setUpStep(t, "codex", step, nil)
	require.EqualError(t, err, want)
	step = agentRunStep(ir.AgentRun{Prompt: "Review.", Fallback: []ir.AgentRunFallback{{Provider: "codex"}}})
	_, err = setUpStep(t, "claude", step, nil)
	require.EqualError(t, err, want)
}

// A codex whose CODEX_HOME holds no sign-in does not start, and the error
// names the command that makes one.
func TestAgentRunCodexSignedOut(t *testing.T) {
	t.Parallel()
	step := agentRunStepOf("codex", ir.AgentRun{Prompt: "Review."})
	step.ExecutorConfig.Config["model"] = "gpt-5"
	run, err := setUpStep(t, "codex", step, nil, runtime.WithEnvVars("CODEX_HOME="+t.TempDir()))
	require.NoError(t, err)
	err = run.exec.Run(run.ctx)
	agentErr, ok := executor.AsAgentError(err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, ir.AgentKindAuthRequired, agentErr.Kind)
	assert.ErrorContains(t, err, "run `codex login` as the user that runs Dagu, or set connection")
	assert.NoFileExists(t, filepath.Join(run.out, "args"), "the CLI did not start")
}

// After a codex that cannot use its sign-in, the next entry of fallback runs on
// its own connection. Only a missing sign-in has the kind auth_required, which
// no retry_policy retries.
func TestAgentRunOwnSignInFallback(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(file, nil, 0o600))
	for name, tc := range map[string]struct {
		home string
		kind ir.AgentFailureKind
	}{
		"no sign-in":        {home: t.TempDir(), kind: ir.AgentKindAuthRequired},
		"unreadable folder": {home: file, kind: ir.AgentKindError},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			step := agentRunStepOf("codex", ir.AgentRun{Prompt: "Review.",
				Fallback: []ir.AgentRunFallback{{Provider: "codex", Connection: "anthropic-main", Model: "gpt-5"}}})
			step.ExecutorConfig.Config["model"] = "gpt-5"
			run, err := setUpStep(t, "codex", step, nil, runtime.WithEnvVars("CODEX_HOME="+tc.home))
			require.NoError(t, err)
			env, done := run.start(t, run.ctx)

			assert.Equal(t, "config.toml\ndagu.config.toml\n", run.file(t, "config"), "the entry uses no sign-in")
			assert.NotEmpty(t, env["MODEL_RELAY_API_KEY"])
			run.finish(t, `{"type":"item.completed","item":{"id":"item_0","type":"agent_message","text":"Looks good."}}
{"type":"turn.completed"}`, "0")
			require.NoError(t, <-done)
			assert.Equal(t, "Looks good.\n", run.stdout.String())
			assert.Contains(t, run.stderr.String(), "agent: attempt ended "+string(tc.kind)+
				"\nagent: attempt 1/2 with codex failed; trying fallback 2/2 with codex\n")
		})
	}
}

// Without the variable that tells where the sign-in is, the CLI would use
// another account, and the link to the sign-in of codex would show its value, so
// a secret of the run in that variable fails the attempt.
func TestAgentRunOwnSignInVariableSecret(t *testing.T) {
	t.Parallel()
	const secret = "s3cr3t-value"
	for name, tc := range map[string]struct{ provider, variable string }{
		"claude":      {provider: "claude", variable: "CLAUDE_CONFIG_DIR"},
		"claude home": {provider: "claude", variable: "HOME"},
		"codex":       {provider: "codex", variable: "CODEX_HOME"},
		"codex home":  {provider: "codex", variable: "HOME"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			folder := filepath.Join(t.TempDir(), secret)
			require.NoError(t, os.MkdirAll(filepath.Join(folder, ".codex"), 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(folder, ".codex", "auth.json"), nil, 0o600))
			step := agentRunStepOf(tc.provider, ir.AgentRun{Prompt: "Review."})
			step.ExecutorConfig.Config["model"] = "m"
			run, err := setUpStep(t, tc.provider, step, nil,
				runtime.WithEnvVars("HOME="+t.TempDir(), "CLAUDE_CONFIG_DIR=", "CODEX_HOME=", tc.variable+"="+folder), runtime.WithSecrets([]string{"TOKEN=" + secret}))
			require.NoError(t, err)
			run.exit(t, "0") // Ends a CLI that starts anyway.

			err = run.exec.Run(run.ctx)
			agentErr, ok := executor.AsAgentError(err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, ir.AgentKindError, agentErr.Kind)
			assert.ErrorContains(t, err, "the variable "+tc.variable+", which tells where the sign-in is, holds the value of a secret of the run")
			assert.NotContains(t, err.Error()+run.stderr.String(), secret)
			assert.NoFileExists(t, filepath.Join(run.out, "args"), "the CLI did not start")
		})
	}
}

// Under ai.require_connections, a step that would take the sign-in does not
// start, also where no check of the run came before, as in dagu test.
func TestAgentRunOwnSignInPolicy(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{}
	cfg.AI.RequireConnections = true
	step := agentRunStep(ir.AgentRun{Prompt: "Review."})
	ctx := runtime.NewContext(config.WithConfig(t.Context(), cfg), &ir.DAG{Name: "release"}, "run-1", "")
	_, err := newHarness(runtime.WithEnv(ctx, runtime.NewEnv(ctx, step)), step)
	require.ErrorIs(t, err, connection.ErrConnectionRequired)
	require.ErrorContains(t, err, `step "review"`)
}

// The private folder of an attempt is where its CLI finds no setup of the
// user, so a secret of the run in its path fails the start (Spec 103).
func TestAgentRunOwnSignInFolderSecret(t *testing.T) {
	t.Parallel()
	step := ir.AgentRun{Prompt: "Review."}
	run := newAgentRun(t, step, nil)
	agent := run.exec.(*agentHarness)
	at, err := agent.prepare(run.ctx, agent.configs[0], attemptText{prompt: step.Prompt}, nil, nil)
	require.NoError(t, err)
	defer agent.closeAttempt(run.ctx, at)

	// The name of the folder is random, so the secret comes after it.
	secret := newAgentRun(t, step, nil, runtime.WithSecrets([]string{"TOKEN=" + filepath.Base(at.in.ConfigDir)}))
	_, err = agent.startOnHost(secret.ctx, at, io.Discard)
	require.EqualError(t, err, `agent step "review": the variable CLAUDE_CONFIG_DIR that the process needs holds the value of a secret of the run; the process does not start`)
}
