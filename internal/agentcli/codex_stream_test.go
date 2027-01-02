// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The stream of codex gives the last agent message as the text, each tool
// call once, and the usage of the turns. It passes over a line that is not a
// JSON object.
func TestCodexStream(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		stream   string
		exitCode int
		text     string
		calls    []string
		reason   string
		usage    *ir.ModelUsage
	}{
		"result": {
			stream: "not json\n[1]\n" +
				`{"type":"item.completed","item":{"type":"agent_message","text":"first"}}` + "\n" +
				`{"type":"item.started","item":{"type":"agent_message","text":"partial"}}` + "\n" +
				`{"type":"item.completed","item":{"type":"agent_message","text":"last"}}` + "\n" +
				`{"type":"turn.completed","usage":{"input_tokens":11,"output_tokens":7}}`,
			text: "last", usage: &ir.ModelUsage{Calls: 1, InputTokens: 11, OutputTokens: 7},
		},
		// Lines of codex 0.177.4. A command is a call of shell, a patch that
		// only adds files one of write, and any other patch one of edit.
		"tool calls": {
			stream: `{"type":"item.started","item":{"id":"item_0","type":"command_execution","command":"/bin/zsh -lc 'cat ws.txt'","aggregated_output":"","exit_code":null,"status":"in_progress"}}` + "\n" +
				`{"type":"item.completed","item":{"id":"item_0","type":"command_execution","command":"/bin/zsh -lc 'cat ws.txt'","aggregated_output":"WS_CONTENT\n","exit_code":0,"status":"completed"}}` + "\n" +
				`{"type":"item.completed","item":{"id":"item_1","type":"command_execution","command":"/bin/zsh -lc 'ls -la'","aggregated_output":"","exit_code":null,"status":"failed"}}` + "\n" +
				`{"type":"item.started","item":{"id":"item_2","type":"file_change","changes":[{"path":"/w/added.txt","kind":"add"}],"status":"in_progress"}}` + "\n" +
				`{"type":"item.completed","item":{"id":"item_2","type":"file_change","changes":[{"path":"/w/added.txt","kind":"add"}],"status":"completed"}}` + "\n" +
				`{"type":"item.started","item":{"id":"item_3","type":"file_change","changes":[{"path":"/w/new.txt","kind":"add"},{"path":"/w/ws.txt","kind":"update"}],"status":"in_progress"}}` + "\n" +
				`{"type":"item.started","item":{"id":"item_4","type":"mcp_tool_call","server":"dagu_gateway","tool":"dot.name-x","arguments":{},"result":null,"error":null,"status":"in_progress"}}` + "\n" +
				`{"type":"item.completed","item":{"id":"item_4","type":"mcp_tool_call","server":"dagu_gateway","tool":"dot.name-x","arguments":{},"result":{"content":[{"type":"text","text":"echo: "}],"structured_content":null},"error":null,"status":"completed"}}` + "\n" +
				`{"type":"item.completed","item":{"id":"item_5","type":"agent_message","text":"done"}}` + "\n" +
				`{"type":"turn.completed","usage":{"input_tokens":888,"cached_input_tokens":0,"cache_write_input_tokens":0,"output_tokens":36,"reasoning_output_tokens":0}}`,
			text: "done", calls: []string{"shell", "shell", "write", "edit", "dagu_gateway/dot.name-x"},
			usage: &ir.ModelUsage{Calls: 1, InputTokens: 888, OutputTokens: 36},
		},
		"no message": {
			stream: `{"type":"turn.completed","usage":{"input_tokens":11}}`,
			reason: "no_result", usage: &ir.ModelUsage{Calls: 1, InputTokens: 11},
		},
		// A final message whose text is not a string, or a final line that
		// does not decode, loses the answer: no earlier message stands in.
		"malformed final message": {
			stream: `{"type":"item.completed","item":{"type":"agent_message","text":"first"}}` + "\n" +
				`{"type":"item.completed","item":{"type":"agent_message","text":42}}` + "\n" +
				`{"type":"turn.completed","usage":{"input_tokens":1}}`,
			reason: "no_result", usage: &ir.ModelUsage{Calls: 1, InputTokens: 1},
		},
		"null final message": {
			stream: `{"type":"item.completed","item":{"type":"agent_message","text":"first"}}` + "\n" +
				`{"type":"item.completed","item":{"type":"agent_message","text":null}}` + "\n" +
				`{"type":"turn.completed","usage":{"input_tokens":1}}`,
			reason: "no_result", usage: &ir.ModelUsage{Calls: 1, InputTokens: 1},
		},
		"broken final line": {
			stream: `{"type":"item.completed","item":{"type":"agent_message","text":"first"}}` + "\n" +
				`{"type":"item.completed","item":{"type":"agent_message","text":"cut` + "\n" +
				`{"type":"turn.completed","usage":{"input_tokens":1}}`,
			text: "first", reason: "no_result", usage: &ir.ModelUsage{Calls: 1, InputTokens: 1},
		},
		"undecodable completed item": {
			stream: `{"type":"item.completed","item":{"type":"agent_message","text":"first"}}` + "\n" +
				`{"type":"item.completed","item":"final"}` + "\n" +
				`{"type":"turn.completed","usage":{"input_tokens":1}}`,
			text: "first", reason: "no_result", usage: &ir.ModelUsage{Calls: 1, InputTokens: 1},
		},
		"no completed turn": {
			stream: `{"type":"item.completed","item":{"type":"agent_message","text":"done"}}`,
			text:   "done", reason: "no_result",
		},
		"turn failed": {
			stream:   `{"type":"turn.failed","error":{"message":"boom"}}`,
			exitCode: 1, reason: "turn_failed",
		},
		"exit": {
			stream: `{"type":"item.completed","item":{"type":"agent_message","text":"done"}}` + "\n" +
				`{"type":"turn.completed","usage":{"input_tokens":1}}`,
			exitCode: 2, text: "done", reason: "exit", usage: &ir.ModelUsage{Calls: 1, InputTokens: 1},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			transcript, err := parseCodexStream(strings.NewReader(tc.stream), tc.exitCode)
			require.NoError(t, err)
			assert.Equal(t, tc.text, transcript.Text)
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

// The message of turn.failed tells a sign-in that codex cannot use and a
// usage limit, in the words of codex 0.180.0.
func TestCodexFailureKind(t *testing.T) {
	t.Parallel()
	for message, want := range map[string]ir.AgentFailureKind{
		"unexpected status 401 Unauthorized: Missing bearer or basic authentication in header":                                    ir.AgentKindAuthRequired,
		"Your access token could not be refreshed because your refresh token was already used. Please log out and sign in again.": ir.AgentKindAuthRequired,
		"You\u2019ve hit your usage limit. Upgrade to Pro (https://chatgpt.com/explore/pro), or try again in 3 days 2 hours.":     ir.AgentKindRateLimited,
		"exceeded retry limit, last status: 429 Too Many Requests":                                                                ir.AgentKindRateLimited,
		"Your workspace is out of credits. Ask your workspace owner to refill in order to continue.":                              ir.AgentKindRateLimited,
		"Quota exceeded. Check your plan and billing details.":                                                                    ir.AgentKindRateLimited,
		"stream disconnected before completion: error sending request":                                                            ir.AgentKindError,
	} {
		event, err := json.Marshal(map[string]any{"type": "turn.failed", "error": map[string]string{"message": message}})
		require.NoError(t, err)
		transcript, err := parseCodexStream(bytes.NewReader(event), 1)
		require.NoError(t, err)
		assert.Equal(t, want, transcript.Outcome.Kind, message)
		reason := string(want)
		if want == ir.AgentKindError {
			reason = "turn_failed"
		}
		assert.Equal(t, reason, transcript.Outcome.Reason, message)
		assert.NotContains(t, transcript.Outcome.Detail, message)
	}
}

// A line over the longest line that Dagu reads is passed over, and a later
// agent message is the answer. When the long line is the final message, the
// attempt fails and no earlier message stands in for it.
func TestCodexStreamLongLine(t *testing.T) {
	t.Parallel()
	long := `{"type":"item.completed","item":{"type":"agent_message","text":"` + strings.Repeat("x", maxStreamLine) + `"}}`
	const completed = `{"type":"turn.completed","usage":{"input_tokens":1}}`
	transcript, err := parseCodexStream(strings.NewReader(long+"\n"+
		`{"type":"item.completed","item":{"type":"agent_message","text":"short"}}`+"\n"+completed), 0)
	require.NoError(t, err)
	assert.Equal(t, "short", transcript.Text)
	assert.Equal(t, ir.AgentKindOK, transcript.Outcome.Kind)

	transcript, err = parseCodexStream(strings.NewReader(
		`{"type":"item.completed","item":{"type":"agent_message","text":"first"}}`+"\n"+long+"\n"+completed), 0)
	require.NoError(t, err)
	assert.Equal(t, ir.AgentKindError, transcript.Outcome.Kind)
	assert.Equal(t, "no_result", transcript.Outcome.Reason)
}

// The calls that the loopback MCP servers admitted are the calls of their
// tools, in their order. An item of the stream of the bridge or the gateway
// stands for the next such call of its server and tool, so no call is listed
// twice; any other item stays as it is: a built-in tool, a tool of the CLI,
// also a resource tool that the stream reports under the server dagu, and a
// call of a tool of a server that the server never got.
func TestMergeCodexCalls(t *testing.T) {
	t.Parallel()
	bridge := func(tool string) Call { return Call{Server: BridgeServer, Tool: tool} }
	gateway := func(tool string) Call { return Call{Server: GatewayServer, Tool: tool} }
	for name, tc := range map[string]struct {
		items []string
		calls []Call
		want  []string
	}{
		"same calls":    {[]string{"dagu/a", "dagu/b"}, []Call{bridge("a"), bridge("b")}, []string{"a", "b"}},
		"dropped items": {[]string{"dagu/b"}, []Call{bridge("a"), bridge("b"), bridge("c")}, []string{"a", "b", "c"}},
		"no bridge":     {[]string{"codex/list_mcp_resources"}, nil, []string{"codex/list_mcp_resources"}},
		"tool of the CLI between calls": {
			[]string{"dagu/a", "codex/list_mcp_resources", "dagu/read_mcp_resource", "dagu/b"}, []Call{bridge("a"), bridge("b")},
			[]string{"a", "codex/list_mcp_resources", "dagu/read_mcp_resource", "b"},
		},
		"resource tool with a dropped call": {
			[]string{"dagu/read_mcp_resource"}, []Call{bridge("lookup")},
			[]string{"dagu/read_mcp_resource", "lookup"},
		},
		"call that never reached the bridge": {[]string{"dagu/a", "dagu/a"}, []Call{bridge("a")}, []string{"a", "dagu/a"}},
		"gateway and built-in tools": {
			[]string{"shell", "dagu/a", "dagu_gateway/ops__a", "edit"}, []Call{bridge("a"), gateway("ops__a")},
			[]string{"shell", "a", "ops__a", "edit"},
		},
		// An item names its server, so it stands for no call of the same
		// tool of the other server.
		"same tool of both servers": {
			[]string{"dagu_gateway/a"}, []Call{bridge("a"), gateway("a")},
			[]string{"a", "a"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, mergeCodexCalls(tc.items, tc.calls))
		})
	}
}
