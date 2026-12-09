// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec094_ai_gateway_test

import (
	"net/http"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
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
	// An agent.run step is untrusted; isolation off runs it without a
	// restricted user (Spec 103).
	result := dagu.RunWithEnv(claudeEnv(t, dagu, env), "start", "--config", "untrusted_off_config.yaml", "agent_run.yaml")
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

// The builtin tools of an agent.run step reach claude as --tools,
// --allowedTools and --disallowedTools, between the system prompt and the
// MCP flags (Spec 091 §Flags of the claude provider).
func TestLocalAgentRunBuiltinTools(t *testing.T) {
	t.Parallel()
	fake := &provider{}
	env, _, _ := gatewayHome(t, fake.start(t))
	dagu := harness.NewRunner(t)
	result := dagu.RunWithEnv(claudeEnv(t, dagu, env), "start", "--config", "untrusted_off_config.yaml", "agent_run_tools.yaml")
	result.ExpectExitCode(0)

	require.Contains(t, cliValues(t, dagu)["args"],
		" --model claude-sonnet-4-6 --tools Read,Grep,Glob,Bash --allowedTools Read Grep Glob Bash(git diff *) --disallowedTools Bash(git push *) --strict-mcp-config --mcp-config ")
}

// An agent.run step with skills mounts the whole folder of each skill, with
// the original bytes of SKILL.md, in the agent directory that claude gets with
// --add-dir beside the tool Skill, and removes the directory when the attempt
// ends (Spec 091 §Skills).
func TestLocalAgentRunSkills(t *testing.T) {
	t.Parallel()
	fake := &provider{}
	env, _, _ := gatewayHome(t, fake.start(t))
	dagu := harness.NewRunner(t)
	// The skills directory is the folder skills of the DAGs directory.
	env = append(claudeEnv(t, dagu, env), "DAGU_DAGS_DIR="+dagu.ProjectPath("."))
	result := dagu.RunWithEnv(env, "start", "--config", "untrusted_off_config.yaml", "agent_run_skills.yaml")
	result.ExpectExitCode(0)

	dagu.ExpectTextFileContent("mounted.txt",
		"review-guide/SKILL.md\nreview-guide/assets/logo.txt\nreview-guide/references/checklist.md\n")
	original, err := fileutil.ReadFile(dagu.ProjectPath("skills/review-guide/SKILL.md"))
	require.NoError(t, err)
	mounted, err := fileutil.ReadFile(dagu.ProjectPath("mounted-review-guide.md"))
	require.NoError(t, err)
	require.Equal(t, string(original), string(mounted))

	args := cliValues(t, dagu)["args"]
	require.Contains(t, args, " --model claude-sonnet-4-6 --tools Skill --allowedTools Skill --strict-mcp-config --mcp-config ")
	_, agentDir, ok := strings.Cut(args, " --add-dir ")
	require.True(t, ok, args)
	// The path of the directory can hold a space, so only the last flag is cut.
	agentDir, ok = strings.CutSuffix(agentDir, " --setting-sources user")
	require.True(t, ok, args)
	require.NoDirExists(t, agentDir, "the agent directory ends with the attempt")
}

// The DAG tools of an agent.run step reach claude through the tool bridge:
// the CLI allows mcp__dagu__lookup, reads the bridge from its MCP config, and
// a call runs the DAG lookup as a child run with the fixed input of the entry
// and returns its output. A call over max_tool_calls gets an error result and
// the attempt goes on. tool_calls lists the calls, the record of the step
// holds the catalog with the source dag:lookup and the child run of the call,
// and the bridge secret is in no log and no file of the run. A CLI that
// reports the bridge as failed in its event system/init is stopped there, and
// the step fails with bridge_unavailable; the MCP config and the listener of
// the bridge end with it (Spec 091 §Tool bridge).
func TestLocalAgentRunToolBridge(t *testing.T) {
	t.Parallel()
	fake := &provider{}
	env, _, _ := gatewayHome(t, fake.start(t))
	dagu := harness.NewRunner(t)
	env = claudeEnv(t, dagu, env)
	result := dagu.RunWithEnv(env, "start", "--config", "untrusted_off_config.yaml", "agent_run_bridge.yaml")
	result.ExpectExitCode(0)

	require.Contains(t, cliValues(t, dagu)["args"], " --tools  --allowedTools mcp__dagu__lookup --strict-mcp-config --mcp-config ")
	bridge := map[string]string{}
	data, err := fileutil.ReadFile(dagu.ProjectPath("bridge.txt"))
	require.NoError(t, err)
	for line := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n") {
		key, value, _ := strings.Cut(line, "=")
		bridge[key] = value
	}
	require.Equal(t, "false", bridge["is_error_1"], bridge["result_1"])
	require.Contains(t, bridge["result_1"], "ticket t-42")
	require.Equal(t, "true", bridge["is_error_2"])
	require.Equal(t, "tool call refused: the attempt reached the limit of 1 tool calls", bridge["result_2"])
	dagu.ExpectTextFileContent("tool_calls.txt", `["lookup","lookup"]`+"\n")

	secret := bridge["secret"]
	require.Len(t, secret, 43, "32 random bytes")
	require.NotContains(t, result.Stdout()+result.Stderr(), secret)
	home := strings.TrimPrefix(env[0], "DAGU_HOME=")
	var records []string
	eachFile(t, home, func(path, text string) {
		require.NotContains(t, text, secret, path)
		for line := range strings.SplitSeq(text, "\n") {
			if strings.Contains(line, `"source":"dag:lookup"`) {
				records = append(records, line)
			}
		}
	})
	require.NotEmpty(t, records, "the record of the step holds the catalog of the bridge")
	for _, record := range records {
		require.Equal(t, 1, strings.Count(record, `"dagName":"lookup"`), "the record holds the child run of the one call that ran")
	}

	result = dagu.RunWithEnv(env, "start", "--config", "untrusted_off_config.yaml", "agent_run_bridge_unreached.yaml")
	result.ExpectExitCode(1)
	require.Contains(t, result.Stdout()+result.Stderr(), "agent attempt ended error (bridge_unavailable)")
	unreached := map[string]string{}
	data, err = fileutil.ReadFile(dagu.ProjectPath("unreached.txt"))
	require.NoError(t, err)
	for line := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n") {
		key, value, _ := strings.Cut(line, "=")
		unreached[key] = value
	}
	require.NoFileExists(t, unreached["mcp_config"], "the MCP config ends with the attempt")
	// The port can serve another listener by now, so the check is a failed
	// MCP session with the secret of the attempt, not a free port.
	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "check", Version: "v0"}, nil)
	session, err := client.Connect(t.Context(), &mcpsdk.StreamableClientTransport{
		Endpoint:             unreached["url"],
		HTTPClient:           &http.Client{Transport: bearer(unreached["secret"])},
		DisableStandaloneSSE: true,
		MaxRetries:           -1,
	}, nil)
	if err == nil {
		_ = session.Close()
	}
	require.Error(t, err, "the bridge no longer answers")
}

// bearer adds the header Authorization with its token to each request.
type bearer string

func (b bearer) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+string(b))
	return http.DefaultTransport.RoundTrip(req)
}

// An agent.run step with output_schema passes the schema to claude in
// --json-schema, writes the structured output of the result to stdout as
// one line of JSON, and publishes its properties and tool_calls, which a
// later step reads in the forms of Spec 104. A structured output off the
// schema fails the step with schema_mismatch (Spec 091 §Typed result).
func TestLocalAgentRunTypedResult(t *testing.T) {
	t.Parallel()
	fake := &provider{}
	env, _, _ := gatewayHome(t, fake.start(t))
	dagu := harness.NewRunner(t)
	env = claudeEnv(t, dagu, env)
	result := dagu.RunWithEnv(env, "start", "--config", "untrusted_off_config.yaml", "agent_run_typed.yaml")
	result.ExpectExitCode(0)

	dagu.ExpectTextFileContent("answer.txt", `{"verdict":"accept"}`+"\n")
	dagu.ExpectTextFileContent("typed.txt", `accept ["search"]`+"\n")
	args := cliValues(t, dagu)["args"]
	require.True(t, strings.HasSuffix(args,
		` --json-schema {"additionalProperties":false,"properties":{"verdict":{"enum":["accept","reject"],"type":"string"}},"required":["verdict"],"type":"object"} --setting-sources user`),
		args)

	result = dagu.RunWithEnv(env, "start", "--config", "untrusted_off_config.yaml", "agent_run_typed_mismatch.yaml")
	result.ExpectExitCode(1)
	require.Contains(t, result.Stdout()+result.Stderr(), "agent attempt ended error (schema_mismatch)")
}

// A 401 of the provider ends the attempt auth_required with the reason
// key_rejected: the step fails with the exit code 77, which continue_on
// selects, and retry_policy does not retry it (Spec 091 §Failure kinds).
func TestLocalAgentRunKeyRejected(t *testing.T) {
	t.Parallel()
	fake := &provider{status: http.StatusUnauthorized}
	env, _, _ := gatewayHome(t, fake.start(t))
	dagu := harness.NewRunner(t)
	result := dagu.RunWithEnv(claudeEnv(t, dagu, env), "start", "--config", "untrusted_off_config.yaml", "agent_run_retry.yaml")

	output := result.Stdout() + result.Stderr()
	require.Contains(t, output, `agent attempt ended auth_required (key_rejected): connection "anthropic-main": key_rejected`)
	require.FileExists(t, dagu.ProjectPath("continued.txt"), "continue_on selects the exit code 77")
	// One attempt ran: retry_policy did not retry it.
	dagu.ExpectTextFileContent("calls.txt", "call\n")
	require.NotContains(t, output, modelKey)
}
