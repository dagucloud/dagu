// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"bytes"
	"cmp"
	"encoding/json"
	"io"
	"strconv"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// The stream of the agent provider qwen (Spec 091, "Stream of qwen"):
// `qwen --output-format stream-json` writes one JSON event per line.

// qwenStream is what Dagu takes from the events of an attempt of qwen.
type qwenStream struct {
	// result is the last event result, or nil before one.
	result *qwenResult
	// calls are the names of the tool_use blocks, as tool_calls lists
	// them, in order.
	calls []string
	// connected tells, by name, whether the first event system/init gave
	// each MCP server the status connected. It is nil before that event.
	connected map[string]bool
	// usage sums the usage of the assistant messages that report tokens,
	// and Calls counts them.
	usage ir.ModelUsage
	// unread reports a line that Dagu could not read, which may have held
	// a tool call or the result.
	unread bool
}

// qwenEvent is the kind of an event of the stream.
type qwenEvent struct {
	Type    string `json:"type"`
	Subtype string `json:"subtype"`
}

// qwenInit is the event system/init.
type qwenInit struct {
	// MCPServers are the MCP servers of the CLI, each with the status of
	// its connection.
	MCPServers []struct {
		Name   string `json:"name"`
		Status string `json:"status"`
	} `json:"mcp_servers"`
}

// qwenAssistant is the event assistant: one answer of the model.
type qwenAssistant struct {
	Message struct {
		Content []struct {
			Type string `json:"type"`
			Name string `json:"name"`
		} `json:"content"`
		Usage *qwenUsage `json:"usage"`
	} `json:"message"`
}

// qwenUsage is the token usage of an answer of the model. InputTokens
// counts CacheReadInputTokens too.
type qwenUsage struct {
	InputTokens          int64 `json:"input_tokens"`
	OutputTokens         int64 `json:"output_tokens"`
	CacheReadInputTokens int64 `json:"cache_read_input_tokens"`
}

// qwenResult is the event result, the end of the run.
type qwenResult struct {
	Subtype        string  `json:"subtype"`
	IsError        bool    `json:"is_error"`
	TerminalReason string  `json:"terminal_reason"`
	Result         *string `json:"result"`
	// StructuredResult is the typed result of a run with --json-schema, as
	// the CLI wrote it.
	StructuredResult json.RawMessage `json:"structured_result"`
}

const (
	// qwenConnected is the status that the event system/init gives an MCP
	// server that the CLI reached.
	qwenConnected = "connected"
	// qwenTypedResultTool is the tool of the CLI that carries the typed
	// result. It is not a tool call of the agent.
	qwenTypedResultTool = "structured_output"
	// qwenNoTypedResult is the terminal reason of a run with --json-schema
	// whose model answered with no typed result.
	qwenNoTypedResult = "structured_output_missing"
	// qwenTurnLimitExit is the exit code of a run that reached
	// --max-session-turns, which writes no event result.
	qwenTurnLimitExit = 53
)

// qwenBuiltinNames are the names of the built-in tools of a bare run as
// tool_calls lists them.
var qwenBuiltinNames = map[string]string{qwenReadTool: "read", qwenEditTool: "edit", qwenShellTool: "shell"}

// parseQwenStream is the Parse of qwen: stdout is the whole stream of an
// attempt. It ignores a line that is not a JSON object and an event that it
// does not read.
func parseQwenStream(stdout io.Reader, exitCode int) (Transcript, error) {
	stream := &qwenStream{}
	if err := eachLine(stdout, stream.readLine, func() { stream.unread = true }); err != nil {
		return Transcript{}, err
	}
	return stream.transcript(exitCode), nil
}

func (s *qwenStream) readLine(line []byte) {
	line = bytes.TrimSpace(line)
	if len(line) == 0 || line[0] != '{' {
		return
	}
	var event qwenEvent
	if json.Unmarshal(line, &event) != nil {
		s.unread = true
		return
	}
	switch {
	case event.Type == "system" && event.Subtype == "init":
		if s.connected == nil {
			connected, ok := qwenServers(line)
			s.connected, s.unread = connected, s.unread || !ok
		}
	case event.Type == "assistant":
		var answer qwenAssistant
		if json.Unmarshal(line, &answer) != nil {
			s.unread = true
			return
		}
		s.readAnswer(&answer)
	case event.Type == "result":
		var result qwenResult
		if json.Unmarshal(line, &result) != nil {
			s.unread = true
			return
		}
		s.result = &result
	}
}

// qwenServers reads line, an event system/init, and tells, by name,
// whether it gives each MCP server the status connected. It reports false
// when the event does not decode.
func qwenServers(line []byte) (map[string]bool, bool) {
	var event qwenInit
	if json.Unmarshal(line, &event) != nil {
		return nil, false
	}
	connected := make(map[string]bool, len(event.MCPServers))
	for _, server := range event.MCPServers {
		connected[server.Name] = connected[server.Name] || server.Status == qwenConnected
	}
	return connected, true
}

// readAnswer adds the tool calls of an answer, in order, and its usage when
// it reports tokens. The notice of a failed model request that the CLI
// writes as an answer reports none.
func (s *qwenStream) readAnswer(answer *qwenAssistant) {
	for _, block := range answer.Message.Content {
		if block.Type == "tool_use" && block.Name != qwenTypedResultTool {
			s.calls = append(s.calls, qwenToolName(block.Name))
		}
	}
	if u := answer.Message.Usage; u != nil && u.InputTokens+u.OutputTokens > 0 {
		s.usage.Calls++
		s.usage.InputTokens += u.InputTokens
		s.usage.CachedInputTokens += u.CacheReadInputTokens
		s.usage.OutputTokens += u.OutputTokens
	}
}

// qwenToolName returns the name of a tool call as tool_calls lists it
// (Spec 091, "Typed result").
func qwenToolName(name string) string {
	for _, server := range []string{BridgeServer, GatewayServer} {
		if tool, ok := strings.CutPrefix(name, mcpToolPrefix(server)); ok && tool != "" {
			return tool
		}
	}
	return cmp.Or(qwenBuiltinNames[name], name)
}

// transcript returns the transcript of an attempt that exited with
// exitCode. The text result is the field result of the event result, never
// the text of an answer, which can be a notice of the CLI.
func (s *qwenStream) transcript(exitCode int) Transcript {
	transcript := Transcript{Calls: s.calls, Connected: s.connected, Outcome: s.outcome(exitCode)}
	if s.result != nil {
		if s.result.Result != nil {
			transcript.Text = *s.result.Result
		}
		transcript.Structured = s.result.StructuredResult
	}
	if s.usage.Calls > 0 {
		usage := s.usage
		transcript.Usage = &usage
	}
	return transcript
}

// outcome classifies an attempt that exited with exitCode (Spec 091,
// "Detection with qwen"). The stream tells no failure kind, so a failure is
// of the kind error until the relay of the attempt gives one.
func (s *qwenStream) outcome(exitCode int) Outcome {
	code := strconv.Itoa(exitCode)
	result := s.result
	switch {
	case result == nil && exitCode == qwenTurnLimitExit:
		return Outcome{Kind: ir.AgentKindError, Reason: "max_tool_iterations",
			Detail: "the CLI reached max_tool_iterations before an answer"}
	case result == nil && exitCode != 0:
		return Outcome{Kind: ir.AgentKindError, Reason: "exit",
			Detail: "the CLI exited with the code " + code + " and wrote no result message"}
	case result == nil:
		return Outcome{Kind: ir.AgentKindError, Reason: "no_result", Detail: "the CLI wrote no result message"}
	case result.IsError && result.TerminalReason == qwenNoTypedResult:
		return Outcome{Kind: ir.AgentKindError, Reason: "no_result", Detail: "the CLI ended with " + qwenNoTypedResult}
	case result.IsError || result.Subtype != "success":
		reason := cmp.Or(result.TerminalReason, result.Subtype, "error")
		return Outcome{Kind: ir.AgentKindError, Reason: reason, Detail: "the CLI ended with " + reason}
	case exitCode != 0:
		return Outcome{Kind: ir.AgentKindError, Reason: "exit",
			Detail: "the CLI reported success and exited with the code " + code}
	case s.unread:
		return Outcome{Kind: ir.AgentKindError, Reason: "no_result",
			Detail: "the CLI wrote a line that Dagu could not read"}
	default:
		return Outcome{Kind: ir.AgentKindOK}
	}
}

// qwenWatch is the Watch of qwen, whose first event system/init gives the
// status of each MCP server.
func qwenWatch(line []byte) (map[string]bool, bool) {
	var event qwenEvent
	if json.Unmarshal(line, &event) != nil || event.Type != "system" || event.Subtype != "init" {
		return nil, false
	}
	return qwenServers(line)
}

// qwenBridgeMissed is the BridgeMissed of qwen, which tells in its event
// system/init whether it connected to the bridge. A run goes on without an
// MCP server that it could not reach.
func qwenBridgeMissed(t Transcript, _ bool) string {
	if t.Connected != nil && !t.Connected[BridgeServer] {
		return "the CLI did not report the tool bridge as connected"
	}
	return ""
}

// qwenGatewayMissed is the GatewayMissed of qwen, which needs both its event
// system/init to give the gateway the status connected and the gateway to
// get a request with the secret of the attempt.
func qwenGatewayMissed(t Transcript, reached bool) string {
	switch {
	case !t.Connected[GatewayServer]:
		return "the CLI did not report the MCP gateway as connected"
	case !reached:
		return "the MCP gateway got no request with the secret of the attempt"
	}
	return ""
}

// qwenToolCalls is the ToolCalls of qwen, whose stream lists each call.
func qwenToolCalls(t Transcript, _ []Call) []string {
	return t.Calls
}
