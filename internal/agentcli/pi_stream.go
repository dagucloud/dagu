// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// The stream of the agent provider pi (Spec 091, "The provider pi"):
// `pi --mode json` writes one JSON event per line.

// piEvent is the part of an event of `pi --mode json` that Dagu reads.
type piEvent struct {
	Type string `json:"type"`
	// Message is the message of an event message_end.
	Message json.RawMessage `json:"message"`
	// ToolName names the tool of an event tool_execution_start.
	ToolName string `json:"toolName"`
}

// piMessage is the part of a message of pi that Dagu reads.
type piMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
	// StopReason tells how the model request of an assistant message
	// ended: stop for an answer, and toolUse, length, error, or aborted
	// otherwise.
	StopReason string   `json:"stopReason"`
	Usage      *piUsage `json:"usage"`
}

// piContent is a part of the content of an assistant message.
type piContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// piUsage is the token usage of the model request of an assistant message.
// Input counts neither CacheRead nor CacheWrite, and Output counts
// Reasoning.
type piUsage struct {
	Input      int64 `json:"input"`
	Output     int64 `json:"output"`
	CacheRead  int64 `json:"cacheRead"`
	CacheWrite int64 `json:"cacheWrite"`
	Reasoning  int64 `json:"reasoning"`
}

// piStream is what Dagu takes from the events of an attempt of pi.
type piStream struct {
	// text and stopReason are those of the last assistant message, and
	// answered reports that the CLI wrote one. unread reports that a line
	// came after it that Dagu could not read, which may have held the last
	// assistant message.
	text, stopReason string
	answered, unread bool
	// toolCalls are the tools of the events tool_execution_start, as pi
	// names them.
	toolCalls []string
	// usage sums the usage of each assistant message, and requests counts
	// them.
	usage    piUsage
	requests int64
}

// piAnswerStop is the stop reason of an assistant message that answers.
const piAnswerStop = "stop"

// parsePiStream is the Read of pi: stdout is the whole stream of an
// attempt. It ignores a line that is not a JSON object. A line over
// maxStreamLine, or an object that does not decode and may be an assistant
// message, counts as unread.
func parsePiStream(stdout io.Reader, exitCode int) (Transcript, error) {
	stream := &piStream{}
	if err := eachLine(stdout, stream.readLine, func() { stream.unread = true }); err != nil {
		return Transcript{}, err
	}
	return stream.transcript(exitCode), nil
}

func (s *piStream) readLine(line []byte) {
	line = bytes.TrimSpace(line)
	if len(line) == 0 || line[0] != '{' {
		return
	}
	var event piEvent
	if err := json.Unmarshal(line, &event); err != nil {
		// A field of an unexpected type in an event other than message_end
		// is passed over.
		if !errors.As(err, new(*json.UnmarshalTypeError)) || event.Type == "message_end" {
			s.unread = true
			return
		}
	}
	switch event.Type {
	case "message_end":
		s.readMessage(event.Message)
	case "tool_execution_start":
		s.toolCalls = append(s.toolCalls, event.ToolName)
	}
}

// readMessage reads the usage and the text of an assistant message. A
// message whose text does not decode loses the answer, so no earlier
// message stands in for it.
func (s *piStream) readMessage(raw json.RawMessage) {
	var message piMessage
	if err := json.Unmarshal(raw, &message); err != nil {
		s.unread = true
		return
	}
	if message.Role != "assistant" {
		return
	}
	s.requests++
	if u := message.Usage; u != nil {
		s.usage.Input += u.Input
		s.usage.Output += u.Output
		s.usage.CacheRead += u.CacheRead
		s.usage.CacheWrite += u.CacheWrite
		s.usage.Reasoning += u.Reasoning
	}
	s.text, s.stopReason, s.answered, s.unread = "", "", false, true
	var content []piContent
	if err := json.Unmarshal(message.Content, &content); err != nil {
		return
	}
	var texts []string
	for _, part := range content {
		if part.Type == "text" {
			texts = append(texts, part.Text)
		}
	}
	// pi prints each text part of the answer on its own line.
	s.text, s.stopReason, s.answered, s.unread = strings.Join(texts, "\n"), message.StopReason, true, false
}

// transcript returns the transcript of an attempt that exited with
// exitCode. The text result is the text of the last assistant message.
func (s *piStream) transcript(exitCode int) Transcript {
	transcript := Transcript{Text: s.text, Calls: s.toolCalls, Outcome: s.outcome(exitCode)}
	if s.requests > 0 {
		transcript.Usage = &ir.ModelUsage{
			Calls:             s.requests,
			InputTokens:       s.usage.Input + s.usage.CacheRead + s.usage.CacheWrite,
			CachedInputTokens: s.usage.CacheRead,
			CacheWriteTokens:  s.usage.CacheWrite,
			OutputTokens:      s.usage.Output,
			ReasoningTokens:   s.usage.Reasoning,
		}
	}
	return transcript
}

// outcome classifies an attempt that exited with exitCode (Spec 091,
// "Detection with pi"). pi exits with 0 also when its last model request
// failed, and tells no failure kind, so a failure is of the kind error
// until the relay of the attempt gives one.
func (s *piStream) outcome(exitCode int) Outcome {
	code := strconv.Itoa(exitCode)
	switch {
	case s.unread:
		return Outcome{Kind: ir.AgentKindError, Reason: "no_result",
			Detail: "the CLI wrote a line after its last assistant message that Dagu could not read"}
	case !s.answered && exitCode != 0:
		return Outcome{Kind: ir.AgentKindError, Reason: "exit",
			Detail: "the CLI exited with the code " + code + " and wrote no assistant message"}
	case !s.answered:
		return Outcome{Kind: ir.AgentKindError, Reason: "no_result", Detail: "the CLI wrote no assistant message"}
	case s.stopReason != piAnswerStop:
		return Outcome{Kind: ir.AgentKindError, Reason: "turn_failed",
			Detail: "the last assistant message of the CLI ended with the stop reason " + strconv.Quote(s.stopReason)}
	case exitCode != 0:
		return Outcome{Kind: ir.AgentKindError, Reason: "exit", Detail: "the CLI exited with the code " + code}
	default:
		return Outcome{Kind: ir.AgentKindOK}
	}
}

// piTurnRequest is the IsTurn of pi, which marks no request: each model
// request counts as a turn, a compaction of the history included.
func piTurnRequest(http.Header, []byte) bool {
	return true
}

// piBridgeMissed is the BridgeMissed of pi. pi connects to its MCP servers
// before its first model request, and runs on without a server that it
// cannot reach and with no event about it, so the bridge decides: an
// attempt missed it when the bridge got no request with the secret.
func piBridgeMissed(_ Transcript, reached bool) string {
	if reached {
		return ""
	}
	return "the CLI sent no request with the secret of the attempt to the tool bridge"
}

// piGatewayMissed is the GatewayMissed of pi, which the gateway decides
// as the bridge decides piBridgeMissed.
func piGatewayMissed(_ Transcript, reached bool) string {
	if reached {
		return ""
	}
	return "the CLI sent no request with the secret of the attempt to the MCP gateway"
}

// piToolCalls is the ToolCalls of pi, whose stream lists each call that it
// starts, in order. A call of a tool of a loopback MCP server takes the name
// of the call that the server admitted: the first one not yet taken that
// pi names as the stream does. A call that reached no server keeps its
// name in the stream, and a call that a server admitted and the stream does
// not list comes last.
func piToolCalls(t Transcript, calls []Call) []string {
	taken := make([]bool, len(calls))
	merged := make([]string, 0, len(t.Calls)+len(calls))
	for _, name := range t.Calls {
		merged = append(merged, piCallName(name, calls, taken))
	}
	for i, call := range calls {
		if !taken[i] {
			merged = append(merged, call.Tool)
		}
	}
	return merged
}

// piCallName returns the name in tool_calls of a call of the tool that pi
// names name, and marks in taken the call of calls that it stands for.
func piCallName(name string, calls []Call, taken []bool) string {
	for i, call := range calls {
		if !taken[i] && slices.Contains(piToolNames(call), name) {
			taken[i] = true
			return call.Tool
		}
	}
	for builtin, tools := range piTools.Builtin {
		if slices.Contains(tools, name) {
			return builtin
		}
	}
	return name
}

// piMaxToolName is the longest name that pi gives a tool of an MCP server.
// pi cuts a longer name and ends it with a hash.
const piMaxToolName = 64

// piToolNames returns the names that pi can give the tool of call: its
// name with the prefix of its server, with "_" for each UTF-16 unit that is
// not an ASCII letter, a digit, or "_", and the name that pi gives instead
// when another tool of the server takes that one, whose end is a hash of
// the server and the tool.
func piToolNames(call Call) []string {
	var name strings.Builder
	for _, r := range mcpToolPrefix(call.Server) + call.Tool {
		if r == '_' || 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9' {
			name.WriteRune(r)
		} else {
			name.WriteString(strings.Repeat("_", utf16.RuneLen(r)))
		}
	}
	plain := name.String()
	sum := sha256.Sum256([]byte(call.Server + "\x00" + call.Tool))
	hash := hex.EncodeToString(sum[:])[:8]
	return []string{plain, plain[:min(len(plain), piMaxToolName-len(hash)-1)] + "_" + hash}
}
