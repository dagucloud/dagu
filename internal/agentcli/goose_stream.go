// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"bytes"
	"encoding/json"
	"io"
	"strconv"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// The stream of `goose run --output-format stream-json` (Spec 091, "Stream
// of goose"): an event message for each message of the session, in parts
// for a text that the model streams, then complete, with the token counts
// of the session, or error when the run failed. goose also writes a banner
// and warnings to stdout, which are not JSON.

// gooseFinalOutputTool is the tool through which the model returns the
// structured result of a recipe with a response schema.
const gooseFinalOutputTool = "final_output"

// gooseEvent is one event of the stream.
type gooseEvent struct {
	Type string `json:"type"`
}

// gooseMessageEvent is the event message.
type gooseMessageEvent struct {
	Message gooseMessage `json:"message"`
}

// gooseCompleteEvent is the event complete. InputTokens counts the cached
// input tokens too.
type gooseCompleteEvent struct {
	InputTokens           int64 `json:"input_tokens"`
	OutputTokens          int64 `json:"output_tokens"`
	CacheReadInputTokens  int64 `json:"cache_read_input_tokens"`
	CacheWriteInputTokens int64 `json:"cache_write_input_tokens"`
}

// gooseMessage is a message of the session, or a part of one: the parts of a
// message share its ID.
type gooseMessage struct {
	ID       string         `json:"id"`
	Role     string         `json:"role"`
	Content  []gooseContent `json:"content"`
	Metadata struct {
		// Inference is set on a message that a model request answered.
		Inference json.RawMessage `json:"inference"`
	} `json:"metadata"`
}

// gooseContent is a block of a message: a text, a tool request, a tool
// response, an error, or another block that Dagu does not read.
type gooseContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
	// ID is the ID of the call of a tool request or a tool response.
	ID string `json:"id"`
	// ToolCall is the call of a tool request, which has no name when goose
	// could not read the call of the model.
	ToolCall struct {
		Status string `json:"status"`
		Value  struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		} `json:"value"`
	} `json:"toolCall"`
	// ToolResult is the result of a tool response.
	ToolResult struct {
		Status string `json:"status"`
		Value  struct {
			IsError bool `json:"isError"`
		} `json:"value"`
	} `json:"toolResult"`
	// Kind is the kind of an error.
	Kind string `json:"kind"`
}

// gooseStream is what Dagu takes from the events of an attempt of goose.
type gooseStream struct {
	// answerID is the ID of the last message with a text or a tool request,
	// and text the text of that message. answered reports that it has a
	// text, and unread that a line that Dagu could not read came after its
	// start, which may have held a part of it or a later answer.
	answerID         string
	text             strings.Builder
	answered, unread bool
	// toolCalls are the names of the tool requests, as tool_calls lists them.
	toolCalls []string
	// finalOutputs hold the arguments of each request of final_output that
	// has no response yet, by the ID of its call, and structured the
	// arguments of the last one that goose accepted.
	finalOutputs map[string]json.RawMessage
	structured   json.RawMessage
	// errorKind is the kind of the error of the last message, or "".
	errorKind string
	// failed and completed report the events error and complete.
	failed, completed bool
	// responses holds the IDs of the messages that model requests answered,
	// and usage is the event complete, or nil when the CLI wrote none that
	// Dagu could read.
	responses map[string]bool
	usage     *gooseCompleteEvent
}

// parseGooseStream is the Parse of goose: stdout is the whole stream of an
// attempt. It ignores a line that is not a JSON object. A line over
// maxStreamLine, or an object that does not decode, counts as unread.
func parseGooseStream(stdout io.Reader, exitCode int) (Transcript, error) {
	stream := &gooseStream{finalOutputs: map[string]json.RawMessage{}, responses: map[string]bool{}}
	if err := eachLine(stdout, stream.readLine, func() { stream.unread = true }); err != nil {
		return Transcript{}, err
	}
	return stream.transcript(exitCode), nil
}

func (s *gooseStream) readLine(line []byte) {
	line = bytes.TrimSpace(line)
	if len(line) == 0 || line[0] != '{' {
		return
	}
	var event gooseEvent
	if json.Unmarshal(line, &event) != nil {
		s.unread = true
		return
	}
	switch event.Type {
	case "message":
		var message gooseMessageEvent
		if json.Unmarshal(line, &message) != nil {
			s.unread = true
			return
		}
		s.readMessage(&message.Message)
	case "complete":
		s.completed = true
		var usage gooseCompleteEvent
		if json.Unmarshal(line, &usage) == nil {
			s.usage = &usage
		}
	case "error":
		s.failed = true
	}
}

// readMessage reads a message: the text of the answer of the model, its tool
// requests, the responses of final_output, and the kind of an error.
func (s *gooseStream) readMessage(message *gooseMessage) {
	if message.Role == "assistant" && len(message.Metadata.Inference) > 0 && string(message.Metadata.Inference) != "null" {
		s.responses[message.ID] = true
	}
	s.errorKind = ""
	for i := range message.Content {
		content := &message.Content[i]
		switch content.Type {
		case "text", "toolRequest":
			if message.Role != "assistant" {
				continue
			}
			if message.ID != s.answerID {
				s.answerID, s.answered, s.unread = message.ID, false, false
				s.text.Reset()
			}
			if content.Type == "text" {
				s.text.WriteString(content.Text)
				s.answered = true
			} else {
				s.readToolRequest(content)
			}
		case "toolResponse":
			s.readToolResponse(content)
		case "error":
			s.errorKind = content.Kind
		}
	}
}

// readToolRequest adds the name of a tool request to the tool calls, and
// keeps the arguments of a request of final_output. A request whose call
// goose could not read names no tool.
func (s *gooseStream) readToolRequest(content *gooseContent) {
	name := content.ToolCall.Value.Name
	switch {
	case content.ToolCall.Status != "success" || name == "":
	case name == gooseFinalOutputTool:
		s.finalOutputs[content.ID] = content.ToolCall.Value.Arguments
	default:
		s.toolCalls = append(s.toolCalls, gooseToolName(name))
	}
}

// readToolResponse takes the arguments of a request of final_output as the
// structured result once goose accepts them: goose checks them against the
// schema and refuses a value that does not match it.
func (s *gooseStream) readToolResponse(content *gooseContent) {
	arguments, ok := s.finalOutputs[content.ID]
	if !ok {
		return
	}
	delete(s.finalOutputs, content.ID)
	if content.ToolResult.Status == "success" && !content.ToolResult.Value.IsError {
		s.structured = arguments
	}
}

// gooseToolName returns the name of a tool request as the output tool_calls
// lists it (Spec 091, "Typed result"). The built-in tools of goose carry
// the names of Spec 090.
func gooseToolName(name string) string {
	for _, server := range []string{BridgeServer, GatewayServer} {
		if tool, ok := strings.CutPrefix(name, gooseToolPrefix(server)); ok && tool != "" {
			return tool
		}
	}
	return name
}

// transcript returns the transcript of an attempt that exited with exitCode.
func (s *gooseStream) transcript(exitCode int) Transcript {
	transcript := Transcript{
		Text:       s.text.String(),
		Structured: s.structured,
		Calls:      s.toolCalls,
		Outcome:    s.outcome(exitCode),
	}
	if s.usage != nil {
		transcript.Usage = &ir.ModelUsage{
			Calls:             int64(len(s.responses)),
			InputTokens:       s.usage.InputTokens,
			CachedInputTokens: s.usage.CacheReadInputTokens,
			CacheWriteTokens:  s.usage.CacheWriteInputTokens,
			OutputTokens:      s.usage.OutputTokens,
		}
	}
	return transcript
}

// outcome classifies an attempt that exited with exitCode (Spec 091,
// "Detection with goose"). The kind of the error of the last message tells
// a failed run that a key was refused or that the limit of turns ended it.
func (s *gooseStream) outcome(exitCode int) Outcome {
	code := strconv.Itoa(exitCode)
	switch {
	case s.failed && s.errorKind == "authentication":
		return Outcome{Kind: ir.AgentKindAuthRequired, Reason: string(ir.AgentKindAuthRequired),
			Detail: "the CLI ended with an authentication error"}
	case s.failed && s.errorKind == "resourceExhausted":
		return Outcome{Kind: ir.AgentKindError, Reason: "max_tool_iterations",
			Detail: "the CLI reached max_tool_iterations before an answer"}
	case s.failed && s.errorKind != "":
		return Outcome{Kind: ir.AgentKindError, Reason: "turn_failed",
			Detail: "the CLI ended with an error of the kind " + s.errorKind + " and exited with the code " + code}
	case s.failed:
		return Outcome{Kind: ir.AgentKindError, Reason: "turn_failed",
			Detail: "the CLI wrote the event error and exited with the code " + code}
	case exitCode != 0:
		return Outcome{Kind: ir.AgentKindError, Reason: reasonExit, Detail: "the CLI exited with the code " + code}
	case !s.completed:
		return Outcome{Kind: ir.AgentKindError, Reason: "no_result", Detail: "the CLI wrote no event complete"}
	case s.unread:
		return Outcome{Kind: ir.AgentKindError, Reason: "no_result",
			Detail: "the CLI wrote a line after the start of its last answer that Dagu could not read"}
	case !s.answered:
		return Outcome{Kind: ir.AgentKindError, Reason: "no_result", Detail: "the CLI wrote no answer"}
	default:
		return Outcome{Kind: ir.AgentKindOK}
	}
}
