// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec090_agent_tools_test

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/stretchr/testify/require"
)

// Spec 090, "The effective catalog": a catalog above max_tools fails the step.
// The error gives the number and the limit, and the model receives no request.
func TestMaxToolsFailsTheStep(t *testing.T) {
	t.Parallel()

	l := newLLM(t)
	dagu := harness.NewRunner(t)
	result := dagu.RunWithEnv(env(l), "start", "tools_max_tools.yaml")
	result.ExpectNonZeroExitCode()
	require.Contains(t, result.Stdout()+result.Stderr(), "2 tools, above max_tools 1")
	require.Empty(t, l.captured())
}

// Spec 090, "Limits": agent_tools.max_tools of the configuration limits each
// step that sets no limit, and a value on the step wins for that step.
func TestConfigMaxToolsAppliesToEachStep(t *testing.T) {
	t.Parallel()

	l := newLLM(t)
	dagu := harness.NewRunner(t)
	config := dagu.ProjectPath("config_agent_tools_one_tool.yaml")

	result := dagu.RunWithEnv(env(l), "start", "--config", config, "tools_two_dags.yaml")
	result.ExpectNonZeroExitCode()
	require.Contains(t, result.Stdout()+result.Stderr(), "2 tools, above max_tools 1")
	require.Empty(t, l.captured())

	result = dagu.RunWithEnv(env(l), "start", "--config", config, "tools_step_max_tools.yaml")
	result.ExpectExitCode(0)
	requests := l.captured()
	require.Len(t, requests, 1)
	require.Equal(t, []string{"lookup", "refund"}, requests[0].toolNames())
}

// Spec 090, "Limits": tool_result_max_bytes bounds the result that goes back
// to the model. The cut keeps the head of the result and stays valid UTF-8:
// it never splits a character.
func TestToolResultIsCutAtTheLimit(t *testing.T) {
	t.Parallel()

	l := newLLM(t, toolCall("lookup", `{"CUSTOMER_ID":"c-1"}`))
	dagu := harness.NewRunner(t)
	result := dagu.RunWithEnv(env(l), "start", "tools_result_limit.yaml")
	result.ExpectExitCode(0)

	requests := l.captured()
	require.Len(t, requests, 2)
	role, content := requests[1].lastMessage(t)
	require.Equal(t, "tool", role)
	require.LessOrEqual(t, len(content), 60)
	require.True(t, strings.HasPrefix(content, `{"INFO":"customer=c-1 `), content)
	require.True(t, utf8.ValidString(content), content)
	// A split character would reach the model as U+FFFD.
	require.NotContains(t, content, "�")
}

// Spec 090, "Errors": dagu validate rejects a max_tools below 1 and a
// negative tool_result_max_bytes on a step.
func TestValidateRejectsLimitsOutOfRange(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		fixture string
		field   string
	}{
		{"invalid_max_tools_zero.yaml", "llm.max_tools"},
		{"invalid_tool_result_max_bytes_negative.yaml", "llm.tool_result_max_bytes"},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			t.Parallel()

			dagu := harness.NewRunner(t)
			result := dagu.Run("validate", tc.fixture)
			result.ExpectNonZeroExitCode()
			require.Contains(t, result.Stdout()+result.Stderr(), tc.field)
		})
	}
}

// Spec 090, "Limits": the block agent_tools of the Dagu configuration is
// closed and strict. An unknown key, a duplicate key, a value of the wrong
// type and a value out of range stop Dagu at start. The error names the key
// and the expected type, and shows a string value by its kind only.
func TestAgentToolsConfigIsClosedAndStrict(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		fixture string
		message []string
		// hidden is a value of the fixture that the error must not show.
		hidden string
	}{
		{"config_agent_tools_unknown_key.yaml", []string{`"agent_tools.max_tool"`, "valid keys are max_tools, tool_result_max_bytes"}, ""},
		{"config_agent_tools_wrong_type.yaml", []string{`"agent_tools.max_tools"`, "an integer of at least 1", "got a string"}, "spec090-config-value"},
		{"config_agent_tools_out_of_range.yaml", []string{`"agent_tools.max_tools"`, "an integer of at least 1", "got 0"}, ""},
		{"config_agent_tools_negative_bytes.yaml", []string{`"agent_tools.tool_result_max_bytes"`, "an integer of at least 0", "got -1"}, ""},
		{"config_agent_tools_duplicate_key.yaml", []string{`"max_tools"`}, ""},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			t.Parallel()

			dagu := harness.NewRunner(t)
			result := dagu.Run("config", "--config", dagu.ProjectPath(tc.fixture))
			result.ExpectNonZeroExitCode()
			result.ExpectStderrContains(tc.message...)
			if tc.hidden != "" {
				require.NotContains(t, result.Stdout()+result.Stderr(), tc.hidden)
			}
		})
	}
}

// Spec 090, "Limits": the block agent_tools is file only. The variable
// DAGU_AGENT_TOOLS stops Dagu at start, and the error never shows its value.
// The variables of the keys of the block set nothing.
func TestAgentToolsConfigIsFileOnly(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	result := dagu.RunWithEnv([]string{"DAGU_AGENT_TOOLS=a-secret-value"}, "config")
	result.ExpectNonZeroExitCode()
	result.ExpectStderrContains("the environment variable DAGU_AGENT_TOOLS is not read")
	require.NotContains(t, result.Stdout()+result.Stderr(), "a-secret-value")

	result = dagu.RunWithEnv([]string{"DAGU_AGENT_TOOLS_MAX_TOOLS=3", "DAGU_AGENT_TOOLS_TOOL_RESULT_MAX_BYTES=3"},
		"config", "--values", "--config", dagu.ProjectPath("config_agent_tools_ok.yaml"))
	result.ExpectExitCode(0)
	out := strings.Join(strings.Fields(result.Stdout()), " ")
	require.Contains(t, out, "agent_tools.max_tools 8 file")
	require.Contains(t, out, "agent_tools.tool_result_max_bytes 0 file")
}

// Spec 090, "Limits": dagu config --values prints the value that applies for
// each key of the block, with its source: the file or the default.
func TestConfigValuesPrintTheAgentToolsLimits(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	result := dagu.Run("config", "--values", "--config", dagu.ProjectPath("config_agent_tools_ok.yaml"))
	result.ExpectExitCode(0)
	out := strings.Join(strings.Fields(result.Stdout()), " ")
	require.Contains(t, out, "agent_tools.max_tools 8 file")
	require.Contains(t, out, "agent_tools.tool_result_max_bytes 0 file")

	result = dagu.Run("config", "--values", "--config", dagu.ProjectPath("config_agent_tools_default.yaml"))
	result.ExpectExitCode(0)
	out = strings.Join(strings.Fields(result.Stdout()), " ")
	require.Contains(t, out, "agent_tools.max_tools 64 default")
	require.Contains(t, out, "agent_tools.tool_result_max_bytes 524288 default")
}
