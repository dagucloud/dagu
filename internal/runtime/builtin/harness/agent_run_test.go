// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
)

// agentRunStep is an agent.run step of claude on the model connection
// anthropic-main, as the loader compiles it.
func agentRunStep(run ir.AgentRun) ir.Step {
	run.Provider = "claude"
	config := map[string]any{"provider": "claude"}
	if run.Connection != "" {
		config["connection"], config["model"] = run.Connection, run.Model
	}
	return ir.Step{
		Name:           "review",
		Untrusted:      true,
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
// to the file next to the stdout log with the relay secret masked, and the
// step publishes the normalized tool calls.
func TestAgentRunClaude(t *testing.T) {
	t.Parallel()
	turns := 3
	stdoutLog := filepath.Join(t.TempDir(), "review.out")
	run := newAgentRun(t, ir.AgentRun{
		Connection: "anthropic-main", Model: "claude-sonnet-4-6", Effort: "high",
		Prompt: "Review ${PATCH}.", System: "Be brief.\n", MaxToolIterations: &turns,
	}, nil, runtime.WithEnvVars("PATCH=42", "DAG_RUN_STEP_STDOUT_FILE="+stdoutLog))
	env, done := run.start(t, run.ctx)

	secret := env["ANTHROPIC_API_KEY"]
	assert.Len(t, secret, 43, "the relay secret")
	args := strings.Split(strings.TrimSuffix(run.file(t, "args"), "\n"), "\n")
	require.Len(t, args, 23)
	mcpConfig := args[18]
	assert.Equal(t, []string{
		"-p", "Review 42.",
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
not json
{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Bash"},{"type":"tool_use","name":"mcp__dagu__lookup"}]}}
{"type":"result","subtype":"success","is_error":false,"result":"Looks good."}
`, "0")
	require.NoError(t, <-done)
	assert.Equal(t, "Looks good.\n", run.stdout.String())
	assert.Equal(t, 0, run.exec.(executor.ExitCoder).ExitCode())
	assert.Equal(t, map[string]any{"tool_calls": []string{"shell", "lookup"}}, run.exec.(executor.OutputsProvider).GetOutputs())
	assert.NoFileExists(t, mcpConfig, "the MCP config ends with the attempt")

	stream, err := os.ReadFile(stdoutLog + ".stream.jsonl")
	require.NoError(t, err)
	assert.Contains(t, string(stream), `"result":"Looks good."`)
	assert.NotContains(t, string(stream), secret)
}

// A failed attempt fails the step with the exit code of its kind, writes the
// kind to the step log, and publishes nothing. A failure of a model request
// names the connection and the reason that the gateway gave (Spec 091,
// "Failure kinds").
func TestAgentRunClaudeFailure(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		stream, exit string
		// model is the model of a request through the relay, if any.
		model    string
		kind     executor.AgentFailureKind
		reason   string
		exitCode int
		want     string
	}{
		"auth_required": {
			stream: `{"type":"result","subtype":"success","is_error":true,"api_error_status":401,"result":"Invalid API key"}`, exit: "1",
			kind: executor.AgentKindAuthRequired, reason: "auth_required", exitCode: 77,
		},
		"rate_limited": {
			stream: `{"type":"assistant","error":"rate_limit","message":{"content":[]}}` + "\n" + `{"type":"result","subtype":"success","is_error":true}`, exit: "1",
			kind: executor.AgentKindRateLimited, reason: "rate_limited", exitCode: 75,
		},
		"no result": {
			exit: "3", kind: executor.AgentKindError, reason: "exit", exitCode: 3,
		},
		"model not allowed": {
			stream: `{"type":"result","subtype":"success","is_error":true,"api_error_status":400}`, exit: "1", model: "claude-opus-4-6",
			kind: executor.AgentKindError, reason: "model_not_allowed", exitCode: 1,
			want: `connection "anthropic-main": model_not_allowed: model "claude-opus-4-6" is not in allowed_models`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run := newAgentRun(t, ir.AgentRun{Connection: "anthropic-main", Model: "claude-sonnet-4-6", Prompt: "Review."},
				[]string{"claude-sonnet-4-6"})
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

// An agent.run step fails before its CLI starts on a worker, which a later
// version replaces with an agent worker, and without a model connection,
// since it never uses the CLI's own sign-in.
func TestAgentRunClaudeRefused(t *testing.T) {
	t.Parallel()
	_, err := setUpStep(t, "claude", agentRunStep(ir.AgentRun{Connection: "anthropic-main", Model: "m", Prompt: "Review."}),
		nil, runtime.WithWorkerID("worker-1"))
	require.ErrorIs(t, err, errAgentRunOnWorker)

	_, err = setUpStep(t, "claude", agentRunStep(ir.AgentRun{Prompt: "Review."}), nil)
	require.ErrorContains(t, err, `step "review": connection_required`)
}
