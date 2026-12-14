// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func readStream(text string) *claudeStream {
	stream := &claudeStream{}
	_, _ = stream.Write([]byte(text))
	stream.Flush()
	return stream
}

// The stream of the example of Spec 091 gives a successful attempt, and the
// tool calls in order, with their names normalized. StructuredOutput is not
// a call of the agent.
func TestClaudeStream(t *testing.T) {
	t.Parallel()
	stream := readStream(`{"type":"system","subtype":"init","model":"sonnet","mcp_servers":[]}
not json at all
{"type":"assistant","message":{"content":[{"type":"text","text":"x"},{"type":"tool_use","name":"Grep","id":"t1","input":{}}]}}
{"type":"assistant","message":{"content":[{"type":"tool_use","name":"mcp__dagu_gateway__docs__search"},{"type":"tool_use","name":"StructuredOutput"},{"type":"tool_use","name":"WebFetch"}]}}
{"type":"result","subtype":"success","is_error":false,"num_turns":2,"result":"done"}`)
	assert.Equal(t, []string{"search", "docs__search", "WebFetch"}, stream.toolCalls)
	require.NotNil(t, stream.result)
	assert.Equal(t, "done", *stream.result.Result)
	assert.Equal(t, ir.AgentKindOK, classifyClaude(0, stream).Kind)
}

// A line that spans writes is read whole. A CLI that writes no line end
// cannot fill the memory of the process: a line over the limit is dropped,
// and the next line is read.
func TestClaudeStreamLines(t *testing.T) {
	t.Parallel()
	stream := &claudeStream{}
	for _, chunk := range []string{`{"type":"result","sub`, `type":"success","is_error":false}`, "\n"} {
		_, _ = stream.Write([]byte(chunk))
	}
	require.NotNil(t, stream.result)

	stream = &claudeStream{}
	_, _ = stream.Write(bytes.Repeat([]byte("a"), maxStreamLine/2))
	_, _ = stream.Write(bytes.Repeat([]byte("a"), maxStreamLine/2+1))
	assert.Empty(t, stream.partial, "the stream keeps no byte of the long line")
	_, _ = stream.Write([]byte("end of the long line\n" + `{"type":"result","subtype":"error_max_turns","is_error":true}` + "\n"))
	require.NotNil(t, stream.result)
	assert.Equal(t, "error_max_turns", stream.result.Subtype)
}

// The first event system/init tells whether the CLI reached the server dagu
// of the tool bridge: only the status connected counts, also when the event
// spans writes, and a later event changes nothing. claudeWatch, which reads
// the lines of a running CLI, gives the same verdict for that event.
func TestClaudeStreamInit(t *testing.T) {
	t.Parallel()
	for servers, connected := range map[string]bool{
		`[{"name":"dagu","status":"connected"}]`:                                      true,
		`[{"name":"docs","status":"connected"},{"name":"dagu","status":"connected"}]`: true,
		`[{"name":"dagu","status":"failed"}]`:                                         false,
		`[{"name":"dagu","status":"pending"}]`:                                        false,
		`[{"name":"dagu_gateway","status":"connected"}]`:                              false,
		`[]`: false,
	} {
		stream := &claudeStream{}
		text := "not json\n" + `{"type":"system","subtype":"init","mcp_servers":` + servers + "}\n" +
			`{"type":"system","subtype":"init","mcp_servers":[{"name":"dagu","status":"` + map[bool]string{true: "failed", false: "connected"}[connected] + `"}]}` + "\n"
		_, _ = stream.Write([]byte(text[:30]))
		_, _ = stream.Write([]byte(text[30:]))
		stream.Flush()
		require.NotNil(t, stream.connected, servers)
		assert.Equal(t, connected, stream.connected["dagu"], servers)

		lines := strings.Split(text, "\n")
		_, ok := claudeWatch([]byte(lines[0]))
		assert.False(t, ok, servers)
		watched, ok := claudeWatch([]byte(lines[1]))
		require.True(t, ok, servers)
		assert.Equal(t, connected, watched["dagu"], servers)
	}
	assert.Nil(t, readStream(`{"type":"result","subtype":"success","is_error":false}`).connected)
}

// The first event system/init tells apart the server dagu_gateway of the MCP
// gateway.
func TestClaudeStreamGatewayInit(t *testing.T) {
	t.Parallel()
	text := `{"type":"system","subtype":"init","mcp_servers":[{"name":"dagu","status":"connected"},{"name":"dagu_gateway","status":"failed"}]}` + "\n"
	stream := readStream(text)
	assert.True(t, stream.connected["dagu"])
	assert.False(t, stream.connected["dagu_gateway"])
	assert.True(t, readStream(strings.Replace(text, "failed", "connected", 1)).connected["dagu_gateway"])
}

// classifyClaude follows the tables of Spec 091, "Failure kinds".
func TestClaudeFailureKinds(t *testing.T) {
	t.Parallel()
	result := func(fields string) string {
		return `{"type":"result","is_error":true,` + fields + `}` + "\n"
	}
	assistant := func(name string) string {
		return `{"type":"assistant","error":"` + name + `","message":{"content":[]}}` + "\n"
	}
	for name, tc := range map[string]struct {
		stream string
		exit   int
		kind   ir.AgentFailureKind
		reason string
	}{
		"auth by assistant error": {assistant("authentication_failed") + result(`"subtype":"success"`), 1, ir.AgentKindAuthRequired, "auth_required"},
		"auth by status":          {result(`"subtype":"error_during_execution","api_error_status":401`), 1, ir.AgentKindAuthRequired, "auth_required"},
		"rate limit by assistant": {assistant("rate_limit") + result(`"subtype":"success"`), 1, ir.AgentKindRateLimited, "rate_limited"},
		"rate limit by status":    {result(`"subtype":"error_during_execution","api_error_status":429`), 1, ir.AgentKindRateLimited, "rate_limited"},
		"auth by text":            {result(`"subtype":"success","result":"Please run /login"`), 1, ir.AgentKindAuthRequired, "auth_required"},
		"rate limit by text":      {result(`"subtype":"success","result":"You've hit your session limit"`), 1, ir.AgentKindRateLimited, "rate_limited"},
		// The text test is a fallback: a structured error that is neither
		// wins over the words of the result.
		"text beside a structured error": {assistant("server_error") + result(`"subtype":"error_during_execution","result":"Please run /login"`), 1, ir.AgentKindError, "error_during_execution"},
		"max turns":                      {result(`"subtype":"error_max_turns"`), 1, ir.AgentKindError, "max_tool_iterations"},
		"max budget":                     {result(`"subtype":"error_max_budget_usd"`), 1, ir.AgentKindError, "error_max_budget_usd"},
		"structured output retries":      {result(`"subtype":"error_max_structured_output_retries"`), 1, ir.AgentKindError, "schema_mismatch"},
		"error result with no subtype":   {result(`"result":"failed"`), 0, ir.AgentKindError, "error"},
		"no result":                      {`{"type":"system","subtype":"init"}`, 0, ir.AgentKindError, "no_result"},
		"no result and an exit code":     {"", 3, ir.AgentKindError, "exit"},
		"success and an exit code":       {`{"type":"result","subtype":"success","is_error":false}`, 2, ir.AgentKindError, "exit"},
		// The CLI recovers from the events of a retry.
		"retry events only": {`{"type":"system","subtype":"api_retry","error":"rate_limit"}` + "\n" + `{"type":"result","subtype":"success","is_error":false}`, 0, ir.AgentKindOK, ""},
	} {
		outcome := classifyClaude(tc.exit, readStream(tc.stream))
		assert.Equal(t, tc.kind, outcome.Kind, name)
		assert.Equal(t, tc.reason, outcome.Reason, name)
	}
}

// The last result message is the result of the attempt, also when a field
// of it has an unexpected type.
func TestClaudeStreamLastResult(t *testing.T) {
	t.Parallel()
	stream := readStream(`{"type":"result","subtype":"success","is_error":false,"structured_output":{"verdict":"accept"}}
{"type":"result","subtype":"success","is_error":false,"result":{"not":"text"},"structured_output":{"verdict":"maybe"}}`)
	require.NotNil(t, stream.result)
	assert.JSONEq(t, `{"verdict":"maybe"}`, string(stream.result.StructuredOutput))
}
