// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// The lines have the form of codex 0.179.0.
func TestCodexActivities(t *testing.T) {
	t.Parallel()
	read := codexActivities()
	for _, tc := range []struct {
		name, line string
		want       []Activity
	}{
		{"Start", `{"type":"thread.started","thread_id":"t-1"}`, nil},
		{"Plain", "Reading prompt from stdin...", nil},
		{"Warning", `{"type":"item.completed","item":{"id":"item_0","type":"error","message":"Model metadata not found."}}`, nil},
		{"Message", `{"type":"item.completed","item":{"id":"item_1","type":"agent_message","text":"I look at the tests."}}`,
			[]Activity{{Kind: ActivityMessage, Text: "I look at the tests."}}},
		{"Command", `{"type":"item.started","item":{"id":"item_2","type":"command_execution","command":"/bin/zsh -lc 'npm test'","aggregated_output":"","exit_code":null,"status":"in_progress"}}`,
			[]Activity{{Kind: ActivityCall, Tool: "shell", Text: "/bin/zsh -lc 'npm test'"}}},
		{"FailedCommand", `{"type":"item.completed","item":{"id":"item_2","type":"command_execution","command":"/bin/zsh -lc 'npm test'","aggregated_output":"3 tests failed\n","exit_code":1,"status":"failed"}}`,
			[]Activity{{Kind: ActivityCallFailed, Tool: "shell", Text: "Exit code 1\n3 tests failed\n"}}},
		// The stream gives no reason for a command that the CLI refused, and
		// can leave out the start of a call.
		{"RefusedCommand", `{"type":"item.completed","item":{"id":"item_3","type":"command_execution","command":"rm a","aggregated_output":"","exit_code":null,"status":"declined"}}`,
			[]Activity{{Kind: ActivityCall, Tool: "shell", Text: "rm a"}, {Kind: ActivityCallFailed, Tool: "shell"}}},
		{"Patch", `{"type":"item.started","item":{"id":"item_4","type":"file_change","changes":[{"path":"/w/a.go","kind":"update"},{"path":"/w/b.go","kind":"add"}],"status":"in_progress"}}`,
			[]Activity{{Kind: ActivityCall, Tool: "edit", Text: "/w/a.go, /w/b.go"}}},
		{"PatchDone", `{"type":"item.completed","item":{"id":"item_4","type":"file_change","changes":[{"path":"/w/a.go","kind":"update"},{"path":"/w/b.go","kind":"add"}],"status":"completed"}}`, nil},
		{"NewFile", `{"type":"item.started","item":{"id":"item_5","type":"file_change","changes":[{"path":"/w/c.go","kind":"add"}],"status":"in_progress"}}`,
			[]Activity{{Kind: ActivityCall, Tool: "write", Text: "/w/c.go"}}},
		{"BridgeTool", `{"type":"item.started","item":{"id":"item_6","type":"mcp_tool_call","server":"dagu","tool":"find-tickets","arguments":{"q":"x"},"result":null,"error":null,"status":"in_progress"}}`,
			[]Activity{{Kind: ActivityCall, Tool: "find-tickets", Text: `{"q":"x"}`}}},
		{"BridgeToolFailed", `{"type":"item.completed","item":{"id":"item_6","type":"mcp_tool_call","server":"dagu","tool":"find-tickets","arguments":{"q":"x"},"result":{"content":[{"type":"text","text":"no ticket"}],"structured_content":null},"error":null,"status":"failed"}}`,
			[]Activity{{Kind: ActivityCallFailed, Tool: "find-tickets", Text: "no ticket"}}},
		{"ToolOfCLI", `{"type":"item.completed","item":{"id":"item_7","type":"mcp_tool_call","server":"codex","tool":"list_mcp_resources","arguments":null,"result":null,"error":{"message":"unknown server"},"status":"failed"}}`,
			[]Activity{{Kind: ActivityCall, Tool: "codex/list_mcp_resources"}, {Kind: ActivityCallFailed, Tool: "codex/list_mcp_resources", Text: "unknown server"}}},
		{"LastMessage", `{"type":"item.completed","item":{"id":"item_8","type":"agent_message","text":"All done."}}`,
			[]Activity{{Kind: ActivityMessage, Text: "All done."}}},
		// The stream names no reply: it is the last message.
		{"Reply", `{"type":"turn.completed","usage":{"input_tokens":1}}`, []Activity{{Kind: ActivityReply, Text: "All done."}}},
	} {
		assert.Equal(t, tc.want, read([]byte(tc.line)), tc.name)
	}
}
