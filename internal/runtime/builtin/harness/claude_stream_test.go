// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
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
	assert.Equal(t, executor.AgentKindOK, classifyClaude(0, stream).kind)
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
// spans writes, and a later event changes nothing. serversUnreached, which
// follows the stdout file of a running CLI, gives the same verdict.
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
		assert.True(t, stream.initSeen, servers)
		assert.Equal(t, connected, stream.bridgeConnected, servers)

		spool := filepath.Join(t.TempDir(), "stdout")
		require.NoError(t, os.WriteFile(spool, []byte(text), 0o600))
		assert.Equal(t, !connected, serversUnreached(spool, nil, []string{"dagu"}), servers)
	}
	assert.False(t, readStream(`{"type":"result","subtype":"success","is_error":false}`).initSeen)
}

// The first event system/init tells apart the server dagu_gateway of the MCP
// gateway, and serversUnreached needs each server that it watches to be
// connected.
func TestClaudeStreamGatewayInit(t *testing.T) {
	t.Parallel()
	text := `{"type":"system","subtype":"init","mcp_servers":[{"name":"dagu","status":"connected"},{"name":"dagu_gateway","status":"failed"}]}` + "\n"
	stream := readStream(text)
	assert.True(t, stream.bridgeConnected)
	assert.False(t, stream.gatewayConnected)
	assert.True(t, readStream(strings.Replace(text, "failed", "connected", 1)).gatewayConnected)

	spool := filepath.Join(t.TempDir(), "stdout")
	require.NoError(t, os.WriteFile(spool, []byte(text), 0o600))
	assert.False(t, serversUnreached(spool, nil, []string{"dagu"}))
	assert.True(t, serversUnreached(spool, nil, []string{"dagu", "dagu_gateway"}))
}

// serversUnreached gives no verdict for a CLI that exits before its event
// system/init, or whose stream has no such event in its first
// maxInitWatchBytes.
func TestBridgeUnreachedNoInit(t *testing.T) {
	t.Parallel()
	exited := make(chan struct{})
	close(exited)
	for name, text := range map[string]string{
		"exited":     `{"type":"result","subtype":"success","is_error":false}` + "\n",
		"over limit": strings.Repeat("x", maxInitWatchBytes) + "\n" + `{"type":"system","subtype":"init","mcp_servers":[]}` + "\n",
	} {
		spool := filepath.Join(t.TempDir(), "stdout")
		require.NoError(t, os.WriteFile(spool, []byte(text), 0o600))
		assert.False(t, serversUnreached(spool, exited, []string{"dagu"}), name)
	}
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
		kind   executor.AgentFailureKind
		reason string
	}{
		"auth by assistant error": {assistant("authentication_failed") + result(`"subtype":"success"`), 1, executor.AgentKindAuthRequired, "auth_required"},
		"auth by status":          {result(`"subtype":"error_during_execution","api_error_status":401`), 1, executor.AgentKindAuthRequired, "auth_required"},
		"rate limit by assistant": {assistant("rate_limit") + result(`"subtype":"success"`), 1, executor.AgentKindRateLimited, "rate_limited"},
		"rate limit by status":    {result(`"subtype":"error_during_execution","api_error_status":429`), 1, executor.AgentKindRateLimited, "rate_limited"},
		"auth by text":            {result(`"subtype":"success","result":"Please run /login"`), 1, executor.AgentKindAuthRequired, "auth_required"},
		"rate limit by text":      {result(`"subtype":"success","result":"You've hit your session limit"`), 1, executor.AgentKindRateLimited, "rate_limited"},
		// The text test is a fallback: a structured error that is neither
		// wins over the words of the result.
		"text beside a structured error": {assistant("server_error") + result(`"subtype":"error_during_execution","result":"Please run /login"`), 1, executor.AgentKindError, "error_during_execution"},
		"max turns":                      {result(`"subtype":"error_max_turns"`), 1, executor.AgentKindError, "max_tool_iterations"},
		"max budget":                     {result(`"subtype":"error_max_budget_usd"`), 1, executor.AgentKindError, "error_max_budget_usd"},
		"structured output retries":      {result(`"subtype":"error_max_structured_output_retries"`), 1, executor.AgentKindError, "schema_mismatch"},
		"error result with no subtype":   {result(`"result":"failed"`), 0, executor.AgentKindError, "error"},
		"no result":                      {`{"type":"system","subtype":"init"}`, 0, executor.AgentKindError, "no_result"},
		"no result and an exit code":     {"", 3, executor.AgentKindError, "exit"},
		"success and an exit code":       {`{"type":"result","subtype":"success","is_error":false}`, 2, executor.AgentKindError, "exit"},
		// The CLI recovers from the events of a retry.
		"retry events only": {`{"type":"system","subtype":"api_retry","error":"rate_limit"}` + "\n" + `{"type":"result","subtype":"success","is_error":false}`, 0, executor.AgentKindOK, ""},
	} {
		outcome := classifyClaude(tc.exit, readStream(tc.stream))
		assert.Equal(t, tc.kind, outcome.kind, name)
		assert.Equal(t, tc.reason, outcome.reason, name)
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
