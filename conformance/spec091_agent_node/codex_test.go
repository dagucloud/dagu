// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec091_agent_node_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// codexSettings are the --config arguments that every attempt of codex gets
// after its model catalog, and codexNoTools those of an attempt with no
// built-in tool after them (Spec 091 §The provider codex).
var (
	codexSettings = []string{
		"--config", `web_search="disabled"`,
		"--config", `project_doc_max_bytes=0`,
		"--config", `check_for_update_on_startup=false`,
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
	}
	codexNoTools = []string{
		"--config", `approval_policy="never"`,
		"--config", `default_permissions="dagu"`,
		"--config", `permissions.dagu.filesystem={":root"="deny"}`,
	}
)

// codexArgs returns the arguments of an attempt of codex with no built-in
// tool, with model, the working directory, the --config arguments of the
// adapter and the model catalog in args, and extra after the settings.
func codexArgs(t *testing.T, args []string, model string, effort bool, extra ...string) []string {
	t.Helper()
	provider := slices.IndexFunc(args, func(arg string) bool { return strings.HasPrefix(arg, "model_providers.dagu=") })
	require.Positive(t, provider, "the provider dagu in %q", args)
	catalog := slices.IndexFunc(args, func(arg string) bool { return strings.HasPrefix(arg, "model_catalog_json=") })
	require.Positive(t, catalog, "the model catalog in %q", args)
	want := []string{"exec", "--json", "--ephemeral", "--skip-git-repo-check", "--strict-config", "--cd", flagValue(t, args, "--cd"), "--model", model}
	if effort {
		want = append(want, "--config", `model_reasoning_effort="high"`)
	}
	want = append(want, "--config", `model_provider="dagu"`, "--config", args[provider], "--config", args[catalog])
	want = slices.Concat(want, codexSettings, codexNoTools, extra)
	return append(want, "--", "-")
}

// codexModel is the entry of the model catalog of an attempt that decides
// its tools.
type codexModel struct {
	Slug               string  `json:"slug"`
	ToolMode           string  `json:"tool_mode"`
	ShellType          string  `json:"shell_type"`
	ApplyPatchToolType *string `json:"apply_patch_tool_type"`
}

// catalogModel returns the one model of the catalog that attempt 1 got.
func catalogModel(t *testing.T, p *project) codexModel {
	t.Helper()
	var catalog struct {
		Models []codexModel `json:"models"`
	}
	require.NoError(t, json.Unmarshal([]byte(p.file("catalog.1.txt")), &catalog))
	require.Len(t, catalog.Models, 1)
	return catalog.Models[0]
}

// The command of codex runs codex exec with JSON events, every setting of the
// attempt as a --config argument, and the prompt on stdin, in an empty
// CODEX_HOME with the relay secret in a variable. The last agent message is
// the stdout of the step as written, a step publishes only tool_calls, with
// each MCP tool call of the stream, the stream file keeps the raw stream, and
// the step records the token counts of the turn (Spec 091 §The provider
// codex, §Typed result).
func TestCodexTextResult(t *testing.T) {
	t.Parallel()
	skipCodexLaunch(t)
	p := newProject(t)
	p.start("codex_text.yaml").ExpectExitCode(0)

	argv := p.argv(1)
	require.Equal(t, codexArgs(t, argv, "gpt-5", true, "--config", `developer_instructions="Be brief."`), argv)
	require.Equal(t, codexModel{Slug: "gpt-5", ToolMode: "direct", ShellType: "disabled"}, catalogModel(t, p),
		"the catalog gives the model no tool of the CLI")
	require.Equal(t, "text", p.file("stdin.1.txt"))
	require.Equal(t, "0", p.file("home.1.txt"), "CODEX_HOME holds no login and no config")
	home := p.file("codex_home.1.txt")
	require.Equal(t, home, p.file("user_home.1.txt"), "HOME is the empty folder of the attempt")
	env := strings.Split(p.file("env.1.txt"), "\n")
	require.Contains(t, env, "CODEX_HOME")
	require.Contains(t, env, "MODEL_RELAY_API_KEY")

	p.dagu.ExpectTextFileContent("review.out", `{ "verdict" :  "from the text" }`+"\n")
	p.dagu.ExpectTextFileContent("check.out", `["codex/list_mcp_resources"]`+"\n")
	node := p.node("codex_text", "review")
	require.NotNil(t, node.StepOutputsValue)
	var outputs map[string]any
	require.NoError(t, json.Unmarshal([]byte(*node.StepOutputsValue), &outputs))
	require.Equal(t, []string{"tool_calls"}, slices.Collect(maps.Keys(outputs)), *node.StepOutputsValue)
	stream := p.stream(node)
	require.Contains(t, stream, "this line is not JSON\n")
	require.True(t, strings.HasSuffix(stream, `"reasoning_output_tokens":0}}`+"\n"), stream)
	require.NotNil(t, node.ModelUsage)
	require.Equal(t, []ir.ModelUsage{{Provider: "codex", Model: "gpt-5", Calls: 1, InputTokens: 88, OutputTokens: 56}}, node.ModelUsage.Models)
	require.Equal(t, "codex", node.Step.AgentRun.Provider)
	require.Equal(t, "harness", node.Step.ExecutorConfig.Type)
}

// The prompt is the whole stdin of codex, also one that starts with "-". A
// step with no model, no effort and no system takes the model of the llm
// block of the DAG and passes no other setting (Spec 091 §The provider
// codex, §Model).
func TestCodexPromptOnStdin(t *testing.T) {
	t.Parallel()
	skipCodexLaunch(t)
	p := newProject(t)
	p.start("codex_minimal.yaml").ExpectExitCode(0)

	argv := p.argv(1)
	require.Equal(t, codexArgs(t, argv, "gpt-5", false), argv)
	require.Equal(t, "-quiet is read from stdin", p.file("stdin.1.txt"))
	p.dagu.ExpectTextFileContent("review.out", "done\n")
}

// The skills of a step of codex reach the agent through the tools load_skill
// and read_skill_file of the tool bridge, and developer_instructions lists
// them after the system text. No file of a skill reaches CODEX_HOME.
// tool_calls lists the calls, which start no child run, and the record holds
// the skills and the tools with the source skills (Spec 091 §The provider
// codex, Spec 090 §Use at run time).
func TestCodexSkills(t *testing.T) {
	t.Parallel()
	skipCodexLaunch(t)
	p := newProject(t)
	p.start("codex_skills.yaml").ExpectExitCode(0)

	argv := p.argv(1)
	at := slices.IndexFunc(argv, codexBridgeSetting.MatchString)
	require.Positive(t, at, "the server of the bridge in %q", argv)
	instructions := "developer_instructions=\"Be brief.\\n\\n## Skills\\n\\nThese skills hold instructions. " +
		"Call the tool `load_skill` with a skill name to read the instructions of that skill.\\n\\n" +
		"- review-guide: How to review a change. Use when asked for a review.\""
	require.Equal(t, codexArgs(t, argv, "gpt-5", false, "--config", argv[at], "--config", instructions), argv)
	require.Equal(t, "0", p.file("home.1.txt"), "CODEX_HOME holds no skill")

	var bridge struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
		Calls []struct {
			IsError bool   `json:"isError"`
			Text    string `json:"text"`
		} `json:"calls"`
	}
	require.NoError(t, json.Unmarshal([]byte(p.file("bridge.json")), &bridge))
	var tools []string
	for _, tool := range bridge.Tools {
		tools = append(tools, tool.Name)
	}
	require.ElementsMatch(t, []string{"load_skill", "read_skill_file"}, tools)
	require.Len(t, bridge.Calls, 2)
	require.False(t, bridge.Calls[0].IsError, bridge.Calls[0].Text)
	require.Contains(t, bridge.Calls[0].Text, "<skill_content name=\"review-guide\">\n# Review guide\n")
	require.Contains(t, bridge.Calls[0].Text, "<file>references/checklist.md</file>")
	require.False(t, bridge.Calls[1].IsError, bridge.Calls[1].Text)
	require.Equal(t, "- Tests pass.\n- Names are clear.\n", bridge.Calls[1].Text)

	p.dagu.ExpectTextFileContent("review.out", "done\n")
	p.dagu.ExpectTextFileContent("check.out", `["load_skill","read_skill_file"]`+"\n")
	node := p.node("codex_skills", "review")
	sources := map[string]string{}
	for _, tool := range node.ToolDefinitions {
		sources[tool.Name] = tool.Source
	}
	require.Equal(t, map[string]string{"load_skill": "skills", "read_skill_file": "skills"}, sources)
	require.Len(t, node.SkillDefinitions, 1)
	require.Equal(t, "review-guide", node.SkillDefinitions[0].Name)
	require.NotEmpty(t, node.SkillDefinitions[0].Hash)
	require.Empty(t, node.SubRuns, "a tool of skills starts no child run")
}

// A step of codex with output_schema passes the schema as a file of the
// attempt with --output-schema, after the settings, and passes nothing for
// max_tool_iterations. The file ends with the attempt. The last agent
// message is the typed result: the step writes it as one line of JSON and
// publishes its properties and tool_calls (Spec 091 §Command of codex,
// §Stream of codex, §Typed result).
func TestCodexTypedResult(t *testing.T) {
	t.Parallel()
	skipCodexLaunch(t)
	p := newProject(t)
	p.start("codex_typed.yaml").ExpectExitCode(0)

	argv := p.argv(1)
	schemaFile := flagValue(t, argv, "--output-schema")
	require.Equal(t, codexArgs(t, argv, "gpt-5", false, "--output-schema", schemaFile), argv)
	require.Equal(t, `{"additionalProperties":false,"properties":{"verdict":{"enum":["accept","reject"],"type":"string"}},"required":["verdict"],"type":"object"}`,
		p.file("schema.1.json"))
	require.NoFileExists(t, schemaFile, "the schema file ends with the attempt")
	p.dagu.ExpectTextFileContent("review.out", `{"verdict":"accept"}`+"\n")
	p.dagu.ExpectTextFileContent("check.out", "accept []\n")
}

// A last agent message of codex that is not a value of the schema fails the
// attempt with the kind error and the reason of the check, and the step
// writes no stdout (Spec 091 §Typed result).
func TestCodexTypedResultFailures(t *testing.T) {
	t.Parallel()
	skipCodexLaunch(t)
	for _, tc := range []struct{ scenario, reason string }{
		{"mismatch", "schema_mismatch"},
		{"untyped", "invalid_json"},
	} {
		t.Run(tc.scenario, func(t *testing.T) {
			t.Parallel()
			p := newProject(t)
			result := p.start("codex_typed_failure.yaml", "SCENARIO="+tc.scenario)
			result.ExpectExitCode(1)
			require.Contains(t, result.Stdout()+result.Stderr(), "agent attempt ended error ("+tc.reason+")")
			p.dagu.ExpectTextFileContent("review.out", "")
			p.dagu.ExpectFileContains("review.err", "agent: attempt ended error\n")
		})
	}
}

// An attempt of codex that does not end with an agent message of a completed
// turn fails with the kind error and a reason, writes no stdout, and writes
// one line for the failed attempt to the stderr of the step (Spec 091
// §Detection with codex).
func TestCodexFailureKinds(t *testing.T) {
	t.Parallel()
	skipCodexLaunch(t)
	for _, tc := range []struct{ scenario, reason string }{
		{"failed", "turn_failed"},
		{"crash", "exit"},
		{"silent", "no_result"},
	} {
		t.Run(tc.scenario, func(t *testing.T) {
			t.Parallel()
			p := newProject(t)
			result := p.start("codex_failure.yaml", "SCENARIO="+tc.scenario)
			require.Contains(t, result.Stdout()+result.Stderr(), "agent attempt ended error ("+tc.reason+")")
			p.dagu.ExpectTextFileContent("code.txt", "1\n")
			p.dagu.ExpectTextFileContent("review.out", "")
			require.Equal(t, 1, strings.Count(p.file("review.err"), "agent: attempt ended error\n"))
		})
	}
}

// Each attempt of codex, a retry included, gets a new, empty CODEX_HOME that
// ends with the attempt (Spec 091 §Command of codex, Spec 093 §CLIs).
func TestCodexHomeOfEachAttempt(t *testing.T) {
	t.Parallel()
	skipCodexLaunch(t)
	p := newProject(t)
	p.start("codex_retry.yaml").ExpectExitCode(0)

	require.Equal(t, 2, p.attempts())
	first, second := p.file("codex_home.1.txt"), p.file("codex_home.2.txt")
	require.NotEqual(t, first, second, "a retry gets a new CODEX_HOME")
	for n, home := range []string{first, second} {
		require.Equal(t, "0", p.file(fmt.Sprintf("home.%d.txt", n+1)), "CODEX_HOME holds nothing when the CLI starts")
		require.NoDirExists(t, home, "CODEX_HOME ends with the attempt")
	}
	p.dagu.ExpectTextFileContent("review.out", "done\n")
}

// The shell tool gives the model the shell of codex: its working directory,
// the working directory of the step, is an untrusted project of codex, so
// the CLI runs only a command that a rule of CODEX_HOME allows. A deny
// pattern forbids. The catalog gives no patch tool (Spec 091 §Built-in
// tools of codex).
func TestCodexShell(t *testing.T) {
	t.Parallel()
	skipCodexLaunch(t)
	p := newProject(t)
	p.start("codex_shell.yaml").ExpectExitCode(0)

	argv := p.argv(1)
	dir := flagValue(t, argv, "--cd")
	require.Equal(t, p.file("workdir.1.txt"), dir, "the CLI runs in the working directory of the step")
	require.Contains(t, argv, "projects={"+strconv.Quote(dir)+`={trust_level="untrusted"}}`)
	require.Contains(t, argv, `sandbox_mode="read-only"`)
	require.Equal(t, codexModel{Slug: "gpt-5", ToolMode: "direct", ShellType: "unified_exec"}, catalogModel(t, p))
	require.Equal(t, `prefix_rule(pattern=["git","status"], decision="allow")
prefix_rule(pattern=["git","diff"], decision="allow")
prefix_rule(pattern=["git","diff","--cached"], decision="forbidden")
`, p.file("rules.1.txt"))
	p.dagu.ExpectTextFileContent("review.out", "done\n")
}

// write and edit give the model the patch tool of codex, with no sandbox and
// no approval, and no shell (Spec 091 §Built-in tools of codex).
func TestCodexPatchTool(t *testing.T) {
	t.Parallel()
	skipCodexLaunch(t)
	p := newProject(t)
	p.start("codex_patch.yaml").ExpectExitCode(0)

	argv := p.argv(1)
	require.Contains(t, argv, `approval_policy="never"`)
	require.Contains(t, argv, `sandbox_mode="danger-full-access"`)
	freeform := "freeform"
	require.Equal(t, codexModel{Slug: "gpt-5", ToolMode: "direct", ShellType: "disabled", ApplyPatchToolType: &freeform}, catalogModel(t, p))
	p.dagu.ExpectTextFileContent("review.out", "done\n")
}

// codex cannot turn on shell with write and edit, and has no read or search:
// dagu validate names each such tool. A shell pattern with a "*" that is not
// its final word fails the step before the CLI starts, since codex matches
// no wildcard there (Spec 091 §Built-in tools of codex).
func TestCodexBuiltinRefused(t *testing.T) {
	t.Parallel()
	result := harness.NewRunner(t).Run("validate", "invalid_codex_tools.yaml")
	result.ExpectNonZeroExitCode()
	output := result.Stdout() + result.Stderr()
	require.Contains(t, output, `with.tools.builtin.write': the provider "codex" cannot turn on the built-in tool "write" with "shell"`)
	require.Contains(t, output, `with.tools.builtin.edit': the provider "codex" cannot turn on the built-in tool "edit" with "shell"`)

	skipCodexLaunch(t)
	p := newProject(t)
	result = p.start("codex_shell_wildcard.yaml")
	result.ExpectNonZeroExitCode()
	output = result.Stdout() + result.Stderr()
	require.Contains(t, output, "agent attempt ended error (command)")
	require.Contains(t, output, `"git * --force"`)
	require.Zero(t, p.attempts(), "the CLI did not start")
}

// On Windows, a step of codex on a valid model connection fails before its
// CLI starts, with an error that says this version does not run codex
// there (Spec 091 §Status).
func TestCodexRefusedOnWindows(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "windows" {
		t.Skip("the refusal applies to Windows only")
	}
	p := newProject(t)
	result := p.start("codex_minimal.yaml")
	result.ExpectNonZeroExitCode()
	require.Contains(t, result.Stdout()+result.Stderr(), `this version of Dagu does not run the provider "codex" on Windows`)
	require.Zero(t, p.attempts(), "the CLI did not start")
}
