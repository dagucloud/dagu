// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// Lines that pi 1.10.0 wrote with --mode json for a stub model.
const (
	piUserLine     = `{"type":"message_end","message":{"role":"user","content":[{"type":"text","text":"go"}],"timestamp":1797255843600}}`
	piToolUseLine  = `{"type":"message_end","message":{"role":"assistant","content":[{"type":"toolCall","id":"call_d8bfd8_0","name":"mcp__dagu__echo","arguments":{"text":"hi"}}],"api":"openai-completions","provider":"dagu","model":"probe-model","usage":{"input":111,"output":7,"cacheRead":0,"cacheWrite":0,"reasoning":0,"totalTokens":118,"cost":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0,"total":0,"totalFromProvider":false}},"stopReason":"toolUse","timestamp":1797255843631,"responseId":"chatcmpl-f01a8199","rawStopReason":"tool_calls","durationMs":8,"thinkingLevel":"off"}}`
	piToolLine     = `{"type":"tool_execution_start","toolCallId":"call_d8bfd8_0","toolName":"mcp__dagu__echo","args":{"text":"hi"}}`
	piAnswerLine   = `{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"done"}],"api":"openai-completions","provider":"dagu","model":"probe-model","usage":{"input":111,"output":7,"cacheRead":0,"cacheWrite":0,"reasoning":0,"totalTokens":118,"cost":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0,"total":0,"totalFromProvider":false}},"stopReason":"stop","timestamp":1797255843645,"responseId":"chatcmpl-832040fe","rawStopReason":"stop","durationMs":2,"thinkingLevel":"off"}}`
	piRejectedLine = `{"type":"message_end","message":{"role":"assistant","content":[],"api":"openai-completions","provider":"dagu","model":"probe-model","usage":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0,"totalTokens":0,"cost":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0,"total":0}},"stopReason":"error","timestamp":1797255733685,"errorMessage":"401: {\"message\":\"Invalid API key\",\"type\":\"invalid_request_error\",\"code\":\"invalid_api_key\"}","durationMs":13,"thinkingLevel":"off"}}`
	// piCachedLine is a line of anthropic-messages with the counts of a
	// request that read and wrote the prompt cache.
	piCachedLine = `{"type":"message_end","message":{"role":"assistant","content":[{"type":"thinking","thinking":"hm"},{"type":"text","text":"Hello"},{"type":"text","text":"again"}],"api":"anthropic-messages","provider":"dagu","model":"probe-model","usage":{"input":333,"output":11,"cacheRead":100,"cacheWrite":20,"reasoning":5,"totalTokens":464,"cost":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0,"total":0,"totalFromProvider":false},"cacheWrite1h":0},"stopReason":"stop","timestamp":1797255696095,"responseId":"msg_e47e4c77","rawStopReason":"end_turn","durationMs":15,"thinkingLevel":"off"}}`
)

// The stream of pi gives the text of the last assistant message, which
// must end with the stop reason stop, the tools of the calls that start,
// and the usage of each model request. pi exits with 0 when its model
// request fails.
func TestPiStream(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		lines    []string
		exitCode int
		text     string
		calls    []string
		reason   string
		usage    *ir.ModelUsage
	}{
		"answer after a tool call": {
			lines: []string{piUserLine, piToolUseLine, piToolLine, piAnswerLine},
			text:  "done", calls: []string{"mcp__dagu__echo"},
			usage: &ir.ModelUsage{Calls: 2, InputTokens: 222, OutputTokens: 14},
		},
		"cached prompt": {
			lines: []string{piCachedLine},
			text:  "Hello\nagain",
			usage: &ir.ModelUsage{Calls: 1, InputTokens: 453, CachedInputTokens: 100, CacheWriteTokens: 20, OutputTokens: 11, ReasoningTokens: 5},
		},
		"rejected request": {
			lines:  []string{piUserLine, piRejectedLine},
			reason: "turn_failed", usage: &ir.ModelUsage{Calls: 1},
		},
		// A last line that does not decode may be the answer, so no earlier
		// message stands in for it.
		"lost answer": {
			lines:  []string{piToolUseLine, piAnswerLine, piAnswerLine[:60]},
			text:   "done",
			reason: "no_result", usage: &ir.ModelUsage{Calls: 2, InputTokens: 222, OutputTokens: 14},
		},
		"failed start": {
			lines: []string{"Error: unknown option"}, exitCode: 1, reason: "exit",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			transcript, err := parsePiStream(strings.NewReader(strings.Join(tc.lines, "\n")+"\n"), tc.exitCode)
			require.NoError(t, err)
			assert.Equal(t, tc.text, transcript.Text)
			assert.Equal(t, tc.calls, transcript.Calls)
			assert.Equal(t, tc.reason, transcript.Outcome.Reason)
			assert.Equal(t, tc.usage, transcript.Usage)
			if tc.reason == "" {
				assert.Equal(t, ir.AgentKindOK, transcript.Outcome.Kind)
			}
		})
	}
}

// A call of a tool of the bridge or the MCP gateway takes the name of the
// call that the server admitted, also when pi changed the name or added a
// hash to it, as it does for the second of a-b and a_b. A built-in tool
// takes its name in tools.builtin, a call that reached no server keeps the
// name that pi gave it, and an admitted call that the stream misses comes
// last.
func TestPiToolCalls(t *testing.T) {
	t.Parallel()
	stream := Transcript{Calls: []string{
		"mcp__dagu__a_b", "read", "find", "mcp__dagu__a_b_7c09b4eb", "mcp__dagu_gateway__issues_list", "mcp__dagu__gone", "bash",
	}}
	admitted := []Call{
		{Server: BridgeServer, Tool: "a_b"}, {Server: BridgeServer, Tool: "a-b"},
		{Server: GatewayServer, Tool: "issues.list"}, {Server: BridgeServer, Tool: "late"},
	}
	assert.Equal(t, []string{"a_b", "read", "search", "a-b", "issues.list", "mcp__dagu__gone", "bash", "late"},
		piToolCalls(stream, admitted))
}
