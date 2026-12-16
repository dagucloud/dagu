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
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// The stream of the agent provider deepseek (Spec 091, "The provider
// deepseek"): `dsh --profile headless --json` writes one JSON event per
// line, and the event final last, which holds the answer and the end of the
// turn.

// deepseekEvent is an event of the stream, with the fields that Dagu reads.
type deepseekEvent struct {
	Type string `json:"type"`
	// Phase is the phase of an event status, such as step_end, which holds
	// the Usage of one step, a model request of the turn.
	Phase string         `json:"phase"`
	Usage *deepseekUsage `json:"usage"`
	// Tool is the name of the tool of an event tool_call.
	Tool string `json:"tool"`
	// Reason and Text are the end of the turn and the answer of the event
	// final. Reason is null when no turn ended.
	Reason *deepseekReason `json:"reason"`
	Text   *string         `json:"text"`
}

// deepseekReason is the end of a turn: its kind, such as completed or
// error, and the error of the kind error.
type deepseekReason struct {
	Kind  string `json:"kind"`
	Error *struct {
		// Code is the failure code of dsh, such as AUTH or RATE_LIMIT.
		Code string `json:"code"`
	} `json:"error"`
}

// deepseekUsage is the usage of one step. Its counts are disjoint:
// InputTokens counts the input that no cache read or wrote.
type deepseekUsage struct {
	InputTokens      int64 `json:"inputTokens"`
	OutputTokens     int64 `json:"outputTokens"`
	CacheReadTokens  int64 `json:"cacheReadTokens"`
	CacheWriteTokens int64 `json:"cacheWriteTokens"`
	ReasoningTokens  int64 `json:"reasoningTokens"`
}

// deepseekStream is what Dagu takes from the events of an attempt of dsh.
type deepseekStream struct {
	// calls are the names of the tools of the tool_call events.
	calls []string
	// usage sums the usage of each step_end that has one.
	usage ir.ModelUsage
	// final is the event final, or nil when the stream has none that Dagu
	// could read.
	final *deepseekEvent
}

// parseDeepseekStream is the Parse of dsh: stdout is the whole stream of an
// attempt. It ignores a line that is not a JSON object. A line that Dagu
// cannot read, such as a line over maxStreamLine or an event final that
// does not decode, may hold the answer, so the answer is lost unless an
// event final follows it.
func parseDeepseekStream(stdout io.Reader, exitCode int) (Transcript, error) {
	stream := &deepseekStream{}
	if err := eachLine(stdout, stream.readLine, func() { stream.final = nil }); err != nil {
		return Transcript{}, err
	}
	return stream.transcript(exitCode), nil
}

func (s *deepseekStream) readLine(line []byte) {
	line = bytes.TrimSpace(line)
	if len(line) == 0 || line[0] != '{' {
		return
	}
	var event deepseekEvent
	if err := json.Unmarshal(line, &event); err != nil {
		// A field of an unexpected type passes over another event.
		if !errors.As(err, new(*json.UnmarshalTypeError)) || event.Type == "final" {
			s.final = nil
		}
		return
	}
	switch event.Type {
	case "tool_call":
		s.calls = append(s.calls, event.Tool)
	case "status":
		if event.Phase == "step_end" && event.Usage != nil {
			s.addUsage(*event.Usage)
		}
	case "final":
		s.final = &event
	}
}

// addUsage adds the usage of one step, whose counts are disjoint, to the
// usage of the attempt, whose input counts the cached input too.
func (s *deepseekStream) addUsage(u deepseekUsage) {
	s.usage.Add(ir.ModelUsage{
		Calls:             1,
		InputTokens:       u.InputTokens + u.CacheReadTokens + u.CacheWriteTokens,
		CachedInputTokens: u.CacheReadTokens,
		CacheWriteTokens:  u.CacheWriteTokens,
		OutputTokens:      u.OutputTokens,
		ReasoningTokens:   u.ReasoningTokens,
	})
}

// transcript returns the transcript of an attempt that exited with
// exitCode. The text result is the text of the event final, the last
// message of the agent that has a text.
func (s *deepseekStream) transcript(exitCode int) Transcript {
	transcript := Transcript{Calls: s.calls, Outcome: s.outcome(exitCode)}
	if s.final != nil && s.final.Text != nil {
		transcript.Text = *s.final.Text
	}
	if s.usage.Calls > 0 {
		usage := s.usage
		transcript.Usage = &usage
	}
	return transcript
}

// outcome classifies an attempt that exited with exitCode (Spec 091,
// "Detection with deepseek"). The CLI exits 0 only for a completed turn,
// but also when a signal stops it, with no event final.
func (s *deepseekStream) outcome(exitCode int) Outcome {
	code := strconv.Itoa(exitCode)
	final := s.final
	switch {
	case final == nil && exitCode != 0:
		return Outcome{Kind: ir.AgentKindError, Reason: "exit",
			Detail: "the CLI exited with the code " + code + " and wrote no final event"}
	case final == nil:
		return Outcome{Kind: ir.AgentKindError, Reason: "no_result", Detail: "the CLI wrote no final event"}
	case final.Reason == nil:
		return Outcome{Kind: ir.AgentKindError, Reason: "no_result", Detail: "the CLI ended no turn"}
	case final.Reason.Kind == "completed" && exitCode == 0:
		return Outcome{Kind: ir.AgentKindOK}
	case final.Reason.Kind == "completed":
		return Outcome{Kind: ir.AgentKindError, Reason: "exit",
			Detail: "the CLI completed its turn and exited with the code " + code}
	}
	detail := "the turn of the CLI ended " + final.Reason.Kind
	if failure := final.Reason.Error; failure != nil {
		switch failure.Code {
		case "AUTH":
			return Outcome{Kind: ir.AgentKindAuthRequired, Reason: string(ir.AgentKindAuthRequired),
				Detail: "the CLI ended with " + string(ir.AgentKindAuthRequired)}
		case "RATE_LIMIT":
			return Outcome{Kind: ir.AgentKindRateLimited, Reason: string(ir.AgentKindRateLimited),
				Detail: "the CLI ended with " + string(ir.AgentKindRateLimited)}
		}
		detail += " with the code " + failure.Code
	}
	return Outcome{Kind: ir.AgentKindError, Reason: "turn_failed", Detail: detail}
}

// deepseekToolCalls is the ToolCalls of dsh, whose stream names each call
// that the model made, in order, one that the CLI refused included. A call
// of a tool of a loopback MCP server takes the name of the call that the
// server admitted: the first one not yet taken that dsh names as the stream
// does. A call that a server admitted and the stream does not list comes
// last.
func deepseekToolCalls(t Transcript, calls []Call) []string {
	taken := make([]bool, len(calls))
	names := make([]string, 0, len(t.Calls)+len(calls))
	for _, name := range t.Calls {
		names = append(names, deepseekCallName(name, calls, taken))
	}
	for i, call := range calls {
		if !taken[i] {
			names = append(names, call.Tool)
		}
	}
	return names
}

// deepseekCallName returns the name in tool_calls of a call of the tool
// that dsh names name, and marks in taken the call of calls that it stands
// for. A call that reached no server drops the prefix of its server, and
// glob and grep are search.
func deepseekCallName(name string, calls []Call, taken []bool) string {
	for i, call := range calls {
		if !taken[i] && deepseekPublicName(call) == name {
			taken[i] = true
			return call.Tool
		}
	}
	for _, server := range []string{BridgeServer, GatewayServer} {
		if tool, ok := strings.CutPrefix(name, mcpToolPrefix(server)); ok {
			return tool
		}
	}
	if name == "glob" || name == "grep" {
		return "search"
	}
	return name
}

// deepseekPublicName returns the name that dsh gives the tool of call: its
// name with the prefix of its server, with "_" for each UTF-16 unit that is
// not an ASCII letter, a digit, "_", or "-". When that changes the name, or
// it is longer than deepseekMaxToolName, dsh cuts it to end with "_" and a
// hash of the server and the tool.
func deepseekPublicName(call Call) string {
	joined := mcpToolPrefix(call.Server) + call.Tool
	var name strings.Builder
	for _, r := range joined {
		if r == '_' || r == '-' || 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9' {
			name.WriteRune(r)
		} else {
			name.WriteString(strings.Repeat("_", utf16.RuneLen(r)))
		}
	}
	plain := name.String()
	if plain == joined && len(plain) <= deepseekMaxToolName {
		return plain
	}
	sum := sha256.Sum256([]byte(call.Server + "\x00" + call.Tool))
	hash := hex.EncodeToString(sum[:])[:12]
	return plain[:min(len(plain), deepseekMaxToolName-len(hash)-1)] + "_" + hash
}

// deepseekTurn is the IsTurn of dsh: each model request of an attempt asks
// for a turn, since the attempt turns off the request for the title of the
// session, and the CLI marks no other request of its own.
func deepseekTurn(http.Header, []byte) bool {
	return true
}
