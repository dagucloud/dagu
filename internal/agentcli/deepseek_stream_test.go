// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// Lines that dsh 0.3.0-rc.2 wrote with --json.
const (
	deepseekSession   = `{"type":"session","sessionId":"session-280c","cwd":"/work"}`
	deepseekTurnStart = `{"type":"status","phase":"turn_start","turn":1}`
	deepseekStepStart = `{"type":"status","phase":"step_start","turn":1,"step":1}`
	deepseekStepEnd   = `{"type":"status","phase":"step_end","turn":1,"step":1,"usage":{"inputTokens":111,"outputTokens":7,"totalTokens":118}}`
	deepseekCompleted = `{"type":"final","sessionId":"session-280c","reason":{"kind":"completed"},"text":"final answer"}`
)

// deepseekFailed returns the end of a turn that failed with code and
// status, as the stream reports it.
func deepseekFailed(code string, status int) []string {
	reason := `{"kind":"error","error":{"message":"stub error","code":"` + code + `","status":` + strconv.Itoa(status) + `}}`
	return []string{
		deepseekSession, deepseekTurnStart, deepseekStepStart,
		`{"type":"status","phase":"step_end","turn":1,"step":1,"usage":{"inputTokens":0,"outputTokens":0,"totalTokens":0}}`,
		`{"type":"status","phase":"turn_end","turn":1,"reason":` + reason + `}`,
		`{"type":"final","sessionId":"session-280c","reason":` + reason + `,"text":""}`,
	}
}

// The answer is the text of the event final, and tool_calls names each
// call that the model made in order: a tool of the bridge without its
// prefix, glob and grep as search, and a tool that the CLI refused as the
// CLI named it.
func TestParseDeepseekStreamAnswer(t *testing.T) {
	t.Parallel()
	stream := strings.Join([]string{
		deepseekSession, deepseekTurnStart, deepseekStepStart,
		`{"type":"tool_call","callId":"call_9b5cd8_0","tool":"mcp__dagu__echo","input":{"text":"hi"}}`,
		`{"type":"tool_result","callId":"call_9b5cd8_0","status":"completed","result":"echo: hi"}`,
		`{"type":"tool_call","callId":"call_14a294_1","tool":"read","input":{"file_path":"seed.txt"}}`,
		`{"type":"tool_call","callId":"call_14a294_2","tool":"grep","input":{"pattern":"seed"}}`,
		`{"type":"tool_call","callId":"call_14a294_3","tool":"mcp__dagu_gateway__docs__search","input":{}}`,
		deepseekStepEnd,
		`{"type":"status","phase":"step_start","turn":1,"step":2}`,
		`{"type":"tool_call","callId":"call_3515a4_0","tool":"bash","input":{"command":"touch PWNED","description":"x"}}`,
		`{"type":"tool_result","callId":"call_3515a4_0","status":"error","result":"Error: unknown tool \"bash\"","error":{"name":"ToolNotFoundError","code":"UNKNOWN_TOOL"}}`,
		`{"type":"status","phase":"step_end","turn":1,"step":2,"usage":{"inputTokens":80,"outputTokens":9,"cacheReadTokens":20,"cacheWriteTokens":5,"reasoningTokens":3}}`,
		`{"type":"text","text":"final answer"}`,
		`{"type":"status","phase":"turn_end","turn":1,"reason":{"kind":"completed"}}`,
		deepseekCompleted,
	}, "\n")
	transcript, err := parseDeepseekStream(strings.NewReader(stream), 0)
	require.NoError(t, err)
	assert.Equal(t, Outcome{Kind: ir.AgentKindOK}, transcript.Outcome)
	assert.Equal(t, "final answer", transcript.Text)
	assert.Equal(t, []string{"echo", "read", "search", "docs__search", "bash"}, deepseekToolCalls(transcript, nil))
	assert.Equal(t, &ir.ModelUsage{
		Calls: 2, InputTokens: 216, CachedInputTokens: 20, CacheWriteTokens: 5, OutputTokens: 16, ReasoningTokens: 3,
	}, transcript.Usage)
}

// A failed turn has the kind of its failure code, and any other end of the
// attempt without a completed turn is an error that is never a success.
func TestParseDeepseekStreamOutcome(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		lines    []string
		exitCode int
		want     Outcome
	}{
		"auth": {deepseekFailed("AUTH", 401), 1, Outcome{Kind: ir.AgentKindAuthRequired, Reason: "auth_required",
			Detail: "the CLI ended with auth_required"}},
		"rate limit": {deepseekFailed("RATE_LIMIT", 429), 1, Outcome{Kind: ir.AgentKindRateLimited, Reason: "rate_limited",
			Detail: "the CLI ended with rate_limited"}},
		"other failure": {deepseekFailed("SERVER", 500), 1, Outcome{Kind: ir.AgentKindError, Reason: "turn_failed",
			Detail: "the turn of the CLI ended error with the code SERVER"}},
		// A stop by SIGTERM exits 0 with an event error and no event final.
		"stopped": {[]string{
			deepseekSession, deepseekTurnStart, deepseekStepStart,
			`{"type":"tool_call","callId":"call_c6ffd2_0","tool":"mcp__dagu__echo","input":{"text":"sleep:30"}}`,
			`{"type":"error","message":"session \"session-a759\": flush on a closed handle"}`,
		}, 0, Outcome{Kind: ir.AgentKindError, Reason: "no_result", Detail: "the CLI wrote no final event"}},
		"usage error": {[]string{`{"type":"error","message":"unknown option '--patch'"}`}, 1,
			Outcome{Kind: ir.AgentKindError, Reason: "exit", Detail: "the CLI exited with the code 1 and wrote no final event"}},
		"final not readable": {[]string{deepseekSession, `{"type":"final","reason":{"kind":"completed"},"text":7}`}, 0,
			Outcome{Kind: ir.AgentKindError, Reason: "no_result", Detail: "the CLI wrote no final event"}},
		"completed with an error code": {[]string{deepseekSession, deepseekCompleted}, 1,
			Outcome{Kind: ir.AgentKindError, Reason: "exit", Detail: "the CLI completed its turn and exited with the code 1"}},
	} {
		transcript, err := parseDeepseekStream(strings.NewReader(strings.Join(tc.lines, "\n")), tc.exitCode)
		require.NoError(t, err, name)
		assert.Equal(t, tc.want, transcript.Outcome, name)
	}
}

// dsh renames a tool of an MCP server whose name has a character other
// than an ASCII letter, a digit, "_" or "-", so a call of it takes the name
// of the call that the server admitted. A call that the server admitted and
// the stream lost comes last. The names are those that dsh 0.3.0-rc.2 gave.
func TestDeepseekToolCalls(t *testing.T) {
	t.Parallel()
	transcript := Transcript{Calls: []string{"mcp__dagu__dot_name-x_f22a26d7d74c", "read", "mcp__dagu______08744a8f5a2c"}}
	calls := []Call{
		{Server: BridgeServer, Tool: "dot.name-x"},
		{Server: BridgeServer, Tool: "é😀"},
		{Server: GatewayServer, Tool: "docs__search"},
	}
	assert.Equal(t, []string{"dot.name-x", "read", "é😀", "docs__search"}, deepseekToolCalls(transcript, calls))
}
