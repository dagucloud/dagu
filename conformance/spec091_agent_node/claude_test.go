// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec091_agent_node_test

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/skill"
)

// The command of claude has the flags of Spec 091 in their order, with no
// --bare, and the MCP config of an attempt with no DAG tool has no server,
// only its owner reads it, and it ends with the attempt. A step with
// output_schema writes the typed result to stdout as one line of JSON, and
// publishes its properties and tool_calls. A step with a built-in tool runs
// the CLI in its working directory. The saved step is the agent.run step
// with its template, compiled to harness.run (Spec 091 §Flags of the claude
// provider, §Typed result, §Working directory, §The action).
func TestClaudeFlags(t *testing.T) {
	t.Parallel()
	p := newProject(t, "claude")
	p.start("flags.yaml").ExpectExitCode(0)

	argv := p.argv(1)
	mcpConfig := flagValue(t, argv, "--mcp-config")
	require.Equal(t, "typed p-42", p.file("stdin.1.txt"), "the prompt is the whole stdin")
	require.Equal(t, []string{
		"-p",
		"--output-format", "stream-json", "--verbose",
		"--no-session-persistence",
		"--permission-mode", "dontAsk",
		"--model", "claude-sonnet-4-6",
		"--effort", "high",
		"--append-system-prompt", "Be brief.",
		"--tools", "Read,Grep,Glob,Bash",
		"--allowedTools", "Read", "Grep", "Glob", "Bash(git diff *)",
		"--disallowedTools", "Bash(git push *)",
		"--strict-mcp-config", "--mcp-config", mcpConfig,
		"--max-turns", "7",
		"--json-schema", `{"additionalProperties":false,"properties":{"verdict":{"enum":["accept","reject"],"type":"string"}},"required":["verdict"],"type":"object"}`,
		"--setting-sources", "user",
	}, argv)
	require.JSONEq(t, `{"mcpServers":{}}`, p.file("mcp.1.json"))
	if runtime.GOOS != "windows" {
		require.Equal(t, "-r--------", p.file("mcp.1.mode"))
	}
	require.NoFileExists(t, mcpConfig, "the MCP config ends with the attempt")
	project, err := os.Stat(p.dagu.ProjectPath("."))
	require.NoError(t, err)
	workDir, err := os.Stat(p.file("workdir.1.txt"))
	require.NoError(t, err)
	require.True(t, os.SameFile(project, workDir), "the CLI runs in the working directory of the step")

	p.dagu.ExpectTextFileContent("review.out", `{"verdict":"accept"}`+"\n")
	p.dagu.ExpectTextFileContent("check.out", `accept ["search"]`+"\n")

	step := p.node("flags", "review").Step
	require.NotNil(t, step.AgentRun)
	require.Equal(t, "claude", step.AgentRun.Provider)
	require.Equal(t, "anthropic-main", step.AgentRun.Connection)
	require.Equal(t, "claude-sonnet-4-6", step.AgentRun.Model)
	require.Equal(t, "typed ${PATCH_ID}", step.AgentRun.Prompt, "the saved step keeps the template")
	require.Equal(t, "harness", step.ExecutorConfig.Type)
}

// A flag is absent when its key is absent; --tools is always present, empty
// when the step has no built-in tool. A step with no model takes the model
// of the llm block of the DAG (Spec 091 §Flags of the claude provider,
// §Model).
func TestClaudeFlagsMinimal(t *testing.T) {
	t.Parallel()
	p := newProject(t, "claude")
	p.start("minimal.yaml").ExpectExitCode(0)

	argv := p.argv(1)
	require.Equal(t, []string{
		"-p",
		"--output-format", "stream-json", "--verbose",
		"--no-session-persistence",
		"--permission-mode", "dontAsk",
		"--model", "claude-sonnet-4-6",
		"--tools", "",
		"--strict-mcp-config", "--mcp-config", flagValue(t, argv, "--mcp-config"),
		"--setting-sources", "user",
	}, argv)
}

// A step with no output_schema writes the text of the result to stdout as
// written, reads no JSON from it, and publishes only tool_calls. tool_calls
// lists each tool_use of the stream but StructuredOutput, with the names of
// Spec 091. With no system, the built-in tools come right after the model,
// with every allow and deny rule. The stderr shows the calls. The stream file
// next to the stdout log keeps the raw stream, the line that is not JSON
// included (Spec 091 §Typed result, §Flags of the claude provider, §Live
// progress).
func TestClaudeTextResult(t *testing.T) {
	t.Parallel()
	p := newProject(t, "claude")
	p.start("text.yaml").ExpectExitCode(0)

	argv := p.argv(1)
	require.Equal(t, []string{
		"-p",
		"--output-format", "stream-json", "--verbose",
		"--no-session-persistence",
		"--permission-mode", "dontAsk",
		"--model", "claude-sonnet-4-6",
		"--tools", "Read,Grep,Glob,Bash",
		"--allowedTools", "Read", "Grep", "Glob", "Bash(git diff *)",
		"--disallowedTools", "Bash(git push *)",
		"--strict-mcp-config", "--mcp-config", flagValue(t, argv, "--mcp-config"),
		"--setting-sources", "user",
	}, argv)

	p.dagu.ExpectTextFileContent("review.out", `{ "verdict" :  "from the text" }`+"\n")
	p.dagu.ExpectTextFileContent("check.out", `["read","search","search","shell","docs__search","WebFetch"]`+"\n")
	node := p.node("text", "review")
	require.Equal(t, "[Read]\n[Grep]\n[Glob]\n[Bash]\n[docs__search]\n[WebFetch]\n", p.log(node.Stderr))
	require.NotNil(t, node.StepOutputsValue)
	var outputs map[string]any
	require.NoError(t, json.Unmarshal([]byte(*node.StepOutputsValue), &outputs))
	require.Equal(t, []string{"tool_calls"}, slices.Collect(maps.Keys(outputs)), *node.StepOutputsValue)
	stream := p.stream(node)
	require.Contains(t, stream, "this line is not JSON\n")
	require.Contains(t, stream, `"subtype":"init"`)
	require.True(t, strings.HasSuffix(stream, `"result":"{ \"verdict\" :  \"from the text\" }"}`+"\n"), stream)
}

// An unusable typed result fails the attempt with the kind error and a
// reason, and the step writes no stdout (Spec 091 §Typed result).
func TestClaudeTypedResultFailures(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ scenario, reason string }{
		{"duplicate", "invalid_json"},
		{"unknown", "schema_mismatch"},
		{"mismatch", "schema_mismatch"},
		{"untyped", "no_result"},
		{"retries", "schema_mismatch"},
	} {
		t.Run(tc.scenario, func(t *testing.T) {
			t.Parallel()
			p := newProject(t, "claude")
			result := p.start("typed_failure.yaml", "SCENARIO="+tc.scenario)
			result.ExpectExitCode(1)
			require.Contains(t, result.Stdout()+result.Stderr(), "agent attempt ended error ("+tc.reason+")")
			p.dagu.ExpectTextFileContent("review.out", "")
			p.dagu.ExpectFileContains("review.err", "agent: attempt ended error\n")
		})
	}
}

// Each attempt has a failure kind: auth_required gives the step exit code
// 77, rate_limited 75, and error the exit code of the CLI, or 1. The kind
// comes from the error of the last assistant message, the api_error_status
// of the result, or the text of the result as a fallback. The step writes
// one line for the failed attempt to its stderr (Spec 091 §Failure kinds).
func TestClaudeFailureKinds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		scenario, kind, reason, code string
	}{
		{"auth", "auth_required", "auth_required", "77"},
		{"auth-status", "auth_required", "auth_required", "77"},
		{"auth-text", "auth_required", "auth_required", "77"},
		{"rate", "rate_limited", "rate_limited", "75"},
		{"rate-status", "rate_limited", "rate_limited", "75"},
		{"rate-text", "rate_limited", "rate_limited", "75"},
		{"max-turns", "error", "max_tool_iterations", "1"},
		{"during", "error", "error_during_execution", "1"},
		{"crash", "error", "exit", "3"},
		{"silent", "error", "no_result", "1"},
		{"success-exit", "error", "exit", "2"},
	} {
		t.Run(tc.scenario, func(t *testing.T) {
			t.Parallel()
			p := newProject(t, "claude")
			result := p.start("failure.yaml", "SCENARIO="+tc.scenario)
			require.Contains(t, result.Stdout()+result.Stderr(), "agent attempt ended "+tc.kind+" ("+tc.reason+")")
			p.dagu.ExpectTextFileContent("code.txt", tc.code+"\n")
			require.Equal(t, 1, strings.Count(p.file("review.err"), "agent: attempt ended "+tc.kind+"\n"))
		})
	}
}

// timeout_sec stops the CLI of each provider, and the attempt fails with
// the kind error (Spec 091 §Keys and flags of claude, §The provider codex,
// §Failure kinds). The fake prints its first event and then waits until it
// is stopped, as codex does when its provider does not answer, so the run
// ends only through the timeout; the limit leaves room for the start of the
// attempt on a slow runner.
func TestTimeout(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		fixture, dag, event string
	}{
		{"timeout.yaml", "timeout", `"subtype":"init"`},
		{"codex_timeout.yaml", "codex_timeout", `"type":"thread.started"`},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			t.Parallel()
			p := newProject(t, "claude", "codex")
			result := p.start(tc.fixture)
			result.ExpectNonZeroExitCode()
			require.Contains(t, result.Stdout()+result.Stderr(), "step timed out")
			require.Equal(t, 1, p.attempts(), "the CLI started")
			node := p.node(tc.dag, "review")
			require.Contains(t, p.stream(node), tc.event, "the CLI ran until the timeout")
			p.dagu.ExpectFileContains("review.err", "agent: attempt ended error\n")
		})
	}
}

// retry_policy never retries auth_required, also when its exit_code selects
// 77, and retries rate_limited and error as for any step. Each retry is a
// new attempt with its own MCP config, and the stream file keeps the stream
// of each attempt (Spec 091 §Failure kinds).
func TestClaudeRetryPolicy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		scenario string
		attempts int
		exitCode int
	}{
		{"auth", 1, 1},
		{"rate-then-ok", 2, 0},
		{"crash", 2, 1},
	} {
		t.Run(tc.scenario, func(t *testing.T) {
			t.Parallel()
			p := newProject(t, "claude")
			p.start("retry.yaml", "SCENARIO="+tc.scenario).ExpectExitCode(tc.exitCode)
			require.Equal(t, tc.attempts, p.attempts())
			if tc.attempts < 2 {
				return
			}
			first, second := p.argv(1), p.argv(2)
			require.NotEqual(t, flagValue(t, first, "--mcp-config"), flagValue(t, second, "--mcp-config"))
			stream := p.stream(p.node("retry", "review"))
			require.Equal(t, 2, strings.Count(stream, `"subtype":"init"`), stream)
		})
	}
}

// A step with no model connection of a CLI that agent.run cannot run on its
// own sign-in fails dagu validate with connection_required, and a run of it
// fails with it before its first step (Spec 091 §Status, §Model).
func TestNeedsAConnection(t *testing.T) {
	t.Parallel()
	const refused = "field 'steps.review.with.connection': connection_required"
	p := newProject(t, "droid")
	result := p.dagu.RunWithEnv(p.env, "validate", "no_connection.yaml")
	result.ExpectExitCode(1)
	require.Contains(t, result.Stdout()+result.Stderr(), refused)

	result = p.start("no_connection.yaml")
	result.ExpectNonZeroExitCode()
	require.Contains(t, result.Stdout()+result.Stderr(), refused)
	p.dagu.ExpectNoFile("prepared.txt")
	require.Zero(t, p.attempts(), "the CLI did not start")
}

// A step of claude or codex with no model connection runs on the sign-in
// that its CLI has on the host, and nothing else of the folder of the
// sign-in reaches the CLI. With ai.require_connections, no step of the run
// starts (Spec 093 §The own sign-in with agent.run, §Policy).
func TestOwnSignIn(t *testing.T) {
	t.Parallel()
	signIn := t.TempDir()
	for _, name := range []string{"auth.json", "config.toml", "AGENTS.md"} {
		require.NoError(t, os.WriteFile(filepath.Join(signIn, name), nil, 0o600))
	}
	if err := os.Symlink(signIn, filepath.Join(t.TempDir(), "link")); err != nil {
		t.Skipf("the system does not let the test create a link: %v", err)
	}
	p := newProject(t, "claude", "codex")
	p.start("own_sign_in.yaml", "SIGN_IN="+signIn).ExpectExitCode(0)

	env := strings.Split(p.file("env.1.txt"), "\n")
	require.Equal(t, signIn, p.file("sign_in.1.txt"))
	require.NotContains(t, env, "ANTHROPIC_BASE_URL")
	require.NotContains(t, env, "ANTHROPIC_API_KEY")
	require.NotContains(t, p.argv(1), "--model")
	require.Equal(t, "auth.json\ndagu.config.toml", p.file("home.2.txt"))
	require.Equal(t, filepath.Join(signIn, "auth.json"), p.file("sign_in.2.txt"))
	require.NotContains(t, strings.Split(p.file("env.2.txt"), "\n"), "MODEL_RELAY_API_KEY")
	require.NoFileExists(t, p.file("codex_home.2.txt"))
	require.FileExists(t, filepath.Join(signIn, "auth.json"))

	result := p.dagu.RunWithEnv(p.env, "start", "--config", p.dagu.ProjectPath("config_require_connections.yaml"), "own_sign_in.yaml", "--", "SIGN_IN="+signIn)
	result.ExpectNonZeroExitCode()
	result.ExpectStderrContains(`step "claude": field 'with.connection': connection_required`, `step "codex": field 'with.connection': connection_required`)
	require.Equal(t, 2, p.attempts(), "no CLI started")
}

// A step with skills mounts the whole folder of each skill, with the
// original bytes of SKILL.md, in the agent directory, which claude gets as
// its config directory beside the tool Skill. The directory ends with the
// attempt, and the record of the step lists each skill with its hash (Spec
// 091 §Skills).
func TestClaudeSkills(t *testing.T) {
	t.Parallel()
	p := newProject(t, "claude")
	p.start("skills.yaml").ExpectExitCode(0)

	p.dagu.ExpectTextFileContent("mounted.txt",
		"review-guide/SKILL.md\nreview-guide/assets/logo.txt\nreview-guide/references/checklist.md\n")
	original, err := fileutil.ReadFile(p.dagu.ProjectPath("skills/review-guide/SKILL.md"))
	require.NoError(t, err)
	require.Equal(t, string(original), p.file("mounted-review-guide.md"))

	argv := p.argv(1)
	agentDir := p.file("skills_dir.txt")
	require.Equal(t, []string{
		"-p",
		"--output-format", "stream-json", "--verbose",
		"--no-session-persistence",
		"--permission-mode", "dontAsk",
		"--model", "claude-sonnet-4-6",
		"--tools", "Skill",
		"--allowedTools", "Skill",
		"--strict-mcp-config", "--mcp-config", flagValue(t, argv, "--mcp-config"),
		"--setting-sources", "user",
	}, argv)
	require.NoDirExists(t, agentDir, "the agent directory ends with the attempt")

	skills := p.node("skills", "review").SkillDefinitions
	require.Len(t, skills, 1)
	require.Equal(t, "review-guide", skills[0].Name)
	require.Equal(t, "How to review a change. Use when asked for a review.", skills[0].Description)
	require.NotEmpty(t, skills[0].Hash)
}

// A step mounts each skill as the skills directory holds it when the step
// starts: a step before the agent step edits the skill, and the agent gets
// the edited SKILL.md. The record names the version that the step mounted
// (Spec 090 §Skill list, Spec 091 §Skills).
func TestClaudeSkillChanged(t *testing.T) {
	t.Parallel()
	p := newProject(t, "claude")
	p.start("skills_changed.yaml").ExpectExitCode(0)

	edited, err := fileutil.ReadFile(p.dagu.ProjectPath("skills/review-guide/SKILL.md"))
	require.NoError(t, err)
	require.Contains(t, string(edited), "Edited after the run started.")
	require.Equal(t, string(edited), p.file("mounted-review-guide.md"))

	node := p.node("skills_changed", "review")
	loaded, mounted := node.Step.AgentRun.CLI.Skills, node.SkillDefinitions
	require.Len(t, loaded, 1)
	require.Len(t, mounted, 1)
	now, err := skill.Read(p.dagu.ProjectPath("skills/review-guide"))
	require.NoError(t, err)
	require.Equal(t, now.Hash, mounted[0].Hash, "the record names the edited version")
	require.NotEqual(t, loaded[0].Hash, now.Hash)
}

// A skill that no longer exists when the step starts fails the attempt with
// skills_mount before the CLI starts, and the error names the skill (Spec
// 091 §Skills).
func TestClaudeSkillRemoved(t *testing.T) {
	t.Parallel()
	p := newProject(t, "claude")
	result := p.start("skills_removed.yaml")
	result.ExpectNonZeroExitCode()
	require.Contains(t, result.Stdout()+result.Stderr(),
		`agent attempt ended error (skills_mount): skill "review-guide" no longer exists in the skills directory`)
	require.Zero(t, p.attempts(), "the CLI did not start")
}
