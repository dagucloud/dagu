// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// Spec 091 reads the stream of `copilot --output-format json`: one JSON
// object for each line. Dagu ignores a line that is not JSON.

// The types of the events that Dagu reads.
const (
	copilotMessageEvent = "assistant.message"
	copilotToolEvent    = "tool.execution_start"
	copilotServersEvent = "session.mcp_servers_loaded"
	copilotErrorEvent   = "session.error"
	copilotResultEvent  = "result"
)

// copilotEvent is the part of an event of the CLI that Dagu reads.
type copilotEvent struct {
	Type string           `json:"type"`
	Data copilotEventData `json:"data"`
}

// copilotEventData is the data of an event, with the fields of each type of
// event that Dagu reads.
type copilotEventData struct {
	// Content is the text of an event assistant.message, which must be a
	// string.
	Content json.RawMessage `json:"content"`
	// ToolName names the tool of an event tool.execution_start. MCPServer
	// and MCPTool name the server and its tool for a tool of an MCP server.
	ToolName  string `json:"toolName"`
	MCPServer string `json:"mcpServerName"`
	MCPTool   string `json:"mcpToolName"`
	// Servers are the MCP servers of an event session.mcp_servers_loaded,
	// each with the status of the connection of the CLI.
	Servers []copilotServerStatus `json:"servers"`
	// ErrorType, StatusCode and ErrorCode tell the failure of an event
	// session.error.
	ErrorType  string `json:"errorType"`
	StatusCode int    `json:"statusCode"`
	ErrorCode  string `json:"errorCode"`
}

// copilotServerStatus is a server of the event session.mcp_servers_loaded.
type copilotServerStatus struct {
	Name   string `json:"name"`
	Status string `json:"status"`
}

// copilotStream is what Dagu takes from the events of an attempt of copilot.
type copilotStream struct {
	// text is the content of the last assistant message, and answered
	// reports that the CLI wrote one. unread reports that a line came after
	// it that Dagu could not read, which may have held the final answer.
	text             string
	answered, unread bool
	// toolCalls are the names of the calls, in the order in which they
	// start.
	toolCalls []string
	// connected tells whether the CLI connected each MCP server, by name, in
	// its first report of them. It is nil with no report.
	connected map[string]bool
	// failure is the data of the last event session.error, or nil.
	failure *copilotEventData
	// ended reports the event result, which the CLI writes last.
	ended bool
}

// parseCopilotStream is the Parse of copilot: stdout is the whole stream of
// an attempt. It ignores a line that is not a JSON object. A line over
// maxStreamLine counts as unread, and so does an assistant message that does
// not decode.
func parseCopilotStream(stdout io.Reader, exitCode int) (Transcript, error) {
	stream := &copilotStream{}
	if err := eachLine(stdout, stream.readLine, func() { stream.unread = true }); err != nil {
		return Transcript{}, err
	}
	return Transcript{
		Text:      stream.text,
		Calls:     stream.toolCalls,
		Connected: stream.connected,
		Outcome:   stream.outcome(exitCode),
	}, nil
}

func (s *copilotStream) readLine(line []byte) {
	event, ok := s.decode(line)
	if !ok {
		return
	}
	data := &event.Data
	switch event.Type {
	case copilotMessageEvent:
		s.readMessage(data.Content)
	case copilotToolEvent:
		s.toolCalls = append(s.toolCalls, copilotCallName(data))
	case copilotServersEvent:
		if s.connected == nil {
			s.connected = data.connectedServers()
		}
	case copilotErrorEvent:
		s.failure = data
	case copilotResultEvent:
		s.ended = true
	}
}

// decode decodes a line that is a JSON object and passes over any other
// line. A line that is not valid JSON, or an assistant message that does not
// decode, counts as unread. A field of an unexpected type in another event
// is passed over.
func (s *copilotStream) decode(line []byte) (copilotEvent, bool) {
	line = bytes.TrimSpace(line)
	if len(line) == 0 || line[0] != '{' {
		return copilotEvent{}, false
	}
	var event copilotEvent
	if err := json.Unmarshal(line, &event); err != nil &&
		(!errors.As(err, new(*json.UnmarshalTypeError)) || event.Type == copilotMessageEvent) {
		s.unread = true
		return copilotEvent{}, false
	}
	return event, true
}

// readMessage reads the content of an assistant message. A content that is
// not a string loses the answer, so no earlier message stands in for it.
func (s *copilotStream) readMessage(content json.RawMessage) {
	s.text, s.answered, s.unread = "", false, true
	if len(content) > 0 && content[0] == '"' && json.Unmarshal(content, &s.text) == nil {
		s.answered, s.unread = true, false
	}
}

// connectedServers returns whether the CLI connected each server of an
// event session.mcp_servers_loaded, by name.
func (d *copilotEventData) connectedServers() map[string]bool {
	connected := make(map[string]bool, len(d.Servers))
	for _, server := range d.Servers {
		connected[server.Name] = server.Status == mcpConnectedStatus
	}
	return connected
}

// copilotBuiltinNames are the built-in tools of Spec 090 of the tools of the
// CLI. A model that gets rg in place of grep calls it for search, and
// apply_patch writes and edits. The shell tool of the CLI is bash, or
// powershell on Windows; the CLI refuses a call of it, which still counts.
var copilotBuiltinNames = map[string]string{
	"view": "read", "create": "write", "edit": "edit", copilotPatchTool: "edit",
	"grep": "search", "rg": "search", "glob": "search",
	"bash": "shell", "powershell": "shell",
}

// copilotCallName returns the name in tool_calls of the call of an event
// tool.execution_start: the name that a loopback MCP server gives its tool,
// the built-in tool of Spec 090 of a tool of the CLI, and the name of any
// other tool as the CLI gave it.
func copilotCallName(call *copilotEventData) string {
	if (call.MCPServer == BridgeServer || call.MCPServer == GatewayServer) && call.MCPTool != "" {
		return call.MCPTool
	}
	if name, ok := copilotBuiltinNames[call.ToolName]; ok {
		return name
	}
	return call.ToolName
}

// copilotErrorKinds are the failure kinds of the types of session.error
// that are not of the kind error.
var copilotErrorKinds = map[string]ir.AgentFailureKind{
	"authentication": ir.AgentKindAuthRequired,
	"rate_limit":     ir.AgentKindRateLimited,
}

// outcome classifies an attempt that exited with exitCode (Spec 091,
// "Detection with copilot"). The CLI ends a failed attempt with the event
// session.error after its own retries, and exits with 1.
func (s *copilotStream) outcome(exitCode int) Outcome {
	code := strconv.Itoa(exitCode)
	switch {
	case exitCode != 0 && s.failure != nil:
		return s.failure.outcome(code)
	case exitCode != 0:
		return Outcome{Kind: ir.AgentKindError, Reason: "exit", Detail: "the CLI exited with the code " + code}
	case !s.ended:
		return Outcome{Kind: ir.AgentKindError, Reason: "no_result", Detail: "the CLI wrote no event result"}
	case s.unread:
		return Outcome{Kind: ir.AgentKindError, Reason: "no_result",
			Detail: "the CLI wrote a line after its last assistant message that Dagu could not read"}
	case !s.answered:
		return Outcome{Kind: ir.AgentKindError, Reason: "no_result", Detail: "the CLI wrote no assistant message"}
	default:
		return Outcome{Kind: ir.AgentKindOK}
	}
}

// outcome is the outcome of an attempt that ended with the event
// session.error of d and exited with code.
func (d *copilotEventData) outcome(code string) Outcome {
	detail := fmt.Sprintf("the CLI reported an error of the type %q", d.ErrorType)
	if d.StatusCode != 0 {
		detail += fmt.Sprintf(" with the status %d", d.StatusCode)
	}
	if d.ErrorCode != "" {
		detail += fmt.Sprintf(" and the code %q", d.ErrorCode)
	}
	detail += " and exited with the code " + code
	if kind, ok := copilotErrorKinds[d.ErrorType]; ok {
		return Outcome{Kind: kind, Reason: string(kind), Detail: detail}
	}
	return Outcome{Kind: ir.AgentKindError, Reason: "session_error", Detail: detail}
}

// copilotWatch is the Watch of copilot, which reports its MCP servers in the
// event session.mcp_servers_loaded before its first model request.
func copilotWatch(line []byte) (map[string]bool, bool) {
	var event copilotEvent
	if json.Unmarshal(line, &event) != nil || event.Type != copilotServersEvent {
		return nil, false
	}
	return event.Data.connectedServers(), true
}

// copilotBridgeMissed is the BridgeMissed of copilot. The CLI runs on when
// it cannot connect to an MCP server, so an attempt needs the report of the
// bridge as connected.
func copilotBridgeMissed(t Transcript, _ bool) string {
	return copilotServerMissed(t, BridgeServer, "the tool bridge")
}

// copilotGatewayMissed is the GatewayMissed of copilot, as
// copilotBridgeMissed is for the bridge.
func copilotGatewayMissed(t Transcript, _ bool) string {
	return copilotServerMissed(t, GatewayServer, "the MCP gateway")
}

// copilotServerMissed tells why the CLI of an attempt with transcript t did
// not reach the server, which the text label names, or returns "" when it
// reached it. A failed attempt that wrote no report of its MCP servers keeps
// its own reason: the CLI failed before it tried them.
func copilotServerMissed(t Transcript, server, label string) string {
	if t.Connected == nil && t.Outcome.Kind != ir.AgentKindOK || t.Connected[server] {
		return ""
	}
	return "the CLI did not report " + label + " as connected"
}

// copilotToolCalls is the ToolCalls of copilot, whose stream reports each
// call when it starts.
func copilotToolCalls(t Transcript, _ []Call) []string {
	return t.Calls
}

// copilotUsageReport is the part of the usage file of copilot that Dagu
// reads: the counts of each model of the session.
type copilotUsageReport struct {
	ModelMetrics map[string]struct {
		Requests struct {
			Count int64 `json:"count"`
		} `json:"requests"`
		// InputTokens counts the cache tokens, and OutputTokens the
		// reasoning tokens.
		Usage struct {
			InputTokens      int64 `json:"inputTokens"`
			CacheReadTokens  int64 `json:"cacheReadTokens"`
			CacheWriteTokens int64 `json:"cacheWriteTokens"`
			OutputTokens     int64 `json:"outputTokens"`
			ReasoningTokens  int64 `json:"reasoningTokens"`
		} `json:"usage"`
	} `json:"modelMetrics"`
}

// copilotUsage decodes the usage file of copilot: the sum of the counts of
// the models that the session used.
func copilotUsage(content []byte) (*ir.ModelUsage, error) {
	var report copilotUsageReport
	if err := json.Unmarshal(content, &report); err != nil {
		return nil, err
	}
	if len(report.ModelMetrics) == 0 {
		return nil, nil
	}
	usage := &ir.ModelUsage{}
	for _, metrics := range report.ModelMetrics {
		usage.Add(ir.ModelUsage{
			Calls:             metrics.Requests.Count,
			InputTokens:       metrics.Usage.InputTokens,
			CachedInputTokens: metrics.Usage.CacheReadTokens,
			CacheWriteTokens:  metrics.Usage.CacheWriteTokens,
			OutputTokens:      metrics.Usage.OutputTokens,
			ReasoningTokens:   metrics.Usage.ReasoningTokens,
		})
	}
	return usage, nil
}
