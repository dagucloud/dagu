// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package spec067_harness tests the harness executor through the Dagu binary.
package spec067_harness_test

import (
	"fmt"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/stretchr/testify/require"
)

func TestHarnessLive(t *testing.T) {
	t.Parallel()

	t.Run("implicit working directory remains runnable", func(t *testing.T) {
		t.Parallel()
		dagu := harness.NewRunner(t)
		writeFakeHarnessScripts(dagu)
		dagu.WriteFile("implicit.yaml", fmt.Sprintf(`harnesses:
  fake:
    binary: sh
    prefix_args: [%q]
steps:
  - id: review
    action: harness.run
    with:
      provider: fake
      prompt: Review this repository.
`, dagu.ProjectPath("scripts/fake_ok.sh")))
		result := dagu.Run("start", "implicit.yaml")
		result.ExpectExitCode(0)
		require.Contains(t, stepStdout(t, result.Stdout(), 0), "ARG:Review this repository.")
	})

	// Each string of with.args is one argument, as written, after the flags
	// that Dagu builds from the other keys.
	t.Run("args pass as written", func(t *testing.T) {
		t.Parallel()
		dagu := harness.NewRunner(t)
		writeFakeHarnessScripts(dagu)
		dagu.WriteFile("args.yaml", fmt.Sprintf(`harnesses:
  fake:
    binary: sh
    prefix_args: [%q]
    prompt_position: after_flags
    option_flags: {model: --llm}
steps:
  - id: review
    action: harness.run
    with:
      provider: fake
      model: small
      prompt: Review this repository.
      args: ["--max-turns", "007", "two words"]
`, dagu.ProjectPath("scripts/fake_ok.sh")))
		result := dagu.Run("start", "args.yaml")
		result.ExpectExitCode(0)
		requireLines(t, stepStdout(t, result.Stdout(), 0),
			"ARG:--llm",
			"ARG:small",
			"ARG:--max-turns",
			"ARG:007",
			"ARG:two words",
			"ARG:Review this repository.",
			"STDIN:",
		)
	})

	t.Run("invocation and fallback", func(t *testing.T) {
		t.Parallel()

		dagu := harness.NewRunner(t)
		env := writeFakeHarnessScripts(dagu)
		result := dagu.RunWithEnv(env, "start", "happy_path.yaml")
		result.ExpectExitCode(0)

		// arg_mode (prompt_mode: arg, default prompt_position: before_flags):
		// the prompt comes first, then flags sorted by key -- "label" (mapped
		// to --tag via option_flags) before "verbose" (a bare flag, since
		// true).
		argMode := stepStdout(t, result.Stdout(), 0)
		requireLines(t, argMode,
			"ARG:hello from arg mode",
			"ARG:--tag",
			"ARG:build",
			"ARG:--verbose",
			"STDIN:",
		)

		// flag_mode (prompt_mode: flag, prompt_position: after_flags):
		// flags first, then --prompt <value>; with.stdin is piped to the
		// process's stdin.
		flagMode := stepStdout(t, result.Stdout(), 1)
		requireLines(t, flagMode,
			"ARG:--priority",
			"ARG:5",
			"ARG:--prompt",
			"ARG:flag prompt text",
			"STDIN:piped script text",
		)

		// stdin_mode (prompt_mode: stdin): no argv at all; the prompt and
		// with.stdin are joined with a blank line and both piped to stdin.
		stdinMode := stepStdout(t, result.Stdout(), 2)
		requireLines(t, stdinMode,
			"STDIN:stdin-mode prompt",
			"",
			"stdin-mode script",
		)

		// dash_mode (flag_style: single_dash): a custom flag becomes -count
		// 3, not --count 3.
		dashMode := stepStdout(t, result.Stdout(), 3)
		requireLines(t, dashMode,
			"ARG:dash prompt",
			"ARG:-count",
			"ARG:3",
			"STDIN:",
		)

		// fallback_success: the primary provider (fake_fail.sh) fails, so
		// the step retries with.fallback[0] (fake_backup, fake_ok.sh) and
		// the step as a whole succeeds. The primary's own stderr and the
		// wrapper's own "trying fallback" message both land in the step's
		// stderr; the final stdout is the fallback provider's own output.
		fallbackStdout := stepStdout(t, result.Stdout(), 4)
		requireLines(t, fallbackStdout, "ARG:trying fallback", "STDIN:")
		fallbackStderr := stepStderr(t, result.Stdout(), 0) // the only step in this fixture that writes any stderr
		requireContainsAll(t, fallbackStderr,
			"fake_fail: simulated failure",
			"harness: attempt 1/2 with fake_primary failed; trying fallback 2/2 with fake_backup",
		)
	})

	t.Run("process and binary errors", func(t *testing.T) {
		t.Parallel()

		dagu := harness.NewRunner(t)
		env := writeFakeHarnessScripts(dagu)
		result := dagu.RunWithEnv(env, "start", "error_scenarios.yaml")
		result.ExpectNonZeroExitCode()

		// no_fallback_fail: fake_fail.sh's own exit code (7) becomes the
		// step's exit code, and its stderr is captured as usual -- this is
		// a real process that ran and failed, not a wrapper validation
		// error.
		require.Contains(t, stepStderr(t, result.Stdout(), 0), "fake_fail: simulated failure")
		require.Contains(t, result.Stdout(), "exit status 7")

		// missing_binary: the configured binary path does not exist, so the
		// step fails before any process starts, with a distinct
		// "harness: failed to resolve binary" error (no stdout/stderr log
		// of a process that never ran).
		require.Contains(t, result.Stdout(), "harness: failed to resolve binary")
		require.Contains(t, result.Stdout(), "does_not_exist.sh")
	})

	t.Run("declared output", func(t *testing.T) {
		t.Parallel()

		dagu := harness.NewRunner(t)
		env := writeFakeHarnessScripts(dagu)
		result := dagu.RunWithEnv(env, "start", "downstream_reference.yaml")
		result.ExpectExitCode(0)

		require.Equal(t, "named=ARG:hello\nSTDIN:\n", stepStdout(t, result.Stdout(), 1),
			"output: NAME trims one trailing newline from the captured stdout")
	})
}

// TestHarnessValidation covers dagu validate for the harness executor.
// Unlike the remote actions in specs 060-066, harness is a built-in
// executor: dagu validate resolves its provider configuration (a known
// built-in provider name, a defined custom harnesses entry, or an error) and
// its harnesses: definitions fully, without any network access, since both
// live in this binary and the DAG file itself. The one thing it does NOT
// check is whether the configured binary actually exists -- that is a
// runtime-only concern (see TestHarnessLive's missing_binary case).
func TestHarnessValidation(t *testing.T) {
	t.Parallel()

	t.Run("implicit working directory warns without failing", func(t *testing.T) {
		t.Parallel()
		dagu := harness.NewRunner(t)
		definition := `steps:
  - id: review
    action: harness.run
    with:
      provider: claude
      prompt: Review this repository.
`
		dagu.WriteFile("implicit.yaml", definition)
		result := dagu.Run("validate", "implicit.yaml")
		result.ExpectExitCode(0)
		result.ExpectStderrContains("has no explicit working_dir")
		dagu.WriteFile("configured.yaml", "working_dir: .\n"+definition)
		result = dagu.Run("validate", "configured.yaml")
		result.ExpectExitCode(0)
		require.NotContains(t, result.Stderr(), "has no explicit working_dir")
	})

	t.Run("model output in a shell command warns without failing", func(t *testing.T) {
		t.Parallel()
		dagu := harness.NewRunner(t)
		const producer = `working_dir: .
steps:
  - id: triage
    action: harness.run
    with:
      provider: claude
      prompt: Triage this report.
    output_schema:
      type: object
      properties:
        summary: { type: string }
`
		dagu.WriteFile("in_run.yaml", producer+`  - id: page
    depends: [triage]
    run: ./page.sh '${triage.output.summary}'
`)
		result := dagu.Run("validate", "in_run.yaml")
		result.ExpectExitCode(0)
		result.ExpectStderrContains("${triage.output.summary} writes model output into a shell command")

		dagu.WriteFile("in_env.yaml", producer+`  - id: page
    depends: [triage]
    env:
      - SUMMARY: ${triage.output.summary}
    run: ./page.sh "$SUMMARY"
`)
		result = dagu.Run("validate", "in_env.yaml")
		result.ExpectExitCode(0)
		require.NotContains(t, result.Stderr(), "model output")
	})

	t.Run("host directory does not suppress container warning", func(t *testing.T) {
		t.Parallel()
		dagu := harness.NewRunner(t)
		dagu.WriteFile("container.yaml", `working_dir: .
steps:
  - id: review
    action: harness.run
    container: {image: alpine}
    with:
      provider: claude
      prompt: Review this repository.
`)
		result := dagu.Run("validate", "container.yaml")
		result.ExpectExitCode(0)
		result.ExpectStderrContains("has no explicit container.working_dir")
	})

	t.Run("a well-formed harness step and its custom harnesses: definitions pass validate", func(t *testing.T) {
		t.Parallel()

		dagu := harness.NewRunner(t)
		result := dagu.Run("validate", "happy_path.yaml")
		result.ExpectExitCode(0)
		// A key that passes to the CLI as a flag still works, deprecated.
		result.ExpectStderrContains(`Step "arg_mode": with.verbose is deprecated. Pass the option of the CLI in args.`)
	})

	invalidCases := []struct {
		name       string
		file       string
		wantStderr string
	}{
		{
			name:       "both prompt sources missing",
			file:       "invalid_missing_prompt.yaml",
			wantStderr: "with.prompt is required when with.prompt_files is not supplied",
		},
		{
			name:       "with.provider names neither a built-in nor a defined custom harness",
			file:       "invalid_unknown_provider.yaml",
			wantStderr: `Step "unknown_provider" with: unknown provider "totally-bogus-provider"`,
		},
		{
			name:       "with.binary is rejected in favor of a named harnesses entry",
			file:       "invalid_binary_in_with.yaml",
			wantStderr: "config.binary is not supported",
		},
		{
			name:       "with.prompt_args is rejected in favor of a named harnesses entry",
			file:       "invalid_prompt_args_in_with.yaml",
			wantStderr: "config.prompt_args is not supported",
		},
		{
			name:       "with.mcp_servers is refused for a CLI without an MCP adapter",
			file:       "invalid_mcp_servers_in_with.yaml",
			wantStderr: `harness provider "fake_ok" cannot use mcp_servers: Dagu has no MCP adapter for fake_ok`,
		},
		{
			name:       "a key that passes to the CLI as a flag beside with.args",
			file:       "invalid_flag_key_beside_args.yaml",
			wantStderr: "field 'with.verbose': beside args, pass each option of the CLI in args",
		},
		{
			name:       "session_config in DAG-level harness defaults",
			file:       "invalid_dag_session_config.yaml",
			wantStderr: "declare session_config on each harness.run step with with.session_config",
		},
		{
			name:       "a harnesses: definition missing binary",
			file:       "invalid_harness_def_missing_binary.yaml",
			wantStderr: "binary is required",
		},
		{
			name:       "a harnesses: definition with an unsupported prompt_mode",
			file:       "invalid_harness_def_bad_prompt_mode.yaml",
			wantStderr: "prompt_mode must be one of: arg, flag, stdin",
		},
		{
			name:       "prompt_mode: flag without prompt_flag",
			file:       "invalid_harness_def_prompt_flag_required.yaml",
			wantStderr: "prompt_flag is required when prompt_mode is flag",
		},
		{
			name:       "prompt_flag set when prompt_mode is not flag",
			file:       "invalid_harness_def_prompt_flag_not_allowed.yaml",
			wantStderr: "prompt_flag is only valid when prompt_mode is flag",
		},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dagu := harness.NewRunner(t)
			result := dagu.Run("validate", tc.file)
			result.ExpectNonZeroExitCode()
			result.ExpectStderrContains(tc.wantStderr)
		})
	}
}

// TestHarnessSkillsValidation covers dagu validate for with.skills. Installing
// a skill needs the network, so only the load-time checks are covered here.
func TestHarnessSkillsValidation(t *testing.T) {
	t.Parallel()

	const skill = `
        - source: obra/superpowers@22f0b463e7a5e579904dd6211a520321035526f7
          name: test-driven-development
`
	step := func(with string) string {
		return "working_dir: .\nsteps:\n  - id: implement\n    action: harness.run\n" + with
	}

	t.Run("supported providers and fallbacks pass validate", func(t *testing.T) {
		t.Parallel()
		dagu := harness.NewRunner(t)
		dagu.WriteFile("skills.yaml", step(`    with:
      provider: claude
      fallback:
        - provider: codex
      prompt: Implement the plan.
      skills:`+skill))
		dagu.Run("validate", "skills.yaml").ExpectExitCode(0)
	})

	invalidCases := []struct {
		name       string
		definition string
		wantStderr string
	}{
		{
			name: "source is not GitHub owner/repo",
			definition: step(`    with:
      provider: claude
      prompt: hi
      skills:
        - source: https://github.com/obra/superpowers
          name: test-driven-development
`),
			wantStderr: "skills[0].source must be GitHub owner/repo",
		},
		{
			name: "abbreviated commit",
			definition: step(`    with:
      provider: claude
      prompt: hi
      skills:
        - source: obra/superpowers@22f0b46
          name: test-driven-development
`),
			wantStderr: "skills[0].source must be GitHub owner/repo",
		},
		{
			name: "custom harnesses provider",
			definition: `working_dir: .
harnesses:
  mycli:
    binary: mycli
steps:
  - id: implement
    action: harness.run
    with:
      provider: mycli
      prompt: hi
      skills:` + skill,
			wantStderr: `harness skills from GitHub are not supported for provider "mycli"`,
		},
		{
			name: "skills on a fallback provider",
			definition: step(`    with:
      provider: claude
      prompt: hi
      fallback:
        - provider: codex
          skills:
            - source: obra/superpowers
              name: test-driven-development
`),
			wantStderr: "declare skills on the step",
		},
		{
			name: "containerized step",
			definition: step(`    container: {image: alpine, working_dir: /repo}
    with:
      provider: claude
      prompt: hi
      skills:` + skill),
			wantStderr: "skills require host-local harness execution",
		},
		{
			name: "managed OpenCode",
			definition: step(`    with:
      provider: opencode
      managed: true
      prompt: hi
      skills:` + skill),
			wantStderr: "harness skills do not support managed OpenCode",
		},
		{
			name: "DAG-level harness defaults",
			definition: `working_dir: .
harness:
  provider: claude
  skills:
    - source: obra/superpowers
      name: test-driven-development
steps:
  - id: implement
    action: harness.run
    with:
      prompt: hi
`,
			wantStderr: "declare skills on each harness.run step with with.skills",
		},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dagu := harness.NewRunner(t)
			dagu.WriteFile("skills.yaml", tc.definition)
			result := dagu.Run("validate", "skills.yaml")
			result.ExpectNonZeroExitCode()
			result.ExpectStderrContains(tc.wantStderr)
		})
	}
}

// A harness.run step names skills of the skills directory for any provider
// that runs on this host. Before the attempt, Dagu copies each skill into the
// shared skills folder of the working directory, for a provider that has no
// folder of its own, and the prompt ends with the path of each SKILL.md.
func TestHarnessProjectSkills(t *testing.T) {
	t.Parallel()
	dagu := harness.NewRunner(t)
	writeFakeHarnessScripts(dagu)
	dagu.WriteFile("skills/refund-policy/SKILL.md", "---\nname: refund-policy\ndescription: Refund rules. Use when a customer asks for a refund.\n---\nRefund within 30 days.\n")
	dagu.WriteFile("agent/keep.txt", "")
	dagu.WriteFile("reply.yaml", fmt.Sprintf(`harnesses:
  fake:
    binary: sh
    prefix_args: [%q]
working_dir: %q
steps:
  - id: reply
    action: harness.run
    with:
      provider: fake
      prompt: Draft the reply.
      skills: [refund-policy]
`, dagu.ProjectPath("scripts/fake_ok.sh"), dagu.ProjectPath("agent")))
	// The skills directory is the folder skills of the DAGs directory.
	env := []string{"DAGU_DAGS_DIR=" + dagu.ProjectPath(".")}
	result := dagu.RunWithEnv(env, "start", "reply.yaml")
	result.ExpectExitCode(0)
	skillFile := filepath.Join(dagu.ProjectPath("agent"), ".agents", "skills", "refund-policy", "SKILL.md")
	requireContainsAll(t, stepStdout(t, result.Stdout(), 0), "ARG:Draft the reply.", "refund-policy at "+skillFile)
	dagu.ExpectFileContains("agent/.agents/skills/refund-policy/SKILL.md", "Refund within 30 days.")
}

func TestHarnessPromptFiles(t *testing.T) {
	t.Parallel()

	t.Run("ordered composition and substitution from authored directory", func(t *testing.T) {
		t.Parallel()
		dagu := harness.NewRunner(t)
		writeFakeHarnessScripts(dagu)
		dagu.WriteFile("workflows/prompts/common.md", "Common")
		dagu.WriteFile("workflows/prompts/task.md", "Review ${TARGET}")
		dagu.WriteFile("agent/keep.txt", "")
		dagu.WriteFile("workflows/review.yaml", fmt.Sprintf(`harnesses:
  fake:
    binary: sh
    prefix_args: [%q]
working_dir: %q
env:
  - TARGET: the patch
steps:
  - id: review
    action: harness.run
    with:
      provider: fake
      prompt_files: [prompts/common.md, prompts/task.md]
`, dagu.ProjectPath("scripts/fake_ok.sh"), dagu.ProjectPath("agent")))
		result := dagu.Run("start", "workflows/review.yaml")
		result.ExpectExitCode(0)
		requireLines(t, stepStdout(t, result.Stdout(), 0), "ARG:Common", "", "Review the patch", "STDIN:")
	})

	t.Run("local dependency workspace does not change prompt directory", func(t *testing.T) {
		t.Parallel()
		dagu := harness.NewRunner(t)
		writeFakeHarnessScripts(dagu)
		dagu.WriteFile("workflows/task.md", "Authored prompt")
		dagu.WriteFile("agent/task.md", "Unrelated dependency")
		dagu.WriteFile("workflows/review.yaml", fmt.Sprintf(`harnesses:
  fake:
    binary: sh
    prefix_args: [%q]
working_dir: %q
steps:
  - id: review
    action: harness.run
    with:
      provider: fake
      prompt_files: [task.md]
    dependencies: [task.md]
`, dagu.ProjectPath("scripts/fake_ok.sh"), dagu.ProjectPath("agent")))
		result := dagu.Run("start", "workflows/review.yaml")
		result.ExpectExitCode(0)
		requireLines(t, stepStdout(t, result.Stdout(), 0), "ARG:Authored prompt", "STDIN:")
	})

	for _, tc := range []struct {
		name, file, content string
	}{
		{name: "missing", file: "missing.md"},
		{name: "blank", file: "blank.md", content: " \n"},
	} {
		t.Run(tc.name+" file prevents provider startup", func(t *testing.T) {
			t.Parallel()
			dagu := harness.NewRunner(t)
			dagu.WriteExecutable("scripts/marker.sh", "#!/bin/sh\nprintf started > \"$1\"\n")
			dagu.WriteFile("first.md", "First")
			if tc.name == "blank" {
				dagu.WriteFile(tc.file, tc.content)
			}
			dagu.WriteFile("review.yaml", fmt.Sprintf(`harnesses:
  fake:
    binary: sh
    prefix_args: [%q, %q]
steps:
  - id: review
    action: harness.run
    with:
      provider: fake
      prompt_files: [first.md, %s]
`, dagu.ProjectPath("scripts/marker.sh"), dagu.ProjectPath("started.txt"), tc.file))
			result := dagu.Run("start", "review.yaml")
			result.ExpectNonZeroExitCode()
			require.Contains(t, result.Stdout()+result.Stderr(), "with.prompt_files")
			require.Contains(t, result.Stdout()+result.Stderr(), tc.file)
			dagu.ExpectNoFile("started.txt")
		})
	}
}
