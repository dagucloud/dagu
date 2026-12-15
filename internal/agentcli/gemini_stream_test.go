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

// The text result is the answer of the last model turn, which the CLI
// writes in parts after the results of the tools; tool_calls names each
// call of the model as the step knows the tool. A failed model request ends
// with an exit code of its HTTP status, a turn with no answer ends with the
// code 0, and a line of the answer that Dagu cannot read loses the answer.
func TestGeminiStream(t *testing.T) {
	t.Parallel()
	// Lines in the form that gemini 0.73.0 writes with --output-format
	// stream-json.
	const (
		start        = `{"type":"init","timestamp":"2026-12-14T17:23:29.427Z","session_id":"6d399bc7-ce83-4a4f-bb08-29ca35a1730a","model":"e2e-model"}`
		prompt       = `{"type":"message","timestamp":"2026-12-14T17:23:29.428Z","role":"user","content":"e2e prompt"}`
		narrate      = `{"type":"message","timestamp":"2026-12-14T17:23:29.440Z","role":"assistant","content":"I will look it up.","delta":true}`
		bridgeCall   = `{"type":"tool_use","timestamp":"2026-12-14T17:23:29.445Z","tool_name":"mcp_dagu_echo","tool_id":"mcp_dagu_echo__mcp_dagu_echo_1797269009435_0","parameters":{"text":"via bridge"}}`
		bridgeDone   = `{"type":"tool_result","timestamp":"2026-12-14T17:23:29.464Z","tool_id":"mcp_dagu_echo__mcp_dagu_echo_1797269009435_0","status":"success","output":"ECHO:via bridge"}`
		gatewayCall  = `{"type":"tool_use","timestamp":"2026-12-14T17:23:29.467Z","tool_name":"mcp_dagu-gateway_docs__search","tool_id":"mcp_dagu-gateway_docs__search__mcp_dagu-gateway_docs__search_1797269009467_0","parameters":{"text":"via gateway"}}`
		gatewayDone  = `{"type":"tool_result","timestamp":"2026-12-14T17:23:29.469Z","tool_id":"mcp_dagu-gateway_docs__search__mcp_dagu-gateway_docs__search_1797269009467_0","status":"success","output":"ECHO:via gateway"}`
		shellCall    = `{"type":"tool_use","timestamp":"2026-12-14T17:24:01.101Z","tool_name":"run_shell_command","tool_id":"run_shell_command__run_shell_command_1797269041101_0","parameters":{"command":"echo bad thing"}}`
		shellDenied  = `{"type":"tool_result","timestamp":"2026-12-14T17:24:01.102Z","tool_id":"run_shell_command__run_shell_command_1797269041101_0","status":"error","output":"Tool execution denied by policy.","error":{"type":"policy_violation","message":"Tool execution denied by policy."}}`
		part1        = `{"type":"message","timestamp":"2026-12-14T17:23:24.193Z","role":"assistant","content":"hell","delta":true}`
		part2        = `{"type":"message","timestamp":"2026-12-14T17:23:24.194Z","role":"assistant","content":"o from the stub","delta":true}`
		answered     = `{"type":"result","timestamp":"2026-12-14T17:23:29.471Z","status":"success","stats":{"total_tokens":321,"input_tokens":300,"output_tokens":21,"cached":120,"input":180,"duration_ms":44,"tool_calls":3,"models":{"e2e-model":{"total_tokens":321,"input_tokens":300,"output_tokens":21,"cached":120,"input":180}}}}`
		noTokens     = `"stats":{"total_tokens":0,"input_tokens":0,"output_tokens":0,"cached":0,"input":0,"duration_ms":0,"tool_calls":0,"models":{"e2e-model":{"total_tokens":0,"input_tokens":0,"output_tokens":0,"cached":0,"input":0}}}}`
		unauthorized = `{"type":"result","timestamp":"2026-12-14T17:23:35.567Z","status":"error","error":{"type":"Error","message":"[API Error: stub error 401]"},` + noTokens
		rateLimited  = `{"type":"result","timestamp":"2026-12-14T17:23:36.406Z","status":"error","error":{"type":"Error","message":"[API Error: stub error 429]\nPlease wait and try again later. To increase your limits, request a quota increase through AI Studio, or switch to another /auth method"},` + noTokens
		turnLimit    = `{"type":"result","timestamp":"2026-12-14T17:23:38.152Z","status":"error","error":{"type":"FatalTurnLimitedError","message":"Reached max session turns for this session. Increase the number of turns by specifying maxSessionTurns in settings.json."},"stats":{"total_tokens":107,"input_tokens":100,"output_tokens":7,"cached":0,"input":100,"duration_ms":0,"tool_calls":1,"models":{"e2e-model":{"total_tokens":107,"input_tokens":100,"output_tokens":7,"cached":0,"input":100}}}}`
		noFinish     = `{"type":"error","timestamp":"2026-12-14T17:23:37.257Z","severity":"error","message":"Model stream ended without a finish reason."}`
		noAnswer     = `{"type":"result","timestamp":"2026-12-14T17:23:37.257Z","status":"error",` + noTokens
	)
	tests := []struct {
		name    string
		lines   []string
		exit    int
		outcome Outcome
		text    string
		calls   []string
		usage   *ir.ModelUsage
	}{{
		name: "answer after tools",
		lines: []string{start, prompt, narrate, bridgeCall, bridgeDone, gatewayCall, gatewayDone,
			shellCall, shellDenied, part1, part2, answered},
		outcome: Outcome{Kind: ir.AgentKindOK},
		text:    "hello from the stub",
		calls:   []string{"echo", "docs__search", "shell"},
		usage:   &ir.ModelUsage{InputTokens: 300, CachedInputTokens: 120, OutputTokens: 21},
	}, {
		name:    "unauthorized",
		lines:   []string{start, prompt, unauthorized},
		exit:    145,
		outcome: Outcome{Kind: ir.AgentKindAuthRequired, Reason: "auth_required"},
	}, {
		name:    "rate limited",
		lines:   []string{start, prompt, rateLimited},
		exit:    173,
		outcome: Outcome{Kind: ir.AgentKindRateLimited, Reason: "rate_limited"},
	}, {
		name:    "turn limit",
		lines:   []string{start, prompt, bridgeCall, bridgeDone, turnLimit},
		exit:    53,
		outcome: Outcome{Kind: ir.AgentKindError, Reason: "max_tool_iterations"},
		calls:   []string{"echo"},
		usage:   &ir.ModelUsage{InputTokens: 100, OutputTokens: 7},
	}, {
		name:    "no finish reason",
		lines:   []string{start, prompt, part1, part2, noFinish, noAnswer},
		outcome: Outcome{Kind: ir.AgentKindError, Reason: "turn_failed"},
		text:    "hello from the stub",
	}, {
		name:    "lost part",
		lines:   []string{start, prompt, part1, `{"type":"message","role":"assistant","content":["o from the stub"],"delta":true}`, answered},
		outcome: Outcome{Kind: ir.AgentKindError, Reason: "no_result"},
		text:    "hell",
		usage:   &ir.ModelUsage{InputTokens: 300, CachedInputTokens: 120, OutputTokens: 21},
	}, {
		name:    "no result",
		lines:   []string{start, prompt},
		exit:    1,
		outcome: Outcome{Kind: ir.AgentKindError, Reason: "exit"},
	}}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			transcript, err := parseGeminiStream(strings.NewReader(strings.Join(tt.lines, "\n")+"\n"), tt.exit)
			require.NoError(t, err)
			assert.Equal(t, tt.outcome.Kind, transcript.Outcome.Kind)
			assert.Equal(t, tt.outcome.Reason, transcript.Outcome.Reason, transcript.Outcome.Detail)
			assert.Equal(t, tt.text, transcript.Text)
			assert.Equal(t, tt.calls, registry["gemini"].Agent.ToolCalls(transcript, nil))
			assert.Equal(t, tt.usage, transcript.Usage)
		})
	}
}
