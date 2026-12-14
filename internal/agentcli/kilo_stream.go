// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// The stream of the agent provider kilo (Spec 091, "The provider kilo"):
// `kilo run --format json` writes one JSON event per line. A step of the
// model is the events from a step_start to its step_finish; an event text
// is a text part of the answer when the part ends, and an event tool_use a
// call of a tool when it completes or fails.

// kiloTurnRequest is the IsTurn of kilo. Each model request of the CLI asks
// for a turn: the config of the attempt removes the agent title, the only
// request that the CLI makes for itself, and a compaction of the history
// counts as a turn, since the CLI does not mark it.
func kiloTurnRequest(http.Header, []byte) bool { return true }

// kiloBridgeMissed is the BridgeMissed of kilo. The CLI starts without an
// MCP server that it cannot reach and reports nothing of it, but it
// connects to each server before its first model request, so the bridge
// decides: an attempt missed it when the bridge got no request with the
// secret, also after a success.
func kiloBridgeMissed(_ Transcript, reached bool) string {
	if reached {
		return ""
	}
	return "the CLI sent no request with the secret of the attempt to the tool bridge"
}

// kiloGatewayMissed is the GatewayMissed of kilo, as kiloBridgeMissed is its
// BridgeMissed.
func kiloGatewayMissed(_ Transcript, reached bool) string {
	if reached {
		return ""
	}
	return "the CLI sent no request with the secret of the attempt to the MCP gateway"
}

// kiloToolCalls is the ToolCalls of kilo, whose stream lists each call.
func kiloToolCalls(t Transcript, _ []Call) []string {
	return t.Calls
}

// kiloBuiltinNames are the names in tools.builtin of the tools of the CLI.
var kiloBuiltinNames = map[string]string{
	kiloReadTool: "read", "write": "write", "edit": "edit", "apply_patch": "edit",
	"grep": "search", "glob": "search", kiloShellTool: "shell",
}

// kiloCallName returns the name in tool_calls of the tool of the CLI named
// tool: the tool name of a loopback MCP server without the prefix of the
// server, the name in tools.builtin of a built-in tool, or the name that
// the CLI gave.
func kiloCallName(tool string) string {
	for _, server := range kiloServers {
		if name, ok := strings.CutPrefix(tool, server.name+"_"); ok {
			return name
		}
	}
	if name, ok := kiloBuiltinNames[tool]; ok {
		return name
	}
	return tool
}

// kiloEvent is the part of an event of `kilo run --format json` that Dagu
// reads.
type kiloEvent struct {
	Type string   `json:"type"`
	Part kiloPart `json:"part"`
	// Error is the error of an event error: a text, or an error of the
	// session with a name and a message.
	Error json.RawMessage `json:"error"`
}

// kiloPart is the part of an event: a text, a tool call or the end of a
// step.
type kiloPart struct {
	ID string `json:"id"`
	// Text is the text of a text part.
	Text string `json:"text"`
	// Tool and State are the tool and the state of a tool part.
	Tool  string `json:"tool"`
	State struct {
		Time struct {
			Start int64 `json:"start"`
		} `json:"time"`
	} `json:"state"`
	// Reason and Tokens are why a step ended and its token counts.
	Reason string      `json:"reason"`
	Tokens *kiloTokens `json:"tokens"`
}

// kiloTokens are the token counts of a step of kilo. Input counts the
// prompt without its cached tokens, and Output the completion without its
// reasoning tokens.
type kiloTokens struct {
	Input     int64 `json:"input"`
	Output    int64 `json:"output"`
	Reasoning int64 `json:"reasoning"`
	Cache     struct {
		Read  int64 `json:"read"`
		Write int64 `json:"write"`
	} `json:"cache"`
}

// kiloStream is what Dagu takes from the events of an attempt of kilo.
type kiloStream struct {
	// step is the last step of the stream.
	step kiloStep
	// calls are the tool calls, once each, in the order of the stream.
	calls []kiloCall
	// failed reports an event error, and failure is the text of the last
	// one.
	failed  bool
	failure string
	// usage sums the token counts of the steps that ended, and steps
	// counts them.
	usage kiloTokens
	steps int64
}

// kiloStep is a step of the model in the stream.
type kiloStep struct {
	// texts are the text parts of the step, in the order of their first
	// event, and ids their IDs.
	texts []string
	ids   []string
	// finished reports a step_finish, with the reason why the step ended.
	finished bool
	reason   string
	// unread reports a line of the step that Dagu could not read, which
	// may have held a text of the answer.
	unread bool
}

// kiloCall is a tool call of the stream.
type kiloCall struct {
	id    string
	name  string
	start int64
}

// parseKiloStream is the Read of kilo: stdout is the whole stream of an
// attempt. It ignores a line that is not a JSON object. A line over
// maxStreamLine or an object that does not decode counts as unread.
func parseKiloStream(stdout io.Reader, exitCode int) (Transcript, error) {
	stream := &kiloStream{}
	if err := eachLine(stdout, stream.readLine, func() { stream.step.unread = true }); err != nil {
		return Transcript{}, err
	}
	return stream.transcript(exitCode), nil
}

func (s *kiloStream) readLine(line []byte) {
	line = bytes.TrimSpace(line)
	if len(line) == 0 || line[0] != '{' {
		return
	}
	var event kiloEvent
	if err := json.Unmarshal(line, &event); err != nil {
		// A text that does not decode may be the answer. A field of an
		// unexpected type in another event is passed over.
		if !errors.As(err, new(*json.UnmarshalTypeError)) || event.Type == "text" {
			s.step.unread = true
			return
		}
	}
	part := &event.Part
	switch event.Type {
	case "step_start":
		s.step = kiloStep{}
	case "text":
		// The CLI writes a part again when it changes.
		if at := slices.Index(s.step.ids, part.ID); at >= 0 {
			s.step.texts[at] = part.Text
			return
		}
		s.step.ids = append(s.step.ids, part.ID)
		s.step.texts = append(s.step.texts, part.Text)
	case "tool_use":
		if slices.ContainsFunc(s.calls, func(c kiloCall) bool { return c.id == part.ID }) {
			return
		}
		s.calls = append(s.calls, kiloCall{id: part.ID, name: kiloCallName(part.Tool), start: part.State.Time.Start})
	case "step_finish":
		s.step.finished, s.step.reason = true, part.Reason
		if part.Tokens != nil {
			s.steps++
			s.usage.add(*part.Tokens)
		}
	case "error":
		s.failed, s.failure = true, kiloFailure(event.Error)
	}
}

// kiloFailure returns the text of the error of an event error, or "".
func kiloFailure(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var session struct {
		Name string `json:"name"`
		Data struct {
			Message string `json:"message"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &session) != nil {
		return ""
	}
	return strings.TrimPrefix(session.Name+": "+session.Data.Message, ": ")
}

func (u *kiloTokens) add(other kiloTokens) {
	u.Input += other.Input
	u.Output += other.Output
	u.Reasoning += other.Reasoning
	u.Cache.Read += other.Cache.Read
	u.Cache.Write += other.Cache.Write
}

// transcript returns the transcript of an attempt that exited with
// exitCode. The text result is the text parts of the last step, a line end
// apart. The calls are in the order in which they start: the CLI writes a
// call when it ends.
func (s *kiloStream) transcript(exitCode int) Transcript {
	calls := slices.Clone(s.calls)
	slices.SortStableFunc(calls, func(a, b kiloCall) int { return cmp.Compare(a.start, b.start) })
	var names []string
	for _, call := range calls {
		names = append(names, call.name)
	}
	transcript := Transcript{
		Text:    strings.Join(s.step.texts, "\n"),
		Calls:   names,
		Outcome: s.outcome(exitCode),
	}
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

// kiloAnswerStep is the reason of a step whose answer the model ended.
const kiloAnswerStep = "stop"

// outcome classifies an attempt that exited with exitCode (Spec 091,
// "Stream of kilo"). The relay of the attempt sees each model request of
// the CLI, so a failure is of the kind error until the relay gives one.
func (s *kiloStream) outcome(exitCode int) Outcome {
	code := strconv.Itoa(exitCode)
	switch {
	case s.failed:
		return Outcome{Kind: ir.AgentKindError, Reason: "error",
			Detail: "the CLI reported the error " + strconv.Quote(s.failure) + " and exited with the code " + code}
	case exitCode != 0:
		return Outcome{Kind: ir.AgentKindError, Reason: "exit", Detail: "the CLI exited with the code " + code}
	case !s.step.finished:
		return Outcome{Kind: ir.AgentKindError, Reason: "no_result", Detail: "the CLI did not finish its last step"}
	case s.step.reason != kiloAnswerStep:
		return Outcome{Kind: ir.AgentKindError, Reason: "turn_failed",
			Detail: "the last step of the CLI ended with the reason " + strconv.Quote(s.step.reason)}
	case s.step.unread:
		return Outcome{Kind: ir.AgentKindError, Reason: "no_result",
			Detail: "the CLI wrote a line in its last step that Dagu could not read"}
	case len(s.step.texts) == 0:
		return Outcome{Kind: ir.AgentKindError, Reason: "no_result", Detail: "the last step of the CLI has no text"}
	default:
		return Outcome{Kind: ir.AgentKindOK}
	}
}
