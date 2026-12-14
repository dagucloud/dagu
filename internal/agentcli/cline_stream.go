// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// The stream of the agent provider cline (Spec 091, "The provider cline"):
// `cline --json` writes one JSON object per line, and ends the run with the
// line run_result.

// clineLine is the part of a line of the stream that Dagu reads.
type clineLine struct {
	Type  string     `json:"type"`
	Event clineEvent `json:"event"`
	// FinishReason and Text are those of the line run_result. Text is the
	// answer of a completed run.
	FinishReason string  `json:"finishReason"`
	Text         *string `json:"text"`
}

// clineEvent is the event of a line agent_event.
type clineEvent struct {
	Type string `json:"type"`
	// ContentType, ToolName and ToolCallID are those of an event
	// content_start.
	ContentType string `json:"contentType"`
	ToolName    string `json:"toolName"`
	ToolCallID  string `json:"toolCallId"`
	// ErrorClass and Recoverable are those of an event error.
	ErrorClass  string `json:"errorClass"`
	Recoverable bool   `json:"recoverable"`
	// The tokens of an event usage, which counts one model request.
	// InputTokens counts the cache tokens, and OutputTokens does not count
	// the reasoning tokens.
	InputTokens      int64 `json:"inputTokens"`
	OutputTokens     int64 `json:"outputTokens"`
	CacheReadTokens  int64 `json:"cacheReadTokens"`
	CacheWriteTokens int64 `json:"cacheWriteTokens"`
	ReasoningTokens  int64 `json:"reasoningTokenCount"`
}

// clineCallNames are the names in tool_calls of the built-in tools of the
// CLI that a step can turn on.
var clineCallNames = map[string]string{
	"read_files": "read", "editor": "edit", "apply_patch": "edit", "search_codebase": "search",
}

// clineStream is what Dagu takes from the stream of an attempt of cline.
type clineStream struct {
	// result is the line run_result, or nil when the CLI wrote none.
	result *clineLine
	// errorClass is the class of the last error that the CLI could not
	// recover from.
	errorClass string
	// calls are the tool calls in tool_calls, in the order in which they
	// start, and callIDs their IDs.
	calls   []string
	callIDs map[string]bool
	usage   ir.ModelUsage
}

// parseClineStream is the Parse of cline: stdout is the whole stream of an
// attempt. It ignores a line that is not a JSON object.
func parseClineStream(stdout io.Reader, exitCode int) (Transcript, error) {
	stream := &clineStream{callIDs: map[string]bool{}}
	if err := eachLine(stdout, stream.readLine, func() {}); err != nil {
		return Transcript{}, err
	}
	return stream.transcript(exitCode), nil
}

func (s *clineStream) readLine(line []byte) {
	var l clineLine
	// A field of an unexpected type leaves the others of the line.
	if err := json.Unmarshal(line, &l); err != nil && !errors.As(err, new(*json.UnmarshalTypeError)) {
		return
	}
	switch l.Type {
	case "run_result":
		s.result = &l
	case "agent_event":
		s.readEvent(&l.Event)
	}
}

// readEvent reads an event of the agent: each tool call once, the class of
// an error, and the usage of a model request.
func (s *clineStream) readEvent(event *clineEvent) {
	switch event.Type {
	case "content_start":
		if event.ContentType != "tool" || event.ToolCallID != "" && s.callIDs[event.ToolCallID] {
			return
		}
		s.callIDs[event.ToolCallID] = true
		s.calls = append(s.calls, clineCallName(event.ToolName))
	case "error":
		if !event.Recoverable {
			s.errorClass = event.ErrorClass
		}
	case "usage":
		s.usage.Add(ir.ModelUsage{
			Calls:             1,
			InputTokens:       event.InputTokens,
			CachedInputTokens: event.CacheReadTokens,
			CacheWriteTokens:  event.CacheWriteTokens,
			OutputTokens:      event.OutputTokens + event.ReasoningTokens,
			ReasoningTokens:   event.ReasoningTokens,
		})
	}
}

// clineCallName returns the name in tool_calls of the tool that the CLI
// calls name: the name of a tool of the bridge or of the MCP gateway, the
// name of Spec 090 of a built-in tool, or name itself.
func clineCallName(name string) string {
	for _, server := range []string{BridgeServer, GatewayServer} {
		if tool, ok := strings.CutPrefix(name, clineToolPrefix(server)); ok && tool != "" {
			return tool
		}
	}
	if call, ok := clineCallNames[name]; ok {
		return call
	}
	return name
}

// transcript returns the transcript of an attempt that exited with
// exitCode. The text result is the text of run_result of a completed run.
func (s *clineStream) transcript(exitCode int) Transcript {
	transcript := Transcript{Calls: s.calls, Outcome: s.outcome(exitCode)}
	if transcript.Outcome.Kind == ir.AgentKindOK {
		transcript.Text = *s.result.Text
	}
	if s.usage.Calls > 0 {
		usage := s.usage
		transcript.Usage = &usage
	}
	return transcript
}

// outcome classifies an attempt that exited with exitCode (Spec 091,
// "Stream of cline"). The CLI exits with 0 also for a run that it aborted,
// so the finish reason of run_result decides. An error of authentication is
// the only failure kind that the CLI tells.
func (s *clineStream) outcome(exitCode int) Outcome {
	code := strconv.Itoa(exitCode)
	switch {
	case s.result == nil && exitCode != 0:
		return Outcome{Kind: ir.AgentKindError, Reason: reasonExit, Detail: "the CLI exited with the code " + code}
	case s.result == nil:
		return Outcome{Kind: ir.AgentKindError, Reason: "no_result", Detail: "the CLI wrote no run_result"}
	case s.result.FinishReason == "completed" && exitCode != 0:
		return Outcome{Kind: ir.AgentKindError, Reason: reasonExit,
			Detail: "the CLI completed the run and exited with the code " + code}
	case s.result.FinishReason == "completed" && s.result.Text == nil:
		return Outcome{Kind: ir.AgentKindError, Reason: "no_result", Detail: "the run_result of the CLI has no text"}
	case s.result.FinishReason == "completed":
		return Outcome{Kind: ir.AgentKindOK}
	case s.result.FinishReason == "error" && s.errorClass == "auth":
		return Outcome{Kind: ir.AgentKindAuthRequired, Reason: string(ir.AgentKindAuthRequired),
			Detail: "the CLI ended the run with an error of authentication"}
	case s.result.FinishReason == "error":
		return Outcome{Kind: ir.AgentKindError, Reason: "turn_failed",
			Detail: "the CLI ended the run with an error and exited with the code " + code}
	default:
		return Outcome{Kind: ir.AgentKindError, Reason: "aborted",
			Detail: fmt.Sprintf("the CLI ended the run with the finish reason %q and exited with the code %s", s.result.FinishReason, code)}
	}
}

// clineBridgeMissed is the BridgeMissed of cline. The CLI connects to its MCP
// servers before its first model request, and when it cannot, it runs on
// without their tools and tells nothing. So the bridge decides, whatever the
// outcome of the attempt.
func clineBridgeMissed(_ Transcript, reached bool) string {
	if reached {
		return ""
	}
	return "the CLI sent no request with the secret of the attempt to the tool bridge"
}

// clineGatewayMissed is the GatewayMissed of cline, which the MCP gateway
// decides as the bridge decides clineBridgeMissed.
func clineGatewayMissed(_ Transcript, reached bool) string {
	if reached {
		return ""
	}
	return "the CLI sent no request with the secret of the attempt to the MCP gateway"
}

// clineToolCalls is the ToolCalls of cline, whose stream lists each call.
func clineToolCalls(t Transcript, _ []Call) []string {
	return t.Calls
}
