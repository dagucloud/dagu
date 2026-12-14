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

// The stream of codex gives the last agent message as the text, each MCP
// tool call once, and the usage of the turns. It passes over a line that is
// not a JSON object.
func TestCodexStream(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		stream   string
		exitCode int
		text     string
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

// The calls that the bridge admitted are the calls of its tools, in their
// order. An item of the stream of the server dagu stands for the next such
// call of its name, so no call is listed twice; any other item stays
// <server>/<tool>: a tool of the CLI, also a resource tool that the stream
// reports under the server dagu, and a call of a tool of the bridge that the
// bridge never got.
func TestMergeCodexCalls(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		items, calls, want []string
	}{
		"same calls":    {[]string{"dagu/a", "dagu/b"}, []string{"a", "b"}, []string{"a", "b"}},
		"dropped items": {[]string{"dagu/b"}, []string{"a", "b", "c"}, []string{"a", "b", "c"}},
		"no bridge":     {[]string{"codex/list_mcp_resources"}, nil, []string{"codex/list_mcp_resources"}},
		"tool of the CLI between calls": {
			[]string{"dagu/a", "codex/list_mcp_resources", "dagu/read_mcp_resource", "dagu/b"}, []string{"a", "b"},
			[]string{"a", "codex/list_mcp_resources", "dagu/read_mcp_resource", "b"},
		},
		"resource tool with a dropped call": {
			[]string{"dagu/read_mcp_resource"}, []string{"lookup"},
			[]string{"dagu/read_mcp_resource", "lookup"},
		},
		"call that never reached the bridge": {[]string{"dagu/a", "dagu/a"}, []string{"a"}, []string{"a", "dagu/a"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, mergeCodexCalls(tc.items, tc.calls))
		})
	}
}
