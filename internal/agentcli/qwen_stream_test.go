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

// Lines of streams that qwen 0.30.0 wrote, cut to the fields that Dagu
// reads and a few others.
const (
	qwenInitLine = `{"type":"system","subtype":"init","model":"test-model","permission_mode":"default",` +
		`"mcp_servers":[{"name":"dagu","status":"connected"}],` +
		`"tools":["read_file","run_shell_command","mcp__dagu__echo"]}`
	qwenBridgeCall = `{"type":"assistant","parent_tool_use_id":null,"message":{"type":"message","role":"assistant",` +
		`"content":[{"type":"tool_use","id":"call_1","name":"mcp__dagu__echo","input":{"text":"bridge"}}],"stop_reason":"tool_use",` +
		`"usage":{"input_tokens":100,"output_tokens":7,"cache_read_input_tokens":40,"total_tokens":107}}}`
	qwenToolResult = `{"type":"user","parent_tool_use_id":null,"message":{"role":"user",` +
		`"content":[{"type":"tool_result","tool_use_id":"call_1","is_error":false,"content":"ECHO:bridge"}]}}`
	qwenBuiltinCalls = `{"type":"assistant","parent_tool_use_id":null,"message":{"type":"message","role":"assistant",` +
		`"content":[{"type":"text","text":"Reading."},{"type":"tool_use","id":"call_2","name":"read_file","input":{}},` +
		`{"type":"tool_use","id":"call_3","name":"run_shell_command","input":{}},{"type":"tool_use","id":"call_4","name":"mcp__dagu_gateway__docs__search","input":{}}],` +
		`"stop_reason":"tool_use","usage":{"input_tokens":120,"output_tokens":9,"cache_read_input_tokens":0,"total_tokens":129}}}`
	qwenFinalText = `{"type":"assistant","parent_tool_use_id":null,"message":{"type":"message","role":"assistant",` +
		`"content":[{"type":"text","text":"STUB-FINAL-TEXT"}],"stop_reason":null,` +
		`"usage":{"input_tokens":130,"output_tokens":5,"cache_read_input_tokens":0,"total_tokens":135}}}`
	qwenSuccess = `{"type":"result","subtype":"success","is_error":false,"terminal_reason":"completed","num_turns":3,` +
		`"result":"STUB-FINAL-TEXT","usage":{"input_tokens":350,"output_tokens":21,"cache_read_input_tokens":40,"total_tokens":371},"permission_denials":[]}`
	qwenAPIError = `{"type":"assistant","parent_tool_use_id":null,"message":{"type":"message","role":"assistant",` +
		`"content":[{"type":"text","text":"[API Error: 401 stub error 401]"}],"stop_reason":null,"usage":{"input_tokens":0,"output_tokens":0}}}`
	qwenAPIErrorResult = `{"type":"result","subtype":"error_during_execution","is_error":true,"terminal_reason":"api_error","num_turns":1,` +
		`"usage":{"input_tokens":0,"output_tokens":0,"cache_read_input_tokens":0},"permission_denials":[],"error":{"message":"[API Error: 401 stub error 401]"}}`
	qwenTypedCall = `{"type":"assistant","parent_tool_use_id":null,"message":{"type":"message","role":"assistant",` +
		`"content":[{"type":"tool_use","id":"call_5","name":"structured_output","input":{"answer":"forty-two","n":42}}],"stop_reason":"tool_use",` +
		`"usage":{"input_tokens":100,"output_tokens":7,"cache_read_input_tokens":0,"total_tokens":107}}}`
	qwenTypedResult = `{"type":"result","subtype":"success","is_error":false,"terminal_reason":"completed","num_turns":1,` +
		`"result":"{\"answer\":\"forty-two\",\"n\":42}","permission_denials":[],"structured_result":{"answer":"forty-two","n":42}}`
	qwenNoTypedResultLine = `{"type":"result","subtype":"error_during_execution","is_error":true,"terminal_reason":"structured_output_missing",` +
		`"num_turns":2,"permission_denials":[],"error":{"message":"Model produced plain text instead of calling the structured_output tool"}}`
)

// The stream of qwen gives the field result of the event result as the
// text, each tool_use block but the typed result as a call, and the usage
// of each answer of the model. The notice of a failed model request is
// never the text, and a run at the turn limit writes no result.
func TestQwenStream(t *testing.T) {
	t.Parallel()
	answerUsage := &ir.ModelUsage{Calls: 1, InputTokens: 100, OutputTokens: 7}
	for name, tc := range map[string]struct {
		lines      []string
		exitCode   int
		text       string
		structured string
		calls      []string
		usage      *ir.ModelUsage
		reason     string
	}{
		"result": {
			lines: []string{"Warning: not JSON", qwenInitLine, qwenBridgeCall, qwenToolResult, qwenBuiltinCalls, qwenFinalText, qwenSuccess},
			text:  "STUB-FINAL-TEXT", calls: []string{"echo", "read", "shell", "docs__search"},
			usage: &ir.ModelUsage{Calls: 3, InputTokens: 350, CachedInputTokens: 40, OutputTokens: 21},
		},
		"api error": {
			lines: []string{qwenInitLine, qwenAPIError, qwenAPIErrorResult}, exitCode: 1, reason: "api_error",
		},
		"turn limit": {
			lines: []string{qwenInitLine, qwenBridgeCall, qwenToolResult}, exitCode: 53,
			calls: []string{"echo"}, reason: "max_tool_iterations",
			usage: &ir.ModelUsage{Calls: 1, InputTokens: 100, CachedInputTokens: 40, OutputTokens: 7},
		},
		"typed": {
			lines: []string{qwenInitLine, qwenTypedCall, qwenTypedResult},
			text:  `{"answer":"forty-two","n":42}`, structured: `{"answer":"forty-two","n":42}`, usage: answerUsage,
		},
		"no typed result": {
			lines: []string{qwenInitLine, qwenTypedCall, qwenNoTypedResultLine}, exitCode: 1, reason: "no_result", usage: answerUsage,
		},
		"crash": {
			lines: []string{"Error: cannot start"}, exitCode: 1, reason: "exit",
		},
		// A line that does not decode may have held a tool call, so the
		// list of calls is not known to be whole.
		"unread line": {
			lines: []string{qwenInitLine, `{"type":"assistant","message":{"content":[{"type":"tool_use","name":"run_`, qwenFinalText, qwenSuccess},
			text:  "STUB-FINAL-TEXT", reason: "no_result",
			usage: &ir.ModelUsage{Calls: 1, InputTokens: 130, OutputTokens: 5},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			transcript, err := parseQwenStream(strings.NewReader(strings.Join(tc.lines, "\n")+"\n"), tc.exitCode)
			require.NoError(t, err)
			assert.Equal(t, tc.text, transcript.Text)
			if tc.structured == "" {
				assert.Empty(t, transcript.Structured)
			} else {
				assert.JSONEq(t, tc.structured, string(transcript.Structured))
			}
			assert.Equal(t, tc.calls, transcript.Calls)
			assert.Equal(t, tc.usage, transcript.Usage)
			if tc.reason == "" {
				assert.Equal(t, ir.AgentKindOK, transcript.Outcome.Kind)
				return
			}
			assert.Equal(t, ir.AgentKindError, transcript.Outcome.Kind)
			assert.Equal(t, tc.reason, transcript.Outcome.Reason)
		})
	}
}
