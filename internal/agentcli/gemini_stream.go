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

// The stream of the agent provider gemini (Spec 091, "The provider
// gemini"): `gemini --output-format stream-json` writes one JSON event per
// line.

// geminiEvent is the part of an event of the CLI that Dagu reads.
type geminiEvent struct {
	Type string `json:"type"`
	// Role and Content are those of an event message. The CLI writes the
	// answer of the model in parts, each in a message of the role
	// assistant.
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
	// ToolName names the tool of an event tool_use.
	ToolName string `json:"tool_name"`
	// Message is the text of an event error.
	Message string `json:"message"`
	// Status, Error and Stats are those of the event result, the last one.
	Status string        `json:"status"`
	Error  *geminiError  `json:"error"`
	Stats  *geminiTokens `json:"stats"`
}

// geminiError is the error of an event result.
type geminiError struct {
	Type string `json:"type"`
}

// geminiTokens are the token counts of an event result: the sums of every
// model request of the attempt. InputTokens counts Cached, and OutputTokens
// counts no thinking of the model.
type geminiTokens struct {
	TotalTokens  int64 `json:"total_tokens"`
	InputTokens  int64 `json:"input_tokens"`
	OutputTokens int64 `json:"output_tokens"`
	Cached       int64 `json:"cached"`
}

// geminiStream is what Dagu takes from the events of an attempt of gemini.
type geminiStream struct {
	// text joins the parts of the answer that came after the last event
	// tool_result. unread reports that a line came after that event that
	// Dagu could not read, which may have held a part.
	text   strings.Builder
	unread bool
	// toolCalls are the tools of the events tool_use, as tool_calls names
	// them.
	toolCalls []string
	// lastError is the text of the last event error.
	lastError string
	// result is the event result, or nil when the CLI wrote none.
	result *geminiEvent
}

// The values of the status of the event result.
const (
	geminiSuccess = "success"
	geminiFailed  = "error"
)

// geminiTurnLimit is the type of the error of the event result when the
// attempt reached its turn limit.
const geminiTurnLimit = "FatalTurnLimitedError"

// The exit codes of the CLI after the model API answered 401 and 429: the
// CLI exits with the HTTP status of a failed request modulo 256.
const (
	geminiExitUnauthorized = 401 % 256
	geminiExitRateLimited  = 429 % 256
)

// parseGeminiStream is the Read of gemini: stdout is the whole stream of an
// attempt. It ignores a line that is not a JSON object. A line over
// maxStreamLine, or an object that does not decode and may be a part of the
// answer or the event result, counts as unread.
func parseGeminiStream(stdout io.Reader, exitCode int) (Transcript, error) {
	stream := &geminiStream{}
	if err := eachLine(stdout, stream.readLine, func() { stream.unread = true }); err != nil {
		return Transcript{}, err
	}
	return stream.transcript(exitCode), nil
}

func (s *geminiStream) readLine(line []byte) {
	line = bytes.TrimSpace(line)
	if len(line) == 0 || line[0] != '{' {
		return
	}
	var event geminiEvent
	if err := json.Unmarshal(line, &event); err != nil {
		// A field of an unexpected type in an event other than a message
		// or the result is passed over.
		if !errors.As(err, new(*json.UnmarshalTypeError)) || event.Type == "message" || event.Type == "result" {
			s.unread = true
			return
		}
	}
	switch event.Type {
	case "message":
		if event.Role == "assistant" {
			s.readPart(event.Content)
		}
	case "tool_use":
		s.toolCalls = append(s.toolCalls, geminiToolName(event.ToolName))
	case "tool_result":
		// The answer comes after the results of the tools of the model.
		s.text.Reset()
		s.unread = false
	case "error":
		s.lastError = event.Message
	case "result":
		s.result = &event
	}
}

// readPart adds a part of the answer, whose content must be a string.
func (s *geminiStream) readPart(content json.RawMessage) {
	var part string
	if len(content) == 0 || content[0] != '"' || json.Unmarshal(content, &part) != nil {
		s.unread = true
		return
	}
	s.text.WriteString(part)
}

// transcript returns the transcript of an attempt that exited with
// exitCode. The text result is the answer of the last model turn.
func (s *geminiStream) transcript(exitCode int) Transcript {
	transcript := Transcript{Text: s.text.String(), Calls: s.toolCalls, Outcome: s.outcome(exitCode)}
	if s.result != nil && s.result.Stats != nil && s.result.Stats.TotalTokens > 0 {
		stats := s.result.Stats
		transcript.Usage = &ir.ModelUsage{
			InputTokens:       stats.InputTokens,
			CachedInputTokens: stats.Cached,
			OutputTokens:      stats.OutputTokens,
		}
	}
	return transcript
}

// outcome classifies an attempt that exited with exitCode (Spec 091,
// "Detection with gemini"). The CLI exits with 0 also when the model ended
// a turn with no answer, and tells the failure kind of a failed model
// request only by its exit code.
func (s *geminiStream) outcome(exitCode int) Outcome {
	code := strconv.Itoa(exitCode)
	result := s.result
	switch {
	case result == nil && exitCode != 0:
		return Outcome{Kind: ir.AgentKindError, Reason: "exit",
			Detail: "the CLI exited with the code " + code + " and wrote no result"}
	case result == nil:
		return Outcome{Kind: ir.AgentKindError, Reason: "no_result", Detail: "the CLI wrote no result"}
	case result.Status == geminiSuccess && exitCode != 0:
		return Outcome{Kind: ir.AgentKindError, Reason: "exit",
			Detail: "the CLI reported success and exited with the code " + code}
	case result.Status == geminiSuccess && s.unread:
		return Outcome{Kind: ir.AgentKindError, Reason: "no_result",
			Detail: "the CLI wrote a line of its answer that Dagu could not read"}
	case result.Status == geminiSuccess:
		return Outcome{Kind: ir.AgentKindOK}
	case result.Status == geminiFailed && result.Error == nil && exitCode == 0:
		detail := "the model ended a turn with no answer"
		if s.lastError != "" {
			detail += ": " + s.lastError
		}
		return Outcome{Kind: ir.AgentKindError, Reason: "turn_failed", Detail: detail}
	case result.Error != nil && result.Error.Type == geminiTurnLimit:
		return Outcome{Kind: ir.AgentKindError, Reason: "max_tool_iterations",
			Detail: "the CLI reached max_tool_iterations before an answer"}
	case result.Status == geminiFailed && exitCode == geminiExitUnauthorized:
		return Outcome{Kind: ir.AgentKindAuthRequired, Reason: string(ir.AgentKindAuthRequired),
			Detail: "the CLI ended with " + string(ir.AgentKindAuthRequired)}
	case result.Status == geminiFailed && exitCode == geminiExitRateLimited:
		return Outcome{Kind: ir.AgentKindRateLimited, Reason: string(ir.AgentKindRateLimited),
			Detail: "the CLI ended with " + string(ir.AgentKindRateLimited)}
	default:
		return Outcome{Kind: ir.AgentKindError, Reason: "exit",
			Detail: "the CLI reported the status " + strconv.Quote(result.Status) + " and exited with the code " + code}
	}
}

// geminiToolName returns the name in tool_calls of a call of the tool that
// the CLI names name: a tool of a loopback MCP server by its name there,
// and a built-in tool by its tool of Spec 090.
func geminiToolName(name string) string {
	for _, server := range []string{BridgeServer, GatewayServer} {
		if tool, ok := strings.CutPrefix(name, geminiToolPrefix(server)); ok && tool != "" {
			return tool
		}
	}
	if builtin, ok := geminiCallNames[name]; ok {
		return builtin
	}
	return name
}

// geminiToolCalls is the ToolCalls of gemini, whose stream lists each call
// of the model.
func geminiToolCalls(t Transcript, _ []Call) []string {
	return t.Calls
}

// geminiBridgeMissed is the BridgeMissed of gemini. The CLI connects to its
// MCP servers before its first model request, and runs on without a server
// that it cannot reach or that refuses its secret, with no event about it,
// so the bridge decides: an attempt missed it when the bridge got no
// request with the secret.
func geminiBridgeMissed(_ Transcript, reached bool) string {
	if reached {
		return ""
	}
	return "the CLI sent no request with the secret of the attempt to the tool bridge"
}

// geminiGatewayMissed is the GatewayMissed of gemini, which the gateway
// decides as the bridge decides geminiBridgeMissed.
func geminiGatewayMissed(_ Transcript, reached bool) string {
	if reached {
		return ""
	}
	return "the CLI sent no request with the secret of the attempt to the MCP gateway"
}
