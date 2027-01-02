// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// The live progress of codex reads the stream that codex_stream.go describes.

// codexLiveEvent is the part of an event that the live progress reads. It is
// apart from codexEvent, in which a field that does not decode can cost the
// attempt its answer.
type codexLiveEvent struct {
	Type string        `json:"type"`
	Item codexLiveItem `json:"item"`
}

// codexLiveItem is the item of a codexLiveEvent.
type codexLiveItem struct {
	ID     string `json:"id"`
	Type   string `json:"type"`
	Status string `json:"status"`
	// Text is that of an item agent_message.
	Text string `json:"text"`
	// Command, Output, and ExitCode are those of an item command_execution.
	// The exit code is nil for a command that did not run.
	Command  string `json:"command"`
	Output   string `json:"aggregated_output"`
	ExitCode *int   `json:"exit_code"`
	// Changes are the files of an item file_change.
	Changes []struct {
		Path string `json:"path"`
		Kind string `json:"kind"`
	} `json:"changes"`
	// Server, Tool, Arguments, Result, and Error are those of an item
	// mcp_tool_call. Error tells why a call got no result.
	Server    string          `json:"server"`
	Tool      string          `json:"tool"`
	Arguments json.RawMessage `json:"arguments"`
	Result    struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
	} `json:"result"`
	Error struct {
		Message string `json:"message"`
	} `json:"error"`
}

// codexActivities is the Activities of codex.
func codexActivities() func(line []byte) []Activity {
	// The IDs of the calls that have not ended.
	calls := map[string]bool{}
	// The latest message of the agent, which is its reply once the turn is
	// completed.
	message := ""
	return func(line []byte) []Activity {
		event, ok := parseCodexLiveEvent(line)
		if !ok {
			return nil
		}
		item := &event.Item
		switch event.Type {
		case "turn.completed":
			return []Activity{{Kind: ActivityReply, Text: message}}
		case "item.started", "item.completed":
		default:
			return nil
		}
		completed := event.Type == "item.completed"
		if item.Type == "agent_message" && completed {
			message = item.Text
			return []Activity{{Kind: ActivityMessage, Text: message}}
		}
		tool, detail := item.call()
		if tool == "" {
			return nil
		}
		var activities []Activity
		// The CLI can complete a call that it did not report as started.
		if !calls[item.ID] {
			calls[item.ID] = true
			activities = append(activities, Activity{Kind: ActivityCall, Tool: tool, Text: detail})
		}
		if completed {
			delete(calls, item.ID)
			if item.Status == "failed" || item.Status == "declined" {
				activities = append(activities, Activity{Kind: ActivityCallFailed, Tool: tool, Text: item.failure()})
			}
		}
		return activities
	}
}

// parseCodexLiveEvent reads one line of the stream. It reports false for a
// line that is not a JSON object. A field of an unexpected type stays at its
// zero value.
func parseCodexLiveEvent(line []byte) (*codexLiveEvent, bool) {
	line = bytes.TrimSpace(line)
	if len(line) == 0 || line[0] != '{' {
		return nil, false
	}
	var event codexLiveEvent
	if err := json.Unmarshal(line, &event); err != nil && !errors.As(err, new(*json.UnmarshalTypeError)) {
		return nil, false
	}
	return &event, true
}

// call returns the name of the tool that the item calls and what the call
// does, or "" for an item that is no call.
func (i *codexLiveItem) call() (tool, detail string) {
	switch i.Type {
	case "command_execution":
		return codexShellTool, i.Command
	case "file_change":
		// The same names as in the list of tool calls.
		tool = codexWriteTool
		paths := make([]string, len(i.Changes))
		for n, change := range i.Changes {
			paths[n] = change.Path
			if change.Kind != "add" {
				tool = codexEditTool
			}
		}
		return tool, strings.Join(paths, ", ")
	case "mcp_tool_call":
		tool = i.Server + "/" + i.Tool
		if i.Server == BridgeServer || i.Server == GatewayServer {
			tool = i.Tool
		}
		var arguments map[string]json.RawMessage
		if json.Unmarshal(i.Arguments, &arguments) != nil || len(arguments) == 0 {
			return tool, ""
		}
		return tool, string(i.Arguments)
	}
	return "", ""
}

// failure returns why the call of the item failed, or "" when the CLI does not
// tell.
func (i *codexLiveItem) failure() string {
	switch {
	case i.ExitCode != nil:
		return fmt.Sprintf("Exit code %d\n%s", *i.ExitCode, i.Output)
	case i.Error.Message != "":
		return i.Error.Message
	case len(i.Result.Content) > 0:
		texts := make([]string, len(i.Result.Content))
		for n, block := range i.Result.Content {
			texts[n] = block.Text
		}
		return strings.Join(texts, "\n")
	}
	return i.Output
}
