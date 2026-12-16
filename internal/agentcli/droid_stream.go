// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"bytes"
	"cmp"
	"encoding/json"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// The stream of the agent provider droid (Spec 091, "The provider droid"):
// `droid exec --output-format stream-json` writes one JSON event per line.

// droidEvent is the part of an event of the stream of droid that Dagu
// reads.
type droidEvent struct {
	Type string `json:"type"`
	// ToolID names the tool of an event tool_call.
	ToolID string `json:"toolId"`
	// FinalText is the final answer of an event completion.
	FinalText *string `json:"finalText"`
	// Source and ErrorCode are where an event error comes from and its
	// class. An error of the source cli ends the attempt.
	Source    string `json:"source"`
	ErrorCode string `json:"error_code"`
	// Usage is the usage of the whole attempt, in an event completion or an
	// error of the source cli.
	Usage *droidUsage `json:"usage"`
}

// droidUsage is the token usage of an attempt of droid. InputTokens counts
// neither the cache reads nor the cache writes, and OutputTokens counts
// ThinkingTokens.
type droidUsage struct {
	InputTokens              int64 `json:"input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
	ThinkingTokens           int64 `json:"thinking_tokens"`
	// ByModel counts the model requests of each model.
	ByModel map[string]struct {
		ModelCalls int64 `json:"model_calls"`
	} `json:"by_model"`
}

// droidErrorSource is the source of the event error that ends an attempt.
const droidErrorSource = "cli"

// droidFailureKinds are the failure kinds of the error codes of droid that
// are not of the kind error.
var droidFailureKinds = map[string]ir.AgentFailureKind{
	"auth_error": ir.AgentKindAuthRequired,
	"rate_limit": ir.AgentKindRateLimited,
}

// droidStream is what Dagu takes from the events of an attempt of droid.
type droidStream struct {
	// text is the final answer of the event completion, and completed
	// reports that the CLI wrote one with a text.
	text      string
	completed bool
	// errorCode is the error code of the event error of the source cli,
	// and failed reports that the CLI wrote one.
	errorCode string
	failed    bool
	// toolCalls are the names of the calls of the events tool_call, as
	// tool_calls lists them.
	toolCalls []string
	usage     *droidUsage
}

// parseDroidStream is the Read of droid: stdout is the whole stream of an
// attempt. It passes over a line over maxStreamLine and a line that is not
// an event whose fields that Dagu reads have their types, so an event
// completion that does not decode gives no answer.
func parseDroidStream(stdout io.Reader, exitCode int) (Transcript, error) {
	stream := &droidStream{}
	if err := eachLine(stdout, stream.readLine, func() {}); err != nil {
		return Transcript{}, err
	}
	return stream.transcript(exitCode), nil
}

func (s *droidStream) readLine(line []byte) {
	line = bytes.TrimSpace(line)
	if len(line) == 0 || line[0] != '{' {
		return
	}
	var event droidEvent
	if err := json.Unmarshal(line, &event); err != nil {
		return
	}
	switch event.Type {
	case "tool_call":
		if event.ToolID != droidToolSearch {
			s.toolCalls = append(s.toolCalls, droidCallName(event.ToolID))
		}
	case "completion":
		if event.FinalText != nil {
			s.text, s.completed = *event.FinalText, true
		}
		s.usage = event.Usage
	case "error":
		if event.Source == droidErrorSource {
			s.errorCode, s.failed, s.usage = event.ErrorCode, true, event.Usage
		}
	}
}

// droidCallName returns the name in tool_calls of a call of the tool that
// droid names id (Spec 091, "Typed result").
func droidCallName(id string) string {
	for _, server := range []string{BridgeServer, GatewayServer} {
		if tool, ok := strings.CutPrefix(id, droidToolPrefix(server)); ok && tool != "" {
			return tool
		}
	}
	for builtin, tools := range droidTools.Builtin {
		if slices.Contains(tools, id) {
			return builtin
		}
	}
	return id
}

// transcript returns the transcript of an attempt that exited with
// exitCode. The text result is the final answer of the event completion.
func (s *droidStream) transcript(exitCode int) Transcript {
	transcript := Transcript{Text: s.text, Calls: s.toolCalls, Outcome: s.outcome(exitCode)}
	if u := s.usage; u != nil {
		var calls int64
		for _, model := range u.ByModel {
			calls += model.ModelCalls
		}
		transcript.Usage = &ir.ModelUsage{
			Calls:             calls,
			InputTokens:       u.InputTokens + u.CacheReadInputTokens + u.CacheCreationInputTokens,
			CachedInputTokens: u.CacheReadInputTokens,
			CacheWriteTokens:  u.CacheCreationInputTokens,
			OutputTokens:      u.OutputTokens,
			ReasoningTokens:   u.ThinkingTokens,
		}
	}
	return transcript
}

// outcome classifies an attempt that exited with exitCode (Spec 091,
// "Detection with droid"). The error code of the event error of the source
// cli gives the kind, and the reason of the kind error.
func (s *droidStream) outcome(exitCode int) Outcome {
	code := strconv.Itoa(exitCode)
	switch {
	case s.failed:
		if kind, ok := droidFailureKinds[s.errorCode]; ok {
			return Outcome{Kind: kind, Reason: string(kind), Detail: "the CLI ended with the error " + s.errorCode}
		}
		reason := cmp.Or(s.errorCode, "error")
		return Outcome{Kind: ir.AgentKindError, Reason: reason,
			Detail: "the CLI ended with the error " + reason + " and exited with the code " + code}
	case exitCode != 0:
		return Outcome{Kind: ir.AgentKindError, Reason: "exit",
			Detail: "the CLI exited with the code " + code + " and wrote no error event"}
	case !s.completed:
		return Outcome{Kind: ir.AgentKindError, Reason: "no_result", Detail: "the CLI wrote no completion event"}
	default:
		return Outcome{Kind: ir.AgentKindOK}
	}
}
