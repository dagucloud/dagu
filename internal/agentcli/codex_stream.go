// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// The stream of the agent provider codex (Spec 091, "The provider codex"):
// `codex exec --json` writes one JSON event per line.

// codexBridgeMissed is the BridgeMissed of codex. Its stream tells nothing
// of the bridge, and a failed start writes no event, so the bridge decides:
// a failed attempt missed it when the bridge got no request with the secret.
// A successful attempt needs no call of a tool, so it stays a success.
func codexBridgeMissed(t Transcript, reached bool) string {
	if t.Outcome.Kind == ir.AgentKindOK || reached {
		return ""
	}
	return "the CLI sent no request with the secret of the attempt to the tool bridge"
}

// codexToolCalls is the ToolCalls of codex. The calls that the bridge
// admitted are the source of the calls of its tools, since the CLI can drop
// an event.
func codexToolCalls(t Transcript, calls []Call) []string {
	var bridged []string
	for _, call := range calls {
		if call.Server == BridgeServer {
			bridged = append(bridged, call.Tool)
		}
	}
	return mergeCodexCalls(t.Calls, bridged)
}

// mergeCodexCalls merges items, the MCP tool calls of the stream as
// <server>/<tool> in the order in which they start, with calls, the tool
// names of the calls that the bridge admitted in their order. An item of the
// server of the bridge stands for the next call of its name that the bridge
// admitted, which comes after each earlier call of the bridge that no item
// named. Every other item, such as a tool of the CLI itself, whose names no
// tool of the bridge takes, or a call that never reached the bridge, stays
// <server>/<tool>, which no tool of the bridge is named.
func mergeCodexCalls(items, calls []string) []string {
	merged := make([]string, 0, len(items)+len(calls))
	next := 0
	for _, item := range items {
		if server, name, _ := strings.Cut(item, "/"); server == BridgeServer {
			if at := slices.Index(calls[next:], name); at >= 0 {
				merged = append(merged, calls[next:next+at+1]...)
				next += at + 1
				continue
			}
		}
		merged = append(merged, item)
	}
	return append(merged, calls[next:]...)
}

// codexEvent is the part of an event of `codex exec --json` that Dagu reads.
type codexEvent struct {
	Type string `json:"type"`
	Item struct {
		ID   string `json:"id"`
		Type string `json:"type"`
		// Text is the text of an item agent_message, which must be a string.
		Text json.RawMessage `json:"text"`
		// Server and Tool name the server and the tool of an item
		// mcp_tool_call.
		Server string `json:"server"`
		Tool   string `json:"tool"`
	} `json:"item"`
	// Usage is the usage of the event turn.completed.
	Usage *codexUsage `json:"usage"`
}

// codexUsage is the token usage of a turn of codex.
type codexUsage struct {
	InputTokens           int64 `json:"input_tokens"`
	CachedInputTokens     int64 `json:"cached_input_tokens"`
	CacheWriteInputTokens int64 `json:"cache_write_input_tokens"`
	OutputTokens          int64 `json:"output_tokens"`
	ReasoningOutputTokens int64 `json:"reasoning_output_tokens"`
}

// codexStream is what Dagu takes from the events of an attempt of codex.
type codexStream struct {
	// text is the text of the last agent message, and answered reports
	// that the CLI wrote one. unread reports that a line came after it that
	// Dagu could not read, which may have held the final answer.
	text             string
	answered, unread bool
	// invalidText is the raw JSON string of the last agent message when it
	// is not valid UTF-8, which the decode of text replaced.
	invalidText json.RawMessage
	// toolCalls are the items mcp_tool_call as <server>/<tool>, in the order
	// in which they start, and calls the IDs of those items.
	toolCalls []string
	calls     map[string]bool
	// completed and failed report the events turn.completed and
	// turn.failed.
	completed, failed bool
	// usage sums the usage of each turn.completed, and turns counts them.
	usage codexUsage
	turns int64
}

// parseCodexStream is the Parse of codex: stdout is the whole stream of an
// attempt. It ignores a line that is not a JSON object. A line over
// maxStreamLine or an object that does not decode counts as unread.
func parseCodexStream(stdout io.Reader, exitCode int) (Transcript, error) {
	stream := &codexStream{calls: map[string]bool{}}
	if err := eachLine(stdout, stream.readLine, func() { stream.unread = true }); err != nil {
		return Transcript{}, err
	}
	return stream.transcript(exitCode), nil
}

func (s *codexStream) readLine(line []byte) {
	line = bytes.TrimSpace(line)
	if len(line) == 0 || line[0] != '{' {
		return
	}
	var event codexEvent
	if err := json.Unmarshal(line, &event); err != nil {
		// A completed item that does not decode may be the final answer. A
		// field of an unexpected type in another event is passed over.
		if !errors.As(err, new(*json.UnmarshalTypeError)) || event.Type == "item.completed" {
			s.unread = true
			return
		}
	}
	switch event.Type {
	case "item.started", "item.completed":
		s.readItem(&event)
	case "turn.completed":
		s.completed = true
		if event.Usage != nil {
			s.turns++
			s.usage.add(*event.Usage)
		}
	case "turn.failed":
		s.failed = true
	}
}

// readItem reads an item of the stream: the text of a completed agent
// message, and each MCP tool call once, when it starts or, with no start,
// when it completes.
func (s *codexStream) readItem(event *codexEvent) {
	item := &event.Item
	switch item.Type {
	case "agent_message":
		if event.Type != "item.completed" {
			return
		}
		// A text that is not a string loses the answer, so no earlier
		// message stands in for it.
		s.text, s.answered, s.unread, s.invalidText = "", false, true, nil
		if err := json.Unmarshal(item.Text, &s.text); err == nil && len(item.Text) > 0 && item.Text[0] == '"' {
			s.answered, s.unread = true, false
			if !utf8.Valid(item.Text) {
				s.invalidText = item.Text
			}
		}
	case "mcp_tool_call":
		if item.ID == "" || !s.calls[item.ID] {
			s.calls[item.ID] = true
			s.toolCalls = append(s.toolCalls, item.Server+"/"+item.Tool)
		}
	}
}

func (u *codexUsage) add(other codexUsage) {
	u.InputTokens += other.InputTokens
	u.CachedInputTokens += other.CachedInputTokens
	u.CacheWriteInputTokens += other.CacheWriteInputTokens
	u.OutputTokens += other.OutputTokens
	u.ReasoningOutputTokens += other.ReasoningOutputTokens
}

// transcript returns the transcript of an attempt that exited with
// exitCode. The text result is the last agent message, and so is the typed
// result: the CLI asks the model for that message in the output schema of
// the attempt.
func (s *codexStream) transcript(exitCode int) Transcript {
	transcript := Transcript{Calls: s.toolCalls, Text: s.text, Outcome: s.outcome(exitCode)}
	if s.answered {
		// The check of the typed result reads the message as claude's raw
		// value: JSON whitespace around null is no result, and a text that
		// is not valid UTF-8 reaches the check with its bytes.
		transcript.Structured = json.RawMessage(strings.Trim(s.text, " \t\r\n"))
		if s.invalidText != nil {
			transcript.Structured = s.invalidText
		}
	}
	if s.turns > 0 {
		transcript.Usage = &ir.ModelUsage{
			Calls:             s.turns,
			InputTokens:       s.usage.InputTokens,
			CachedInputTokens: s.usage.CachedInputTokens,
			CacheWriteTokens:  s.usage.CacheWriteInputTokens,
			OutputTokens:      s.usage.OutputTokens,
			ReasoningTokens:   s.usage.ReasoningOutputTokens,
		}
	}
	return transcript
}

// outcome classifies an attempt that exited with exitCode (Spec 091,
// "Detection with codex"). The CLI tells no failure kind, so a failure is
// of the kind error until the relay of the attempt gives one. The CLI exits
// with 0 also when it wrote no agent message.
func (s *codexStream) outcome(exitCode int) Outcome {
	code := strconv.Itoa(exitCode)
	switch {
	case s.failed:
		return Outcome{Kind: ir.AgentKindError, Reason: "turn_failed",
			Detail: "the CLI reported turn.failed and exited with the code " + code}
	case exitCode != 0:
		return Outcome{Kind: ir.AgentKindError, Reason: "exit",
			Detail: "the CLI exited with the code " + code}
	case !s.completed:
		return Outcome{Kind: ir.AgentKindError, Reason: "no_result", Detail: "the CLI completed no turn"}
	case s.unread:
		return Outcome{Kind: ir.AgentKindError, Reason: "no_result",
			Detail: "the CLI wrote a line after its last agent message that Dagu could not read"}
	case !s.answered:
		return Outcome{Kind: ir.AgentKindError, Reason: "no_result", Detail: "the CLI wrote no agent message"}
	default:
		return Outcome{Kind: ir.AgentKindOK}
	}
}
