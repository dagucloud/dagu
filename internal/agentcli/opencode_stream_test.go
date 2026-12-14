// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// Lines that opencode 2.5.1 wrote with --format json for a stub model.
const (
	openCodeCallStartLine  = `{"type":"step_start","timestamp":1797268425001,"sessionID":"ses_d8a743784ffe267i04XZBN1DUw","part":{"id":"prt_2758bc929001vwL5We0614IXvH","sessionID":"ses_d8a743784ffe267i04XZBN1DUw","messageID":"msg_2758bc925001PL80377OxY9fKM","type":"step-start"}}`
	openCodeToolUseLine    = `{"type":"tool_use","timestamp":1797268425007,"sessionID":"ses_d8a743784ffe267i04XZBN1DUw","part":{"partID":"prt_2758bc92b001KbL2oGpKj874XR","sessionID":"ses_d8a743784ffe267i04XZBN1DUw","messageID":"msg_2758bc925001PL80377OxY9fKM","type":"tool","id":"toolu_5b1a81_0","tool":"dagu_echo","state":{"status":"completed","input":{"text":"hi"},"output":"echo: hi","title":"dagu_echo","metadata":{"metadata":{"truncated":false},"content":[{"type":"text","text":"echo: hi"}],"providerCall":{"executed":false},"providerResult":{"executed":false},"rawInput":"{\"text\": \"hi\"}"},"time":{"start":1797268425003,"end":1797268425007}}}}`
	openCodeCallFinishLine = `{"type":"step_finish","timestamp":1797268425008,"sessionID":"ses_d8a743784ffe267i04XZBN1DUw","part":{"id":"prt_2758bc930001DqwXfej33O0pgD","sessionID":"ses_d8a743784ffe267i04XZBN1DUw","messageID":"msg_2758bc925001PL80377OxY9fKM","type":"step-finish","reason":"tool-calls","cost":0,"tokens":{"input":333,"output":11,"reasoning":0,"cache":{"read":0,"write":0}}}}`
	openCodeStartLine      = `{"type":"step_start","timestamp":1797268425015,"sessionID":"ses_d8a743784ffe267i04XZBN1DUw","part":{"id":"prt_2758bc937001Mj63SxiXZHlRdB","sessionID":"ses_d8a743784ffe267i04XZBN1DUw","messageID":"msg_2758bc9340018BovVHhaIa3sNI","type":"step-start"}}`
	openCodeTextLine       = `{"type":"text","timestamp":1797268425017,"sessionID":"ses_d8a743784ffe267i04XZBN1DUw","part":{"id":"prt_2758bc938002r3QjUE8gEuIqX4","sessionID":"ses_d8a743784ffe267i04XZBN1DUw","messageID":"msg_2758bc9340018BovVHhaIa3sNI","type":"text","text":"done","time":{"start":1797268425016,"end":1797268425017}}}`
	openCodeFinishLine     = `{"type":"step_finish","timestamp":1797268425017,"sessionID":"ses_d8a743784ffe267i04XZBN1DUw","part":{"id":"prt_2758bc939004KZlncRIZ65m28z","sessionID":"ses_d8a743784ffe267i04XZBN1DUw","messageID":"msg_2758bc9340018BovVHhaIa3sNI","type":"step-finish","reason":"stop","cost":0,"tokens":{"input":333,"output":11,"reasoning":0,"cache":{"read":0,"write":0}}}}`
	openCodeAuthLine       = `{"type":"error","timestamp":1797268424565,"sessionID":"ses_d8a743930ffexhomQTk67Oqs7f","error":{"type":"provider.auth","message":"invalid x-api-key","status":401,"response":{"body":"{\"error\": {\"message\": \"invalid x-api-key\", \"type\": \"authentication_error\"}, \"type\": \"error\"}"}}}`
	openCodeRefusedLine    = `{"type":"error","timestamp":1797268425476,"sessionID":"ses_d8a7435bdffeNiz7zpGr0QExEv","error":{"type":"provider.invalid-request","message":"max_tool_iterations: the attempt reached its limit of 1 model turns","status":400,"response":{"body":"{\"error\": {\"message\": \"max_tool_iterations: the attempt reached its limit of 1 model turns\", \"type\": \"dagu_relay_error\"}, \"type\": \"error\"}"}}}`
	// openCodeCachedFinishLine is openCodeFinishLine with the counts of a
	// request that read and wrote the prompt cache and reasoned.
	openCodeCachedFinishLine = `{"type":"step_finish","timestamp":1797268425017,"sessionID":"ses_d8a743784ffe267i04XZBN1DUw","part":{"id":"prt_2758bc939004KZlncRIZ65m28z","sessionID":"ses_d8a743784ffe267i04XZBN1DUw","messageID":"msg_2758bc9340018BovVHhaIa3sNI","type":"step-finish","reason":"stop","cost":0,"tokens":{"input":300,"output":11,"reasoning":5,"cache":{"read":100,"write":20}}}}`
)

// The stream of opencode gives the text of the last assistant message, the
// tools of the calls, and the usage of each step. opencode exits with 1
// after an event error, and with 0 when its agent ran out of steps.
func TestOpenCodeStream(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		lines    []string
		exitCode int
		text     string
		calls    []string
		kind     ir.AgentFailureKind
		reason   string
		usage    *ir.ModelUsage
	}{
		"answer after a tool call": {
			lines: []string{openCodeCallStartLine, openCodeToolUseLine, openCodeCallFinishLine, openCodeStartLine, openCodeTextLine, openCodeFinishLine},
			text:  "done", calls: []string{"echo"}, kind: ir.AgentKindOK,
			usage: &ir.ModelUsage{Calls: 2, InputTokens: 666, OutputTokens: 22},
		},
		// A message can end with a text part that a later part continues.
		"text in two parts": {
			lines: []string{openCodeStartLine, openCodeTextLine, strings.Replace(openCodeTextLine, `"text":"done"`, `"text":" again"`, 1), openCodeFinishLine},
			text:  "done again", kind: ir.AgentKindOK, usage: &ir.ModelUsage{Calls: 1, InputTokens: 333, OutputTokens: 11},
		},
		"cached prompt": {
			lines: []string{openCodeStartLine, openCodeTextLine, openCodeCachedFinishLine},
			text:  "done", kind: ir.AgentKindOK,
			usage: &ir.ModelUsage{Calls: 1, InputTokens: 420, CachedInputTokens: 100, CacheWriteTokens: 20, OutputTokens: 16, ReasoningTokens: 5},
		},
		"rejected key": {
			lines: []string{openCodeStartLine, openCodeAuthLine}, exitCode: 1,
			kind: ir.AgentKindAuthRequired, reason: "auth_required",
		},
		"refused turn": {
			lines:    []string{openCodeCallStartLine, openCodeToolUseLine, openCodeCallFinishLine, openCodeStartLine, openCodeRefusedLine},
			exitCode: 1, calls: []string{"echo"}, kind: ir.AgentKindError, reason: "exit",
			usage: &ir.ModelUsage{Calls: 1, InputTokens: 333, OutputTokens: 11},
		},
		// The last message of an agent that ran out of steps holds only its
		// calls.
		"no answer": {
			lines: []string{openCodeCallStartLine, openCodeToolUseLine, openCodeCallFinishLine},
			calls: []string{"echo"}, kind: ir.AgentKindError, reason: "no_result",
			usage: &ir.ModelUsage{Calls: 1, InputTokens: 333, OutputTokens: 11},
		},
		// A line of the last message that does not decode may be its
		// answer, so no earlier text stands in for it.
		"lost answer": {
			lines: []string{openCodeStartLine, openCodeTextLine, openCodeTextLine[:80], openCodeFinishLine},
			text:  "done", kind: ir.AgentKindError, reason: "no_result",
			usage: &ir.ModelUsage{Calls: 1, InputTokens: 333, OutputTokens: 11},
		},
		"failed start": {
			lines: []string{"Error: unknown flag --variant"}, exitCode: 1, kind: ir.AgentKindError, reason: "exit",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			transcript, err := parseOpenCodeStream(strings.NewReader(strings.Join(tc.lines, "\n")+"\n"), tc.exitCode)
			require.NoError(t, err)
			assert.Equal(t, tc.text, transcript.Text)
			assert.Equal(t, tc.calls, transcript.Calls)
			assert.Equal(t, tc.kind, transcript.Outcome.Kind)
			assert.Equal(t, tc.reason, transcript.Outcome.Reason)
			assert.Equal(t, tc.usage, transcript.Usage)
		})
	}
}

// A request with which opencode asks the model to summarize the
// conversation is no turn. Every other request is one, a request that Dagu
// cannot read included.
func TestOpenCodeTurnRequest(t *testing.T) {
	t.Parallel()
	for body, want := range map[string]bool{
		// anthropic-messages, as opencode 2.5.1 sent it after a context
		// overflow.
		`{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"[User]: call the echo tool"}]},` +
			`{"role":"user","content":[{"type":"text","text":"You MUST summarize the conversation above into a structured summary that will be given to another agent to resume the work.\n\nSummarize only"}]}]}`: false,
		`{"model":"m","messages":[{"role":"system","content":"s"},{"role":"user","content":"[User]: review"},{"role":"user","content":"Update the existing checkpoint in the conversation above into one consolidated summary.\n"}]}`: false,
		// The first request holds the prompt alone, whatever it says.
		`{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"You MUST summarize the conversation above into a structured summary"}]}]}`:        true,
		`{"model":"m","messages":[{"role":"system","content":"s"},{"role":"user","content":"You MUST summarize the conversation above into a structured summary"}]}`: true,
		`{"model":"m","messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":"echo: hi"}]}]}`:                                       true,
		`{"model":"m","messages":[{"role":"user","content":"Please: You MUST summarize the conversation above into a structured summary"}]}`:                         true,
		`not json`: true,
	} {
		assert.Equal(t, want, openCodeTurnRequest(nil, []byte(body)), body)
	}
}
