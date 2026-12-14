// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// Spec 091 reads the stream of `claude --output-format stream-json`: one JSON
// object for each line. Dagu ignores a line that is not JSON.

// claudeEvent is the part of a stream object that Dagu reads.
type claudeEvent struct {
	Type    string `json:"type"`
	Subtype string `json:"subtype"`
	// Error is the error of an assistant message.
	Error   string `json:"error"`
	Message struct {
		Content json.RawMessage `json:"content"`
		Error   string          `json:"error"`
	} `json:"message"`
	IsError        bool    `json:"is_error"`
	Result         *string `json:"result"`
	APIErrorStatus *int    `json:"api_error_status"`

	// StructuredOutput is the typed result of a step with output_schema,
	// as the CLI wrote it.
	StructuredOutput json.RawMessage `json:"structured_output"`

	// MCPServers are the MCP servers of the event system/init, each with the
	// status of the connection of the CLI.
	MCPServers []claudeMCPStatus `json:"mcp_servers"`
}

// claudeMCPStatus is a server of the event system/init.
type claudeMCPStatus struct {
	Name   string `json:"name"`
	Status string `json:"status"`
}

// mcpConnectedStatus is the status that the event system/init gives a server
// that the CLI reached.
const mcpConnectedStatus = "connected"

// claudeStream collects what Dagu needs from the lines that the CLI wrote.
// It implements io.Writer.
type claudeStream struct {
	partial []byte
	// skipping is true while Write drops a line over maxStreamLine.
	skipping bool
	// toolCalls are the normalized names of the tool_use blocks, in order.
	toolCalls []string
	// lastAssistantError is the error of the last assistant message.
	lastAssistantError string
	// result is the last message of the type result.
	result *claudeEvent
	// connected tells, by name, whether the first event system/init gave
	// each MCP server the status connected. It is nil before that event.
	connected map[string]bool
}

// Write reads the complete lines of p and keeps the rest for the next call.
func (s *claudeStream) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		end := bytes.IndexByte(p, '\n')
		if s.skipping {
			if end < 0 {
				return n, nil
			}
			s.skipping = false
			p = p[end+1:]
			continue
		}
		if end < 0 {
			if len(s.partial)+len(p) > maxStreamLine {
				s.partial, s.skipping = nil, true
				return n, nil
			}
			s.partial = append(s.partial, p...)
			return n, nil
		}
		if len(s.partial)+end <= maxStreamLine {
			s.readLine(append(s.partial, p[:end]...))
		}
		s.partial = s.partial[:0]
		p = p[end+1:]
	}
	return n, nil
}

// Flush reads a last line that has no line end.
func (s *claudeStream) Flush() {
	if len(bytes.TrimSpace(s.partial)) > 0 {
		s.readLine(s.partial)
	}
	s.partial, s.skipping = nil, false
}

func (s *claudeStream) readLine(line []byte) {
	event, ok := parseEvent(line)
	if !ok {
		return
	}
	switch event.Type {
	case "system":
		if event.isInit() && s.connected == nil {
			s.connected = event.connectedServers()
		}
	case "assistant":
		s.lastAssistantError = event.Error
		if s.lastAssistantError == "" {
			s.lastAssistantError = event.Message.Error
		}
		s.readToolUses(event.Message.Content)
	case "result":
		s.result = event
	}
}

// parseEvent reads one line of the stream. It reports false for a line that
// is not a JSON object. A field of an unexpected type stays at its zero
// value and the other fields are read, so a later result message always
// replaces an earlier one.
func parseEvent(line []byte) (*claudeEvent, bool) {
	line = bytes.TrimSpace(line)
	if len(line) == 0 || line[0] != '{' {
		return nil, false
	}
	var event claudeEvent
	if err := json.Unmarshal(line, &event); err != nil && !errors.As(err, new(*json.UnmarshalTypeError)) {
		return nil, false
	}
	return &event, true
}

// isInit reports whether the event is system/init.
func (e *claudeEvent) isInit() bool { return e.Type == "system" && e.Subtype == "init" }

// connectedServers tells, by name, whether the event gives each MCP server
// the status connected.
func (e *claudeEvent) connectedServers() map[string]bool {
	connected := make(map[string]bool, len(e.MCPServers))
	for _, server := range e.MCPServers {
		connected[server.Name] = connected[server.Name] || server.Status == mcpConnectedStatus
	}
	return connected
}

// claudeWatch is the Watch of claude, whose first event system/init gives
// the status of each MCP server.
func claudeWatch(line []byte) (map[string]bool, bool) {
	event, ok := parseEvent(line)
	if !ok || !event.isInit() {
		return nil, false
	}
	return event.connectedServers(), true
}

// structuredOutputTool is the tool of the CLI that carries the typed result.
// It is not a tool call of the agent.
const structuredOutputTool = "StructuredOutput"

// readToolUses adds the tool_use blocks of an assistant message in order.
func (s *claudeStream) readToolUses(content json.RawMessage) {
	if len(content) == 0 || content[0] != '[' {
		return
	}
	var blocks []struct {
		Type string `json:"type"`
		Name string `json:"name"`
	}
	if err := json.Unmarshal(content, &blocks); err != nil {
		return
	}
	for _, block := range blocks {
		if block.Type == "tool_use" && block.Name != structuredOutputTool {
			s.toolCalls = append(s.toolCalls, normalizeToolName(block.Name))
		}
	}
}

// normalizeToolName returns the name of a tool call as the output tool_calls
// lists it (Spec 091, "Typed result").
func normalizeToolName(name string) string {
	for _, server := range []string{mcpToolPrefix(BridgeServer), mcpToolPrefix(GatewayServer)} {
		if tool, ok := strings.CutPrefix(name, server); ok && tool != "" {
			return tool
		}
	}
	switch name {
	case "Read", "Write", "Edit":
		return strings.ToLower(name)
	case "Grep", "Glob":
		return "search"
	case "Bash":
		return "shell"
	default:
		return name
	}
}

// parseClaudeStream is the Parse of claude: stdout is the whole stream of
// an attempt.
func parseClaudeStream(stdout io.Reader, exitCode int) (Transcript, error) {
	stream := &claudeStream{}
	if _, err := io.Copy(stream, stdout); err != nil {
		return Transcript{}, err
	}
	stream.Flush()
	return stream.transcript(exitCode), nil
}

// transcript returns the transcript of an attempt that exited with exitCode.
func (s *claudeStream) transcript(exitCode int) Transcript {
	transcript := Transcript{
		Calls:     s.toolCalls,
		Connected: s.connected,
		Outcome:   classifyClaude(exitCode, s),
	}
	if result := s.result; result != nil {
		if result.Result != nil {
			transcript.Text = *result.Result
		}
		transcript.Structured = result.StructuredOutput
	}
	return transcript
}

// classifyClaude applies Spec 091, "Detection with claude", to an attempt
// that exited with exitCode. It reads the final result and the last
// assistant message, and not the events system/api_retry, since the CLI can
// recover from them. A text test is a fallback when the structured fields
// are absent.
func classifyClaude(exitCode int, stream *claudeStream) Outcome {
	result := stream.result
	if result == nil {
		if exitCode != 0 {
			return Outcome{Kind: ir.AgentKindError, Reason: "exit",
				Detail: "the CLI exited with the code " + strconv.Itoa(exitCode) + " and wrote no result message"}
		}
		return Outcome{Kind: ir.AgentKindError, Reason: "no_result", Detail: "the CLI wrote no result message"}
	}

	if result.IsError {
		kind := ir.AgentKindError
		switch {
		case stream.lastAssistantError == "authentication_failed" || statusIs(result.APIErrorStatus, 401):
			kind = ir.AgentKindAuthRequired
		case stream.lastAssistantError == "rate_limit" || statusIs(result.APIErrorStatus, 429):
			kind = ir.AgentKindRateLimited
		case stream.lastAssistantError == "" && result.APIErrorStatus == nil:
			kind = kindFromText(result.Result)
		}
		if kind != ir.AgentKindError {
			return Outcome{Kind: kind, Reason: string(kind), Detail: "the CLI ended with " + string(kind)}
		}
	}

	switch {
	case result.Subtype == "success" && !result.IsError && exitCode == 0:
		return Outcome{Kind: ir.AgentKindOK}
	case result.Subtype == "error_max_turns":
		return Outcome{Kind: ir.AgentKindError, Reason: "max_tool_iterations",
			Detail: "the CLI reached max_tool_iterations before an answer"}
	case result.Subtype == "error_max_structured_output_retries":
		return Outcome{Kind: ir.AgentKindError, Reason: "schema_mismatch",
			Detail: "the CLI ended with error_max_structured_output_retries"}
	case result.Subtype == "success" && exitCode != 0:
		return Outcome{Kind: ir.AgentKindError, Reason: "exit",
			Detail: "the CLI reported success and exited with the code " + strconv.Itoa(exitCode)}
	case result.Subtype != "" && result.Subtype != "success":
		return Outcome{Kind: ir.AgentKindError, Reason: result.Subtype, Detail: "the CLI ended with " + result.Subtype}
	default:
		return Outcome{Kind: ir.AgentKindError, Reason: "error", Detail: "the CLI ended with an error result"}
	}
}

func statusIs(status *int, want int) bool { return status != nil && *status == want }

// kindFromText is the fallback of Spec 091 for an error result with no
// structured field: a text with /login is auth_required, and a text with
// both "hit your" and "limit" is rate_limited.
func kindFromText(text *string) ir.AgentFailureKind {
	if text == nil {
		return ir.AgentKindError
	}
	lower := strings.ToLower(*text)
	switch {
	case strings.Contains(lower, "/login"):
		return ir.AgentKindAuthRequired
	case strings.Contains(lower, "hit your") && strings.Contains(lower, "limit"):
		return ir.AgentKindRateLimited
	default:
		return ir.AgentKindError
	}
}

// claudeBridgeMissed is the BridgeMissed of claude, which tells in its event
// system/init whether it connected to the bridge.
func claudeBridgeMissed(t Transcript, _ bool) string {
	if t.Connected != nil && !t.Connected[BridgeServer] {
		return "the CLI did not report the tool bridge as connected"
	}
	return ""
}

// claudeGatewayMissed is the GatewayMissed of claude, which needs both its
// event system/init to give the gateway the status connected and the
// gateway to get a request with the secret of the attempt (Spec 091, "Stream
// of claude").
func claudeGatewayMissed(t Transcript, reached bool) string {
	switch {
	case !t.Connected[GatewayServer]:
		return "the CLI did not report the MCP gateway as connected"
	case !reached:
		return "the MCP gateway got no request with the secret of the attempt"
	}
	return ""
}

// claudeToolCalls is the ToolCalls of claude, whose stream lists each call.
func claudeToolCalls(t Transcript, _ []Call) []string {
	return t.Calls
}
