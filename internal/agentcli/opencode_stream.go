// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// The stream of the agent provider opencode (Spec 091, "The provider
// opencode"): `opencode run --format json` writes one JSON event per line.
// Each step of the agent, one model request, is an assistant message of its
// own.

// openCodeEvent is the part of an event of the stream that Dagu reads.
type openCodeEvent struct {
	Type string `json:"type"`
	Part struct {
		MessageID string `json:"messageID"`
		// Text is the text of an event text, which must be a string.
		Text string `json:"text"`
		// Tool names the tool of an event tool_use.
		Tool string `json:"tool"`
		// Tokens is the usage of the step of an event step_finish.
		Tokens *openCodeTokens `json:"tokens"`
	} `json:"part"`
	// Error is the error of an event error, which ends the run.
	Error openCodeError `json:"error"`
}

// openCodeTokens is the token usage of a step of opencode. Input counts no
// cached token, and Output no reasoning token.
type openCodeTokens struct {
	Input     int64 `json:"input"`
	Output    int64 `json:"output"`
	Reasoning int64 `json:"reasoning"`
	Cache     struct {
		Read  int64 `json:"read"`
		Write int64 `json:"write"`
	} `json:"cache"`
}

// openCodeError is the error of an event error, such as provider.auth.
type openCodeError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

// openCodeStream is what Dagu takes from the events of an attempt of
// opencode.
type openCodeStream struct {
	// message is the ID of the last assistant message, and text the text of
	// its events text, in order. answered reports such an event. lost
	// reports a line since the message started that Dagu could not read,
	// which may have held text of it.
	message        string
	text           strings.Builder
	answered, lost bool
	// toolCalls are the names of the events tool_use, normalized, in order.
	toolCalls []string
	// failure is the last event error.
	failure *openCodeError
	// usage sums the usage of each event step_finish, and steps counts them.
	usage openCodeTokens
	steps int64
}

// parseOpenCodeStream is the Parse of opencode: stdout is the whole stream
// of an attempt. It ignores a line that is not a JSON object.
func parseOpenCodeStream(stdout io.Reader, exitCode int) (Transcript, error) {
	stream := &openCodeStream{}
	if err := eachLine(stdout, stream.readLine, func() { stream.lost = true }); err != nil {
		return Transcript{}, err
	}
	return stream.transcript(exitCode), nil
}

func (s *openCodeStream) readLine(line []byte) {
	line = bytes.TrimSpace(line)
	if len(line) == 0 || line[0] != '{' {
		return
	}
	var event openCodeEvent
	if err := json.Unmarshal(line, &event); err != nil {
		// A text that does not decode may be the final answer. A field of an
		// unexpected type in another event is passed over.
		if !errors.As(err, new(*json.UnmarshalTypeError)) || event.Type == "text" {
			s.lost = true
			return
		}
	}
	switch event.Type {
	case "step_start":
		s.enter(event.Part.MessageID)
	case "text":
		s.enter(event.Part.MessageID)
		s.text.WriteString(event.Part.Text)
		s.answered = true
	case "tool_use":
		s.toolCalls = append(s.toolCalls, openCodeToolName(event.Part.Tool))
	case "step_finish":
		if tokens := event.Part.Tokens; tokens != nil {
			s.steps++
			s.usage.add(*tokens)
		}
	case "error":
		s.failure = &event.Error
	}
}

// enter makes message the last assistant message. A new message starts
// with no text.
func (s *openCodeStream) enter(message string) {
	if message == s.message {
		return
	}
	s.message = message
	s.text.Reset()
	s.answered, s.lost = false, false
}

func (t *openCodeTokens) add(other openCodeTokens) {
	t.Input += other.Input
	t.Output += other.Output
	t.Reasoning += other.Reasoning
	t.Cache.Read += other.Cache.Read
	t.Cache.Write += other.Cache.Write
}

// transcript returns the transcript of an attempt that exited with
// exitCode. The text result is the text of the last assistant message.
func (s *openCodeStream) transcript(exitCode int) Transcript {
	transcript := Transcript{Text: s.text.String(), Calls: s.toolCalls, Outcome: s.outcome(exitCode)}
	if s.steps > 0 {
		transcript.Usage = &ir.ModelUsage{
			Calls:             s.steps,
			InputTokens:       s.usage.Input + s.usage.Cache.Read + s.usage.Cache.Write,
			CachedInputTokens: s.usage.Cache.Read,
			CacheWriteTokens:  s.usage.Cache.Write,
			OutputTokens:      s.usage.Output + s.usage.Reasoning,
			ReasoningTokens:   s.usage.Reasoning,
		}
	}
	return transcript
}

// outcome classifies an attempt that exited with exitCode (Spec 091,
// "Detection with opencode"). The CLI exits with 0 also when its agent ran
// out of steps or wrote no text.
func (s *openCodeStream) outcome(exitCode int) Outcome {
	code := strconv.Itoa(exitCode)
	switch {
	case exitCode != 0 && s.failure != nil:
		detail := "the CLI reported the error " + s.failure.Type + " (" + s.failure.Message + ") and exited with the code " + code
		switch s.failure.Type {
		case "provider.auth":
			return Outcome{Kind: ir.AgentKindAuthRequired, Reason: string(ir.AgentKindAuthRequired), Detail: detail}
		case "provider.rate-limit":
			return Outcome{Kind: ir.AgentKindRateLimited, Reason: string(ir.AgentKindRateLimited), Detail: detail}
		}
		return Outcome{Kind: ir.AgentKindError, Reason: reasonExit, Detail: detail}
	case exitCode != 0:
		return Outcome{Kind: ir.AgentKindError, Reason: reasonExit, Detail: "the CLI exited with the code " + code}
	case s.lost:
		return Outcome{Kind: ir.AgentKindError, Reason: "no_result",
			Detail: "the CLI wrote a line of its last message that Dagu could not read"}
	case !s.answered:
		return Outcome{Kind: ir.AgentKindError, Reason: "no_result", Detail: "the CLI wrote no text in its last message"}
	default:
		return Outcome{Kind: ir.AgentKindOK}
	}
}

// openCodeToolName returns the name of a tool of opencode as the output
// tool_calls lists it (Spec 091, "Stream of opencode").
func openCodeToolName(name string) string {
	for _, server := range []string{BridgeServer, GatewayServer} {
		if tool, ok := strings.CutPrefix(name, openCodeToolPrefix(server)); ok && tool != "" {
			return tool
		}
	}
	if name == "grep" || name == "glob" {
		return "search"
	}
	return name
}

// openCodeToolCalls is the ToolCalls of opencode, whose stream lists each
// call that the agent made once it ends, a call that the CLI refused
// included.
func openCodeToolCalls(t Transcript, _ []Call) []string {
	return t.Calls
}

// openCodeBridgeMissed is the BridgeMissed of opencode. The CLI lists the
// tools of its MCP servers before its first model request, and one that it
// cannot reach leaves no event and no exit code, so the bridge decides.
func openCodeBridgeMissed(_ Transcript, reached bool) string {
	if reached {
		return ""
	}
	return "the CLI sent no request with the secret of the attempt to the tool bridge"
}

// openCodeGatewayMissed is the GatewayMissed of opencode, which the gateway
// decides as the bridge decides BridgeMissed.
func openCodeGatewayMissed(_ Transcript, reached bool) string {
	if reached {
		return ""
	}
	return "the CLI sent no request with the secret of the attempt to the MCP gateway"
}

// openCodeCompactionPrompts start the last text of a request with which
// opencode asks the model to summarize the conversation, to compact it.
var openCodeCompactionPrompts = []string{
	"You MUST summarize the conversation above into a structured summary",
	"Update the existing checkpoint in the conversation above into one consolidated summary.",
	"The previous response did not fill in the required summary template.",
}

// openCodeTurnRequest is the IsTurn of opencode, for a request in
// anthropic-messages or openai-chat. opencode compacts the conversation with
// a request whose last message is a user message that ends with a text that
// starts with one of openCodeCompactionPrompts, below the conversation, which
// the CLI writes as an earlier message. The first request of an attempt has
// the prompt as its only message besides the system text, so it counts
// whatever the prompt says. The CLI makes no request for a title, since the
// session has one. Every other request counts as a turn, one that Dagu cannot
// read included, so no request escapes the limit.
func openCodeTurnRequest(_ http.Header, body []byte) bool {
	var request struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if json.Unmarshal(body, &request) != nil {
		return true
	}
	// openai-chat sends the system text as a message.
	var conversation int
	for _, message := range request.Messages {
		if message.Role != "system" {
			conversation++
		}
	}
	if conversation < 2 {
		return true
	}
	last := request.Messages[len(request.Messages)-1]
	text, ok := openCodeLastText(last.Content)
	return last.Role != "user" || !ok ||
		!slices.ContainsFunc(openCodeCompactionPrompts, func(prompt string) bool { return strings.HasPrefix(text, prompt) })
}

// openCodeLastText returns the text of content, the content of a message:
// a string, or a list of parts whose last part is a text.
func openCodeLastText(content json.RawMessage) (string, bool) {
	var text string
	if json.Unmarshal(content, &text) == nil {
		return text, true
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(content, &parts) != nil || len(parts) == 0 {
		return "", false
	}
	last := parts[len(parts)-1]
	return last.Text, last.Type == "text"
}
