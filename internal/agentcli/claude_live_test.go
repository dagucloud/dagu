// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The lines have the form of Claude Code 2.1.353.
func TestClaudeActivities(t *testing.T) {
	t.Parallel()
	const session = `"session_id":"s","parent_tool_use_id":null}`
	read := claudeActivities()
	for _, tc := range []struct {
		name, line string
		want       []Activity
	}{
		{"Init", `{"type":"system","subtype":"init","cwd":"/work","mcp_servers":[],"session_id":"s"}`, nil},
		{"Plain", "Loading tools", nil},
		{"Retry", `{"type":"system","subtype":"api_retry","attempt":2,"max_retries":10,"retry_delay_ms":1099,"error_status":401,"error":"authentication_failed","session_id":"s"}`,
			[]Activity{{Kind: ActivityNotice, Text: "Model request failed (401 authentication_failed): retry 2 of 10 in 1.1s"}}},
		{"RetryWithoutAnswer", `{"type":"system","subtype":"api_retry","attempt":1,"max_retries":10,"retry_delay_ms":614.4,"error_status":null,"error":"unknown","session_id":"s"}`,
			[]Activity{{Kind: ActivityNotice, Text: "Model request failed (unknown): retry 1 of 10 in 600ms"}}},
		{"Message", `{"type":"assistant","message":{"content":[{"type":"text","text":"I look at the tests."}]},` + session,
			[]Activity{{Kind: ActivityMessage, Text: "I look at the tests."}}},
		{"Command", `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"description":"Test","command":"npm test"}}]},` + session,
			[]Activity{{Kind: ActivityCall, Tool: "Bash", Text: "npm test"}}},
		{"Failure", `{"type":"user","message":{"content":[{"type":"tool_result","content":"Exit code 3\nhi","is_error":true,"tool_use_id":"t1"}]},` + session,
			[]Activity{{Kind: ActivityCallFailed, Tool: "Bash", Text: "Exit code 3\nhi"}}},
		{"Calls", `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t2","name":"Write","input":{"file_path":"/a","content":"x"}},{"type":"tool_use","id":"t3","name":"mcp__github__get_issue","input":{"url":"u","n":1}},{"type":"tool_use","id":"t4","name":"mcp__dagu__ask_user","input":{}}]},` + session,
			[]Activity{
				{Kind: ActivityCall, Tool: "Write", Text: "/a"},
				{Kind: ActivityCall, Tool: "github/get_issue", Text: `{"url":"u","n":1}`},
				{Kind: ActivityCall, Tool: "ask_user"},
			}},
		{"Files", `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t7","name":"Read","input":{"file_path":"/work/src/a.go"}},{"type":"tool_use","id":"t8","name":"Read","input":{"file_path":"/workshop/a.go"}},{"type":"tool_use","id":"t9","name":"Bash","input":{"command":"/work/run.sh"}}]},` + session,
			[]Activity{
				{Kind: ActivityCall, Tool: "Read", Text: "src/a.go"},
				{Kind: ActivityCall, Tool: "Read", Text: "/workshop/a.go"},
				{Kind: ActivityCall, Tool: "Bash", Text: "/work/run.sh"},
			}},
		{"Success", `{"type":"user","message":{"content":[{"type":"tool_result","content":"done","tool_use_id":"t2"}]},` + session, nil},
		{"FailureInBlocks", `{"type":"user","message":{"content":[{"type":"tool_result","content":[{"type":"text","text":"<tool_use_error>No issue</tool_use_error>"}],"is_error":true,"tool_use_id":"t3"}]},` + session,
			[]Activity{{Kind: ActivityCallFailed, Tool: "github/get_issue", Text: "No issue"}}},
		{"Subagent", `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t5","name":"Read","input":{"file_path":"/b"}}]},"session_id":"s","parent_tool_use_id":"t9"}`,
			[]Activity{{Kind: ActivityCall, Tool: "Read", Text: "/b", Nested: true}}},
		// The tool of the CLI for a typed reply is no work of the agent.
		{"StructuredOutput", `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t6","name":"StructuredOutput","input":{"a":1}}]},` + session, nil},
		{"Reply", `{"type":"result","subtype":"success","is_error":false,"result":"All done.","session_id":"s"}`,
			[]Activity{{Kind: ActivityReply, Text: "All done."}}},
	} {
		assert.Equal(t, tc.want, read([]byte(tc.line)), tc.name)
	}
}

// The step gets the stdout that claude writes without its events, and the
// output of a CLI that writes none stays as it is.
func TestClaudeText(t *testing.T) {
	t.Parallel()
	const start = `{"type":"system","subtype":"init","session_id":"s"}` + "\n" +
		`{"type":"assistant","message":{"content":[{"type":"text","text":"I look."}]},"session_id":"s"}` + "\n"
	result := func(fields string) string {
		return `{"type":"result",` + fields + `,"session_id":"s"}` + "\n"
	}
	for name, tc := range map[string]struct{ stdout, want string }{
		"Reply":      {start + result(`"subtype":"success","result":"All done.\n\nTwo lines."`), "All done.\n\nTwo lines.\n"},
		"LineEnd":    {start + result(`"subtype":"success","result":"All done.\n"`), "All done.\n"},
		"EmptyReply": {start + result(`"subtype":"success","result":""`), "\n"},
		"Refused":    {start + result(`"subtype":"success","is_error":true,"api_error_status":401,"result":"Invalid API key"`), "Invalid API key\n"},
		"MaxTurns": {start + result(`"subtype":"error_max_turns","is_error":true,"errors":["Reached maximum number of turns (2)"]`),
			"Error: Reached maximum number of turns (2)\n"},
		"FailedStart":    {result(`"subtype":"error_during_execution","is_error":true,"errors":["No conversation found"]`), "Error: No conversation found\n"},
		"LastReply":      {start + result(`"subtype":"success","result":"one"`) + result(`"subtype":"success","result":"two"`), "two\n"},
		"Killed":         {start, ""},
		"NewerEvent":     {start + `{"type":"heartbeat"}` + "\n" + result(`"subtype":"success","result":"ok"`), "ok\n"},
		"Wrapper":        {"Loading\n\n" + start + result(`"subtype":"success","result":"ok"`), "Loading\n\nok\n"},
		"WrapperAfter":   {start + result(`"subtype":"success","result":"ok"`) + "bye", "bye\nok\n"},
		"Text":           {"plain\n\n  text", "plain\n\n  text"},
		"JSONOfOther":    {`{"type":"report","ok":true}` + "\n", `{"type":"report","ok":true}` + "\n"},
		"SessionOfOther": {`{"type":"report","session_id":"s"}` + "\n", `{"type":"report","session_id":"s"}` + "\n"},
		"Empty":          {"", ""},
	} {
		var out bytes.Buffer
		require.NoError(t, claudeText(strings.NewReader(tc.stdout), &out), name)
		assert.Equal(t, tc.want, out.String(), name)
	}
	long := strings.NewReader(strings.Repeat("a", maxStreamLine+1))
	assert.ErrorContains(t, claudeText(long, io.Discard), "over the limit of 64 MiB", "an output that is not read is an error")
}

// A step that chooses the form of the stdout of its CLI keeps it.
func TestLiveApplies(t *testing.T) {
	t.Parallel()
	live := registry["claude"].Live
	args := func(args ...string) map[string]any { return map[string]any{ir.HarnessArgsKey: args} }
	assert.True(t, live.Applies(nil))
	assert.True(t, live.Applies(map[string]any{"model": "sonnet", "verbose": true}))
	assert.True(t, live.Applies(args("--max-turns", "5", "--json-schema", "{}")))
	for _, options := range []map[string]any{
		{"output_format": "text"}, {"output-format": "json"}, args("--output-format=stream-json"), args("--output-format", "text"),
	} {
		assert.False(t, live.Applies(options), options)
	}
	assert.False(t, (*Live)(nil).Applies(nil))
}
