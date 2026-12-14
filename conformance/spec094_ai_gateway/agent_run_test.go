// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec094_ai_gateway_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/conformance/harness"
)

// An agent.run step of claude on a model connection runs in a local run:
// the CLI gets the flags of Spec 091 and talks to the relay of its attempt
// with the relay secret, the provider gets the key, the text of the result
// is the stdout of the step with the key masked, the raw stream is kept next
// to the stdout log, and neither the key nor the relay secret is in the logs
// or the files of the run (Spec 091 §Flags of the claude provider, §Typed
// result; Spec 094 §The Relay).
func TestLocalAgentRun(t *testing.T) {
	t.Parallel()
	fake := &provider{}
	env, _, _ := gatewayHome(t, fake.start(t))
	dagu := harness.NewRunner(t)
	result := dagu.RunWithEnv(claudeEnv(t, dagu, env), "start", "agent_run.yaml")
	result.ExpectExitCode(0)

	require.Equal(t, []string{"POST /v1/messages " + modelKey}, fake.requests())
	dagu.ExpectFileContains("answer.txt", `"text":"done `+strings.Repeat("*", len(modelKey))+`"`)

	cli := cliValues(t, dagu)
	secret := cli["ANTHROPIC_API_KEY"]
	require.Len(t, secret, 43, "the relay secret, not a key of the environment")
	require.Empty(t, cli["CLAUDE_CODE_OAUTH_TOKEN"])
	require.True(t, strings.HasPrefix(cli["args"],
		"-p Review the change. --output-format stream-json --verbose --no-session-persistence --permission-mode dontAsk --model claude-sonnet-4-6 --tools  --strict-mcp-config --mcp-config "),
		cli["args"])
	require.True(t, strings.HasSuffix(cli["args"], " --setting-sources user"), cli["args"])

	home := strings.TrimPrefix(env[0], "DAGU_HOME=")
	var streams []string
	eachFile(t, home, func(path, text string) {
		if strings.HasSuffix(path, ".stream.jsonl") {
			streams = append(streams, text)
		}
	})
	require.Len(t, streams, 1, "the raw stream of the CLI is next to the stdout log")
	require.Contains(t, streams[0], `"type":"result"`)

	require.NotContains(t, result.Stdout()+result.Stderr(), secret)
	eachFile(t, home, func(path, text string) {
		require.NotContains(t, text, secret, path)
	})
	expectNoKey(t, dagu.ProjectPath("."), home)
}

// An agent.run step of codex on a model connection runs in a local run: the
// CLI reads its prompt from stdin and talks to the relay of its attempt with
// the relay secret, the provider gets the key, the last agent message is the
// stdout of the step with the key masked, the raw stream is kept next to the
// stdout log, and neither the key nor the relay secret is in the logs or the
// files of the run (Spec 091 §The provider codex; Spec 094 §The Relay).
func TestLocalAgentRunCodex(t *testing.T) {
	t.Parallel()
	skipCodexAgentRun(t)
	fake := &provider{}
	env := codexHome(t, fake.start(t))
	dagu := harness.NewRunner(t)
	result := dagu.RunWithEnv(codexEnv(t, dagu, env), "start", "agent_run_codex.yaml")
	result.ExpectExitCode(0)

	require.Equal(t, []string{"POST /responses " + modelKey}, fake.requests())
	dagu.ExpectFileContains("answer.txt", `"text":"done `+strings.Repeat("*", len(modelKey))+`"`)
	secret := expectCodexCLI(t, dagu)
	require.True(t, strings.HasSuffix(cliValues(t, dagu)["args"], " -- -"), "the prompt is on stdin")

	home := strings.TrimPrefix(env[0], "DAGU_HOME=")
	var streams []string
	eachFile(t, home, func(path, text string) {
		if strings.HasSuffix(path, ".stream.jsonl") {
			streams = append(streams, text)
		}
	})
	require.Len(t, streams, 1, "the raw stream of the CLI is next to the stdout log")
	require.Contains(t, streams[0], `"type":"turn.completed"`)

	require.NotContains(t, result.Stdout()+result.Stderr(), secret)
	eachFile(t, home, func(path, text string) {
		require.NotContains(t, text, secret, path)
	})
	expectNoKey(t, dagu.ProjectPath("."), home)
}

// codex has no limit of turns of its own, so the relay of an agent.run
// attempt with max_tool_iterations passes that many model turns of the CLI,
// and a request of another kind, and refuses the next turn before it reaches
// the provider. The attempt then fails with the kind error and the reason
// max_tool_iterations (Spec 091 §The provider codex; Spec 094 §The Relay).
func TestLocalAgentRunCodexTurnLimit(t *testing.T) {
	t.Parallel()
	skipCodexAgentRun(t)
	for _, tc := range []struct {
		turns   string
		refused bool
	}{
		{"2", false},
		{"3", true},
	} {
		t.Run(tc.turns, func(t *testing.T) {
			t.Parallel()
			fake := &provider{}
			env := codexHome(t, fake.start(t))
			dagu := harness.NewRunner(t)
			result := dagu.RunWithEnv(codexEnv(t, dagu, env), "start", "agent_run_codex_turns.yaml", "--", "TURNS="+tc.turns)

			// The compaction and two turns reach the provider.
			require.Len(t, fake.requests(), 3)
			if !tc.refused {
				result.ExpectExitCode(0)
				return
			}
			result.ExpectNonZeroExitCode()
			require.Contains(t, result.Stdout()+result.Stderr(), "agent attempt ended error (max_tool_iterations)")
		})
	}
}

// A 401 of the provider ends the attempt of each agent provider
// auth_required with the reason key_rejected, which the relay of the
// attempt gives: the step fails with the exit code 77, which continue_on
// selects, and retry_policy does not retry it (Spec 091 §Failure kinds).
func TestLocalAgentRunKeyRejected(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		fixture, connection string
		home                func(t *testing.T, baseURL string) []string
		cli                 func(t *testing.T, dagu *harness.Runner, env []string) []string
		codex               bool
	}{
		{"agent_run_retry.yaml", "anthropic-main", func(t *testing.T, baseURL string) []string {
			env, _, _ := gatewayHome(t, baseURL)
			return env
		}, claudeEnv, false},
		{"agent_run_codex_retry.yaml", "openai-team", func(t *testing.T, baseURL string) []string {
			return codexHome(t, baseURL)
		}, codexEnv, true},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			t.Parallel()
			if tc.codex {
				skipCodexAgentRun(t)
			}
			fake := &provider{status: http.StatusUnauthorized}
			env := tc.home(t, fake.start(t))
			dagu := harness.NewRunner(t)
			result := dagu.RunWithEnv(tc.cli(t, dagu, env), "start", tc.fixture)

			output := result.Stdout() + result.Stderr()
			require.Contains(t, output, `agent attempt ended auth_required (key_rejected): connection "`+tc.connection+`": key_rejected`)
			require.FileExists(t, dagu.ProjectPath("continued.txt"), "continue_on selects the exit code 77")
			// One attempt ran: retry_policy did not retry it.
			dagu.ExpectTextFileContent("calls.txt", "call\n")
			require.NotContains(t, output, modelKey)
		})
	}
}
