// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec075_repeat_policy_test

import (
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v3/conformance/harness"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// on_limit: fail turns an exhausted until loop into a failed step, while a
// met condition still ends the loop successfully. An unevaluable condition at
// the limit is an evaluation error, not a loop answer, so it fails too.
func TestRuntimeRepeatOnLimitFailUnix(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("fixtures use POSIX shell snippets")
	}

	cases := []struct {
		file     string
		exitCode int
		ticks    string
	}{
		{"until_not_met_on_limit_fail.yaml", 1, "tick\ntick\n"},
		{"until_met_on_limit_fail_succeeds.yaml", 0, "tick\n"},
		{"until_eval_error_at_limit.yaml", 1, "tick\n"},
	}
	for _, tc := range cases {
		t.Run(tc.file, func(t *testing.T) {
			t.Parallel()

			dagu := harness.NewRunner(t)
			result := dagu.Run("start", tc.file)
			result.ExpectExitCode(tc.exitCode)
			dagu.ExpectFileContent("ticks.txt", tc.ticks)
		})
	}
}

// An unevaluable repeat condition stops repetition and follows continue_on.
func TestRuntimeRepeatConditionEvaluationErrorUnix(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("fixtures use POSIX shell snippets")
	}

	cases := []struct {
		file     string
		exitCode int
		ticks    string
	}{
		{"until_eval_error_fails.yaml", 1, "tick\n"},
		{"while_eval_error_fails.yaml", 1, "tick\n"},
		{"until_eval_error_mark_success.yaml", 0, "tick\ndependent\n"},
		{"while_eval_error_mark_success.yaml", 0, "tick\ndependent\n"},
	}
	for _, tc := range cases {
		t.Run(tc.file, func(t *testing.T) {
			t.Parallel()

			dagu := harness.NewRunner(t)
			result := dagu.Run("start", tc.file)
			result.ExpectExitCode(tc.exitCode)
			dagu.ExpectFileContent("ticks.txt", tc.ticks)
		})
	}
}

func TestRuntimeRepeatDecisionUnix(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("fixtures use POSIX shell snippets")
	}

	cases := []struct {
		name  string
		file  string
		ticks string
	}{
		{
			name:  "until not-met repeats until the limit",
			file:  "until_not_met_respects_limit.yaml",
			ticks: "tick\ntick\ntick\n",
		},
		{
			name:  "until met stops after the first attempt",
			file:  "until_met_stops.yaml",
			ticks: "tick\n",
		},
		{
			name:  "while not-met stops after the first attempt",
			file:  "while_not_met_stops.yaml",
			ticks: "tick\n",
		},
		{
			name:  "until without a condition repeats until the attempt succeeds",
			file:  "until_unconditional_succeeds.yaml",
			ticks: "tick\ntick\n",
		},
		{
			name:  "while without a condition repeats while the attempt succeeds",
			file:  "while_unconditional_succeeds.yaml",
			ticks: "tick\ntick\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dagu := harness.NewRunner(t)
			result := dagu.Run("start", tc.file)
			result.ExpectExitCode(0)
			dagu.ExpectFileContent("ticks.txt", tc.ticks)
		})
	}
}

// A harness step that repeats until a check passes is told, from its second
// execution on, its attempt and the file holding the failed check's output.
// The fake agent appends that file's content after each prompt it records.
func TestRuntimeRepeatFailedCheckOutputUnix(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("fixtures use POSIX shell snippets")
	}

	dagu := harness.NewRunner(t)
	result := dagu.Run("start", "until_check_output_harness.yaml")
	result.ExpectExitCode(0)

	data, err := os.ReadFile(dagu.ProjectPath("prompts.txt"))
	require.NoError(t, err)
	prompts := strings.Split(strings.TrimSuffix(string(data), "---\n"), "---\n")
	require.Len(t, prompts, 2)
	assert.Equal(t, "Make the check pass.\n", prompts[0])
	assert.Contains(t, prompts[1], "Attempt: 2 of 3\n")
	assert.True(t, strings.HasSuffix(prompts[1], "\ncheck-said-no\n"), prompts[1])
}

// An agent.run step gets the output of the failed check itself, since its
// agent can have no tool that reads the file.
func TestRuntimeRepeatFailedCheckOutputOfAgentUnix(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("fixtures use POSIX shell snippets")
	}

	dagu := harness.NewRunner(t)
	result := dagu.Run("start", "until_check_output_agent.yaml")
	result.ExpectExitCode(0)

	data, err := os.ReadFile(dagu.ProjectPath("prompts.txt"))
	require.NoError(t, err)
	prompts := strings.Split(strings.TrimSuffix(string(data), "---\n"), "---\n")
	require.Len(t, prompts, 2)
	assert.Equal(t, "Make the check pass.\n", prompts[0])
	assert.Contains(t, prompts[1], "Attempt: 2 of 3\n")
	assert.Contains(t, prompts[1], "Last output:\n```\ncheck-said-no\n```\n")
}

// Interval and limit alone never repeat a step, which only a warning tells.
// repeat: false says so itself.
func TestValidateWarnsAboutPolicyThatNeverRepeats(t *testing.T) {
	t.Parallel()

	result := harness.NewRunner(t).Run("validate", "no_repeat_decision.yaml")
	result.ExpectExitCode(0)
	result.ExpectStderrContains(`step "steps.poll": repeat_policy has no repeat, condition, or exit_code`)
	result.ExpectStderrNotContains("steps.off")
}
