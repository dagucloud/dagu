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

// Lines that kilo 7.8.40 wrote with --format json for a stub model: a step
// that called the tool echo of the bridge and a step that answered, both
// on the Gemini API; calls of the tools write and bash that the agent did
// not allow; an answer on the OpenAI chat API; a rejected key; and a model
// that returned no output.
const (
	kiloStepStartLine    = `{"type":"step_start","timestamp":1797257675654,"sessionID":"ses_d8b1846ccffepP1l62mbfuR5Dg","part":{"id":"prt_274e7c381001pZ2JQtdCms4c9q","sessionID":"ses_d8b1846ccffepP1l62mbfuR5Dg","messageID":"msg_274e7c339001Xoxy20njdwmIqG","type":"step-start"}}`
	kiloBridgeCallLine   = `{"type":"tool_use","timestamp":1797257675654,"sessionID":"ses_d8b1846ccffepP1l62mbfuR5Dg","part":{"id":"prt_274e7c382001ppvrOIQVyFOAuA","sessionID":"ses_d8b1846ccffepP1l62mbfuR5Dg","messageID":"msg_274e7c339001Xoxy20njdwmIqG","type":"tool","callID":"YpUDSujEftY33AJK","tool":"dagu_echo","state":{"status":"completed","input":{"text":"hi-gemini"},"output":"echo: hi-gemini","title":"","metadata":{"truncated":false,"approval":{"source":"project","rule":{"permission":"dagu_*","pattern":"*","action":"allow"}}},"time":{"start":1797257675652,"end":1797257675652}}}}`
	kiloToolStepLine     = `{"type":"step_finish","timestamp":1797257675662,"sessionID":"ses_d8b1846ccffepP1l62mbfuR5Dg","part":{"id":"prt_274e7c389001zUAwT0n7OMLHQZ","sessionID":"ses_d8b1846ccffepP1l62mbfuR5Dg","messageID":"msg_274e7c339001Xoxy20njdwmIqG","type":"step-finish","reason":"tool-calls","metrics":{"generation":1000,"source":"computed"},"time":{"start":1797257675644,"end":1797257675656,"elapsed":13},"cost":0,"tokens":{"total":457,"input":444,"output":13,"reasoning":0,"cache":{"read":0,"write":0}}}}`
	kiloAnswerStartLine  = `{"type":"step_start","timestamp":1797257675683,"sessionID":"ses_d8b1846ccffepP1l62mbfuR5Dg","part":{"id":"prt_274e7c3a100119DzJHrEUx6h41","sessionID":"ses_d8b1846ccffepP1l62mbfuR5Dg","messageID":"msg_274e7c38d0012V443xb9m6XNmN","type":"step-start"}}`
	kiloBridgeAnswerLine = `{"type":"text","timestamp":1797257675683,"sessionID":"ses_d8b1846ccffepP1l62mbfuR5Dg","part":{"id":"prt_274e7c3a1002Prm67Q1czJSL5I","sessionID":"ses_d8b1846ccffepP1l62mbfuR5Dg","messageID":"msg_274e7c38d0012V443xb9m6XNmN","type":"text","text":"Gemini done.","time":{"start":1797257675681,"end":1797257675682}}}`
	kiloBridgeStopLine   = `{"type":"step_finish","timestamp":1797257675690,"sessionID":"ses_d8b1846ccffepP1l62mbfuR5Dg","part":{"id":"prt_274e7c3a4001osXINYXek1hBp9","sessionID":"ses_d8b1846ccffepP1l62mbfuR5Dg","messageID":"msg_274e7c38d0012V443xb9m6XNmN","type":"step-finish","reason":"stop","metrics":{"generation":2600,"source":"computed"},"time":{"start":1797257675679,"end":1797257675684,"elapsed":5},"cost":0,"tokens":{"total":457,"input":444,"output":13,"reasoning":0,"cache":{"read":0,"write":0}}}}`
	kiloWriteRefusedLine = `{"type":"tool_use","timestamp":1797257569671,"sessionID":"ses_d8b19e219ffepJIoBi8vpQDjJA","part":{"id":"prt_274e6258400166ZacVJr6JdGPX","sessionID":"ses_d8b19e219ffepJIoBi8vpQDjJA","messageID":"msg_274e625760019VoK113PDarwc8","type":"tool","callID":"call_8f7d6a_0","tool":"write","state":{"status":"error","input":{"filePath":"/work/written.txt","content":"WRITE-RAN"},"error":"Model tried to call unavailable tool 'write'. Available tools: dagu_dot_name-x, dagu_echo, dagu_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx, read.","time":{"start":1797257569669,"end":1797257569670}}}}`
	kiloShellRefusedLine = `{"type":"tool_use","timestamp":1797257569761,"sessionID":"ses_d8b19e219ffepJIoBi8vpQDjJA","part":{"id":"prt_274e625df002QVRvx0kncXMEYu","sessionID":"ses_d8b19e219ffepJIoBi8vpQDjJA","messageID":"msg_274e625d4001jpZg4Vtg7l0E8O","type":"tool","callID":"call_2a20d3_0","tool":"bash","state":{"status":"error","input":{"command":"echo SHELL-RAN > /work/shell.txt","description":"probe"},"error":"Model tried to call unavailable tool 'bash'. Available tools: dagu_dot_name-x, dagu_echo, dagu_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx, read.","time":{"start":1797257569760,"end":1797257569760}}}}`
	kiloAnswerLine       = `{"type":"text","timestamp":1797257569794,"sessionID":"ses_d8b19e219ffepJIoBi8vpQDjJA","part":{"id":"prt_274e626010015ordAYgeV2k63c","sessionID":"ses_d8b19e219ffepJIoBi8vpQDjJA","messageID":"msg_274e625f6001KLaKFjVSEkJiPP","type":"text","text":"All done.","time":{"start":1797257569793,"end":1797257569794}}}`
	kiloStopLine         = `{"type":"step_finish","timestamp":1797257569801,"sessionID":"ses_d8b19e219ffepJIoBi8vpQDjJA","part":{"id":"prt_274e62604001qDk089fp8kQsga","sessionID":"ses_d8b19e219ffepJIoBi8vpQDjJA","messageID":"msg_274e625f6001KLaKFjVSEkJiPP","type":"step-finish","reason":"stop","metrics":{"generation":1400,"source":"computed"},"time":{"start":1797257569791,"end":1797257569796,"elapsed":5},"cost":0,"tokens":{"total":118,"input":111,"output":7,"reasoning":0,"cache":{"read":0,"write":0}}}}`
	kiloRejectedLine     = `{"type":"error","timestamp":1797257678945,"sessionID":"ses_d8b18373bffeJ3y762kcX1wFnu","error":{"name":"APIError","data":{"message":"Invalid API key","statusCode":401,"isRetryable":false,"responseHeaders":{"content-length":"101","content-type":"application/json","date":"Mon, 14 Dec 2026 14:14:38 GMT","server":"BaseHTTP/0.6 Python/3.14.7"},"responseBody":"{\"error\": {\"message\": \"Invalid API key\", \"type\": \"invalid_request_error\", \"code\": \"invalid_api_key\"}}","metadata":{"url":"http://127.0.0.1:18521/v1/chat/completions"}}}}`
	kiloEmptyStopLine    = `{"type":"step_finish","timestamp":1797257954214,"sessionID":"ses_d8b140522ffe6v4gRACNWzXxRj","part":{"id":"prt_274ec03a0001rGGSaITd74pfy8","sessionID":"ses_d8b140522ffe6v4gRACNWzXxRj","messageID":"msg_274ec036a0018C7p2GhD90qKYx","type":"step-finish","reason":"stop","metrics":{"generation":1166.6666666666667,"source":"computed"},"time":{"start":1797257954201,"end":1797257954207,"elapsed":6},"cost":0,"tokens":{"total":118,"input":111,"output":7,"reasoning":0,"cache":{"read":0,"write":0}}}}`
	kiloNoOutputLine     = `{"type":"error","timestamp":1797257954215,"sessionID":"ses_d8b140522ffe6v4gRACNWzXxRj","error":"run ended without an assistant message; the model returned no output"}`
	// kiloCachedStopLine is kiloStopLine with the counts of a request that
	// read and wrote the prompt cache and reasoned.
	kiloCachedStopLine = `{"type":"step_finish","timestamp":1797257569801,"sessionID":"ses_d8b19e219ffepJIoBi8vpQDjJA","part":{"id":"prt_274e62604001qDk089fp8kQsga","sessionID":"ses_d8b19e219ffepJIoBi8vpQDjJA","messageID":"msg_274e625f6001KLaKFjVSEkJiPP","type":"step-finish","reason":"stop","metrics":{"generation":1400,"source":"computed"},"time":{"start":1797257569791,"end":1797257569796,"elapsed":5},"cost":0,"tokens":{"total":464,"input":313,"output":6,"reasoning":5,"cache":{"read":100,"write":20}}}}`
	// kiloLengthStopLine is kiloStopLine of a step that the token limit of
	// the answer ended.
	kiloLengthStopLine = `{"type":"step_finish","timestamp":1797257569801,"sessionID":"ses_d8b19e219ffepJIoBi8vpQDjJA","part":{"id":"prt_274e62604001qDk089fp8kQsga","sessionID":"ses_d8b19e219ffepJIoBi8vpQDjJA","messageID":"msg_274e625f6001KLaKFjVSEkJiPP","type":"step-finish","reason":"length","metrics":{"generation":1400,"source":"computed"},"time":{"start":1797257569791,"end":1797257569796,"elapsed":5},"cost":0,"tokens":{"total":118,"input":111,"output":7,"reasoning":0,"cache":{"read":0,"write":0}}}}`
)

// The stream of kilo gives the text parts of the last step, which must end
// with the reason stop, the calls in the order in which they start, with
// the names of tool_calls, and the token counts of each step. A failure of
// the CLI writes an event error.
func TestKiloStream(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		lines    []string
		exitCode int
		text     string
		calls    []string
		reason   string
		failure  string
		usage    *ir.ModelUsage
	}{
		"answer after a bridge call": {
			lines: []string{kiloStepStartLine, kiloBridgeCallLine, kiloToolStepLine, kiloAnswerStartLine, kiloBridgeAnswerLine, kiloBridgeStopLine},
			text:  "Gemini done.", calls: []string{"echo"},
			usage: &ir.ModelUsage{Calls: 2, InputTokens: 888, OutputTokens: 26},
		},
		// The CLI writes a call when it ends, so the call of bash, which
		// started later, comes first.
		"refused built-in tools": {
			lines: []string{kiloStepStartLine, kiloShellRefusedLine, kiloWriteRefusedLine, kiloToolStepLine, kiloAnswerStartLine, kiloAnswerLine, kiloStopLine},
			text:  "All done.", calls: []string{"write", "shell"},
			usage: &ir.ModelUsage{Calls: 2, InputTokens: 555, OutputTokens: 20},
		},
		"cached prompt": {
			lines: []string{kiloAnswerStartLine, kiloAnswerLine, kiloCachedStopLine},
			text:  "All done.",
			usage: &ir.ModelUsage{Calls: 1, InputTokens: 433, CachedInputTokens: 100, CacheWriteTokens: 20, OutputTokens: 11, ReasoningTokens: 5},
		},
		"rejected key": {
			lines: []string{kiloRejectedLine}, exitCode: 1, reason: "error", failure: "APIError: Invalid API key",
		},
		"no output": {
			lines: []string{kiloAnswerStartLine, kiloEmptyStopLine, kiloNoOutputLine}, exitCode: 1,
			reason: "error", failure: "run ended without an assistant message; the model returned no output",
			usage: &ir.ModelUsage{Calls: 1, InputTokens: 111, OutputTokens: 7},
		},
		"cut answer": {
			lines: []string{kiloAnswerStartLine, kiloAnswerLine, kiloLengthStopLine},
			text:  "All done.", reason: "turn_failed", usage: &ir.ModelUsage{Calls: 1, InputTokens: 111, OutputTokens: 7},
		},
		// A line of the last step that does not decode may be the answer.
		"lost answer": {
			lines:  []string{kiloAnswerStartLine, kiloAnswerLine[:60], kiloStopLine},
			reason: "no_result", usage: &ir.ModelUsage{Calls: 1, InputTokens: 111, OutputTokens: 7},
		},
		"failed start": {
			lines: []string{"Error: unknown option"}, exitCode: 1, reason: "exit",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			transcript, err := parseKiloStream(strings.NewReader(strings.Join(tc.lines, "\n")+"\n"), tc.exitCode)
			require.NoError(t, err)
			assert.Equal(t, tc.text, transcript.Text)
			assert.Equal(t, tc.calls, registry["kilo"].Agent.ToolCalls(transcript, nil))
			assert.Equal(t, tc.reason, transcript.Outcome.Reason)
			assert.Contains(t, transcript.Outcome.Detail, tc.failure)
			assert.Equal(t, tc.usage, transcript.Usage)
			if tc.reason == "" {
				assert.Equal(t, ir.AgentKindOK, transcript.Outcome.Kind)
			}
		})
	}
}
