// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Lines that cline 3.0.76 wrote, without the fields that Dagu does not read.
const (
	clineReadCall      = `{"type":"agent_event","event":{"type":"content_start","contentType":"tool","toolName":"read_files","toolCallId":"toolu_5b85d5_0","input":{"files":[{"path":"note.txt"}]}}}`
	clineRejectedShell = `{"type":"agent_event","event":{"type":"content_start","contentType":"tool","toolName":"run_commands","toolCallId":"toolu_47006d_0","input":{"commands":["touch x"]}}}`
	clineToolError     = `{"type":"agent_event","event":{"type":"error","error":{"name":"Error","message":"1 tool call(s) failed: [run_commands]"},"recoverable":true,"iteration":2}}`
	clineEditorCall    = `{"type":"agent_event","event":{"type":"content_start","contentType":"tool","toolName":"editor","toolCallId":"toolu_05bd88_0","input":{"new_text":"x","path":"created.txt"}}}`
	clineBridgeCall    = `{"type":"agent_event","event":{"type":"content_start","contentType":"tool","toolName":"dagu__echo","toolCallId":"toolu_9686da_0","input":{"text":"one"}}}`
	clineBridgeEnd     = `{"type":"agent_event","event":{"type":"content_end","contentType":"tool","toolName":"dagu__echo","toolCallId":"toolu_9686da_0","output":{"content":[{"type":"text","text":"echo: one"}],"isError":false},"durationMs":2}}`
	clineGatewayCall   = `{"type":"agent_event","event":{"type":"content_start","contentType":"tool","toolName":"dagu_gateway__docs__search","toolCallId":"toolu_1c2d3e_0","input":{}}}`
	clineUsage         = `{"type":"agent_event","event":{"type":"usage","inputTokens":333,"outputTokens":11,"totalInputTokens":333,"totalOutputTokens":11,"totalCost":0}}`
	clineTextEnd       = `{"type":"agent_event","event":{"type":"content_end","contentType":"text","text":"done"}}`
	clineDone          = `{"type":"run_result","finishReason":"completed","iterations":2,"usage":{"inputTokens":666,"outputTokens":22,"cacheReadTokens":0,"cacheWriteTokens":0,"totalCost":0},"durationMs":49,"text":"done","model":{"id":"stub-model","provider":"anthropic"}}`
	clineAuthError     = `{"type":"agent_event","event":{"type":"error","error":{"name":"Error","message":"invalid x-api-key"},"errorClass":"auth","recoverable":false,"iteration":1}}`
	clineAuthResult    = `{"type":"run_result","finishReason":"error","iterations":1,"usage":{"inputTokens":0,"outputTokens":0,"totalCost":0},"durationMs":29,"text":"invalid x-api-key","model":{"id":"stub-model","provider":"anthropic"}}`
	clineModelError    = `{"type":"agent_event","event":{"type":"error","error":{"name":"Error","message":"max_tool_iterations: the attempt reached its limit of 1 model turns"},"errorClass":"unknown","recoverable":false,"iteration":2}}`
	clineErrorResult   = `{"type":"run_result","finishReason":"error","iterations":2,"usage":{"inputTokens":333,"outputTokens":11,"totalCost":0},"durationMs":41,"text":"max_tool_iterations: the attempt reached its limit of 1 model turns","model":{"id":"stub-model","provider":"anthropic"}}`
	clineAbortedResult = `{"type":"run_result","finishReason":"aborted","iterations":1,"usage":{"inputTokens":111,"outputTokens":7,"totalCost":0},"durationMs":1958,"text":"","model":{"id":"stub-model","provider":"openai-compatible"}}`
)

// The stream of cline gives the text of a completed run_result, each tool
// call once with the name of Spec 091, the usage of each model request, and
// the kind and the reason of a run that did not complete, whatever the exit
// code.
func TestClineStream(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		stream   []string
		exitCode int
		text     string
		kind     ir.AgentFailureKind
		reason   string
		calls    []string
		usage    *ir.ModelUsage
	}{
		// A rejected call of a tool that the settings turned off is a call
		// that failed, and its error is no failure of the run.
		"built-in tools": {
			stream: []string{clineUsage, clineReadCall, clineUsage, clineRejectedShell, clineToolError, clineEditorCall, clineEditorCall, clineTextEnd, clineDone},
			text:   "done", kind: ir.AgentKindOK,
			calls: []string{"read", "run_commands", "edit"},
			usage: &ir.ModelUsage{Calls: 2, InputTokens: 666, OutputTokens: 22},
		},
		"MCP tools": {
			stream: []string{"not json", clineUsage, clineBridgeCall, clineBridgeEnd, clineGatewayCall, clineUsage, clineDone},
			text:   "done", kind: ir.AgentKindOK,
			calls: []string{"echo", "docs__search"},
			usage: &ir.ModelUsage{Calls: 2, InputTokens: 666, OutputTokens: 22},
		},
		// The input tokens of a request count the cache tokens, and its
		// output tokens do not count the reasoning tokens.
		"cache and reasoning": {
			stream: []string{
				`{"type":"agent_event","event":{"type":"usage","inputTokens":900,"outputTokens":40,"cacheReadTokens":600,"cacheWriteTokens":200,"reasoningTokenCount":25,"totalInputTokens":900,"totalOutputTokens":40}}`,
				clineDone,
			},
			text: "done", kind: ir.AgentKindOK,
			usage: &ir.ModelUsage{Calls: 1, InputTokens: 900, CachedInputTokens: 600, CacheWriteTokens: 200, OutputTokens: 65, ReasoningTokens: 25},
		},
		"auth error": {
			stream:   []string{clineAuthError, clineAuthResult},
			exitCode: 1, kind: ir.AgentKindAuthRequired, reason: "auth_required",
		},
		"model error": {
			stream:   []string{clineUsage, clineBridgeCall, clineBridgeEnd, clineModelError, clineErrorResult},
			exitCode: 1, kind: ir.AgentKindError, reason: "turn_failed",
			calls: []string{"echo"},
			usage: &ir.ModelUsage{Calls: 1, InputTokens: 333, OutputTokens: 11},
		},
		"aborted with exit code 0": {
			stream: []string{clineUsage, clineAbortedResult},
			kind:   ir.AgentKindError, reason: "aborted",
			usage: &ir.ModelUsage{Calls: 1, InputTokens: 333, OutputTokens: 11},
		},
		"completed with exit code 1": {
			stream:   []string{clineDone},
			exitCode: 1, kind: ir.AgentKindError, reason: "exit",
		},
		"no run_result": {
			stream: []string{clineUsage, clineTextEnd},
			kind:   ir.AgentKindError, reason: "no_result",
			usage: &ir.ModelUsage{Calls: 1, InputTokens: 333, OutputTokens: 11},
		},
		"failed start": {
			exitCode: 1, kind: ir.AgentKindError, reason: "exit",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			transcript, err := parseClineStream(strings.NewReader(strings.Join(tc.stream, "\n")), tc.exitCode)
			require.NoError(t, err)
			assert.Equal(t, tc.text, transcript.Text)
			assert.Equal(t, tc.kind, transcript.Outcome.Kind)
			assert.Equal(t, tc.reason, transcript.Outcome.Reason)
			assert.Equal(t, tc.calls, registry["cline"].Agent.ToolCalls(transcript, nil))
			assert.Equal(t, tc.usage, transcript.Usage)
		})
	}
}
