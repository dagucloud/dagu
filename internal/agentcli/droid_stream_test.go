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

// Lines that droid 1.33.0 wrote with --output-format stream-json for a stub
// model, with the catalog of the event init, the paths, and the message of
// droidRefusedLine cut short.
const (
	droidInitLine       = `{"type":"system","subtype":"init","cwd":"/work","session_id":"125740c2-55e5-426f-90a6-ab7404990f7c","tools":["Read","LS","Execute","Edit","ApplyPatch","Grep","Glob","Create","ToolSearch"],"model":"custom:probe-model","reasoning_effort":"none"}`
	droidUserLine       = `{"type":"message","role":"user","id":"6a202283-ee52-46e0-a385-22def4e45484","text":"call the tools","timestamp":1797268823687,"session_id":"125740c2-55e5-426f-90a6-ab7404990f7c"}`
	droidSearchLine     = `{"type":"tool_call","id":"call_1a1537362acccc79_0","messageId":"de9e5abd-0bfd-4ddf-9955-6e34e1329384","toolId":"ToolSearch","toolName":"ToolSearch","parameters":{"query":"select:dagu__echo,dagu_gateway__echo"},"timestamp":1797268823712,"session_id":"125740c2-55e5-426f-90a6-ab7404990f7c"}`
	droidSearchedLine   = `{"type":"tool_result","id":"call_1a1537362acccc79_0","messageId":"e1860ab8-8807-43ae-a5a7-7bf38120b7e8","toolId":"ToolSearch","isError":false,"value":"Loaded 2 tool(s): dagu__echo, dagu_gateway__echo","timestamp":1797268823717,"session_id":"125740c2-55e5-426f-90a6-ab7404990f7c"}`
	droidBridgeLine     = `{"type":"tool_call","id":"call_d7fbbfaebe5065aa_0","messageId":"a044de30-b69c-4df2-bcd9-da55356b8738","toolId":"dagu__echo","toolName":"dagu__echo","parameters":{"text":"via bridge"},"timestamp":1797268823730,"session_id":"125740c2-55e5-426f-90a6-ab7404990f7c"}`
	droidGatewayLine    = `{"type":"tool_call","id":"call_e43b606dcf9af220_0","messageId":"5baeb5cb-8d74-43bd-995f-4a5c0a78a9e6","toolId":"dagu_gateway__echo","toolName":"dagu_gateway__echo","parameters":{"text":"via gateway"},"timestamp":1797268823747,"session_id":"125740c2-55e5-426f-90a6-ab7404990f7c"}`
	droidGatewayResLine = `{"type":"tool_result","id":"call_e43b606dcf9af220_0","messageId":"ae5db81f-5815-4118-9976-51bcdb665e02","toolId":"dagu_gateway__echo","isError":false,"value":"echo: via gateway","timestamp":1797268823750,"session_id":"125740c2-55e5-426f-90a6-ab7404990f7c"}`
	droidAnswerLine     = `{"type":"message","role":"assistant","id":"9f6727e4-47e6-4755-8b93-fc9bd5dfa0db","text":"done","timestamp":1797268823762,"session_id":"125740c2-55e5-426f-90a6-ab7404990f7c"}`
	droidCompletionLine = `{"type":"completion","finalText":"done","numTurns":4,"turnAssistantMessageCount":4,"durationMs":163,"session_id":"125740c2-55e5-426f-90a6-ab7404990f7c","timestamp":1797268823766,"usage":{"input_tokens":444,"output_tokens":28,"cache_read_input_tokens":0,"cache_creation_input_tokens":0,"factory_credits":0,"thinking_tokens":0,"by_model":{"custom:probe-model":{"input_tokens":444,"output_tokens":28,"cache_read_input_tokens":0,"cache_creation_input_tokens":0,"factory_credits":0,"thinking_tokens":0,"model_calls":4}},"ttft_ms":2},"child_usage":{"input_tokens":0,"output_tokens":0,"cache_read_input_tokens":0,"cache_creation_input_tokens":0,"factory_credits":0,"thinking_tokens":0,"by_model":{}}}`
	// droidCachedLine is the completion of two requests of
	// anthropic-messages that read and wrote the prompt cache.
	droidCachedLine = `{"type":"completion","finalText":"ok","numTurns":2,"turnAssistantMessageCount":2,"durationMs":133,"session_id":"a837acae-81c4-45c9-bce4-317ff7fb2202","timestamp":1797268091506,"usage":{"input_tokens":666,"output_tokens":22,"cache_read_input_tokens":80,"cache_creation_input_tokens":60,"factory_credits":0,"thinking_tokens":0,"by_model":{"custom:probe-model":{"input_tokens":666,"output_tokens":22,"cache_read_input_tokens":80,"cache_creation_input_tokens":60,"factory_credits":0,"thinking_tokens":0,"model_calls":2}},"ttft_ms":2.5},"child_usage":{"input_tokens":0,"output_tokens":0,"cache_read_input_tokens":0,"cache_creation_input_tokens":0,"factory_credits":0,"thinking_tokens":0,"by_model":{}}}`
	// droidReasonedLine is the completion of two requests of openai-chat
	// that read the prompt cache and reasoned.
	droidReasonedLine    = `{"type":"completion","finalText":"ok","numTurns":2,"turnAssistantMessageCount":2,"durationMs":143,"session_id":"85381056-c19c-4888-9f46-d40cb63f2cef","timestamp":1797268093049,"usage":{"input_tokens":122,"output_tokens":14,"cache_read_input_tokens":100,"cache_creation_input_tokens":0,"factory_credits":0,"thinking_tokens":6,"by_model":{"custom:probe-model":{"input_tokens":122,"output_tokens":14,"cache_read_input_tokens":100,"cache_creation_input_tokens":0,"factory_credits":0,"thinking_tokens":6,"model_calls":2}},"ttft_ms":2.5},"child_usage":{"input_tokens":0,"output_tokens":0,"cache_read_input_tokens":0,"cache_creation_input_tokens":0,"factory_credits":0,"thinking_tokens":0,"by_model":{}}}`
	droidReadLine        = `{"type":"tool_call","id":"call_94564c95b87d3c4c_0","messageId":"323dbdb6-715a-47ef-942a-cd6919bfe1f8","toolId":"Read","toolName":"Read","parameters":{"file_path":"/work/note.txt"},"timestamp":1797268825260,"session_id":"fccca533-6d76-480d-8ea6-d041f395073a"}`
	droidCreateLine      = `{"type":"tool_call","id":"call_377ade26c5371ed2_0","messageId":"ba58e2d7-d2e9-4d02-8456-958ca332ed08","toolId":"Create","toolName":"Create","parameters":{"file_path":"/work/made.txt","content":"x"},"timestamp":1797268825278,"session_id":"fccca533-6d76-480d-8ea6-d041f395073a"}`
	droidRefusedToolLine = `{"type":"tool_result","id":"call_377ade26c5371ed2_0","messageId":"a8e639d0-dce8-4271-bd9f-faa16ea028cc","toolId":"Create","isError":true,"error":{"type":"tool_error","message":"Error: Tool Create is not permitted in this exec session. Available tools: Read and ToolSearch."},"timestamp":1797268825280,"session_id":"fccca533-6d76-480d-8ea6-d041f395073a"}`
	droidExecuteLine     = `{"type":"tool_call","id":"call_151202fe45ee9212_0","messageId":"9fea2e61-34bc-40a8-8cca-7ce41d44dd85","toolId":"Execute","toolName":"Execute","parameters":{"command":"touch /work/ran.txt"},"timestamp":1797268825291,"session_id":"fccca533-6d76-480d-8ea6-d041f395073a"}`
	droidLoopErrorLine   = `{"type":"error","source":"agent_loop","message":"BYOK Error: 401 stub error 401\n\nUpstream error: stub error 401\n\nIf this persists, verify your custom model configuration in settings.","error_code":"auth_error","timestamp":1797268824256,"session_id":"dfa651fb-2fc1-4ad5-920a-4911e715bd5e"}`
	droidRejectedLine    = `{"type":"error","source":"cli","message":"BYOK Error: 401 stub error 401\n\nUpstream error: stub error 401\n\nIf this persists, verify your custom model configuration in settings.","error_code":"auth_error","turnAssistantMessageCount":0,"timestamp":1797268824260,"session_id":"dfa651fb-2fc1-4ad5-920a-4911e715bd5e","usage":{"input_tokens":0,"output_tokens":0,"cache_read_input_tokens":0,"cache_creation_input_tokens":0,"factory_credits":0,"thinking_tokens":0,"by_model":{}},"child_usage":{"input_tokens":0,"output_tokens":0,"cache_read_input_tokens":0,"cache_creation_input_tokens":0,"factory_credits":0,"thinking_tokens":0,"by_model":{}}}`
	droidThrottledLine   = `{"type":"error","source":"cli","message":"BYOK Error: 429 stub error 429\n\nUpstream error: stub error 429\n\nIf this persists, verify your custom model configuration in settings.","error_code":"rate_limit","turnAssistantMessageCount":0,"timestamp":1797257736475,"session_id":"e7805a46-555b-4d4f-a3e6-5fcb5ad2bf73","usage":{"input_tokens":0,"output_tokens":0,"cache_read_input_tokens":0,"cache_creation_input_tokens":0,"factory_credits":0,"thinking_tokens":0,"by_model":{}},"child_usage":{"input_tokens":0,"output_tokens":0,"cache_read_input_tokens":0,"cache_creation_input_tokens":0,"factory_credits":0,"thinking_tokens":0,"by_model":{}}}`
	// droidRefusedLine ends an attempt whose second request the relay
	// refused with the status 400.
	droidRefusedLine = `{"type":"error","source":"cli","message":"BYOK Error: 400 max_tool_iterations: the attempt reached max_tool_iterations","error_code":"invalid_request","turnAssistantMessageCount":1,"timestamp":1797268824776,"session_id":"32bf39b6-73b9-44f6-a55e-decb274388f2","usage":{"input_tokens":111,"output_tokens":7,"cache_read_input_tokens":0,"cache_creation_input_tokens":0,"factory_credits":0,"thinking_tokens":0,"by_model":{"custom:probe-model":{"input_tokens":111,"output_tokens":7,"cache_read_input_tokens":0,"cache_creation_input_tokens":0,"factory_credits":0,"thinking_tokens":0,"model_calls":1}},"ttft_ms":3},"child_usage":{"input_tokens":0,"output_tokens":0,"cache_read_input_tokens":0,"cache_creation_input_tokens":0,"factory_credits":0,"thinking_tokens":0,"by_model":{}}}`
)

// The stream of droid gives the final text of the event completion, the
// tools of the calls without ToolSearch, the usage of the attempt, and the
// failure kind of the error code of the CLI.
func TestDroidStream(t *testing.T) {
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
		"answer after tool calls": {
			lines: []string{
				droidInitLine, droidUserLine, droidSearchLine, droidSearchedLine, droidBridgeLine,
				droidGatewayLine, droidGatewayResLine, droidAnswerLine, droidCompletionLine,
			},
			text: "done", calls: []string{"echo", "echo"}, kind: ir.AgentKindOK,
			usage: &ir.ModelUsage{Calls: 4, InputTokens: 444, OutputTokens: 28},
		},
		"cached prompt": {
			lines: []string{droidCachedLine}, text: "ok", kind: ir.AgentKindOK,
			usage: &ir.ModelUsage{Calls: 2, InputTokens: 806, CachedInputTokens: 80, CacheWriteTokens: 60, OutputTokens: 22},
		},
		"reasoning": {
			lines: []string{droidReasonedLine}, text: "ok", kind: ir.AgentKindOK,
			usage: &ir.ModelUsage{Calls: 2, InputTokens: 222, CachedInputTokens: 100, OutputTokens: 14, ReasoningTokens: 6},
		},
		// A call that droid refuses is a call of the agent.
		"built-in tools": {
			lines: []string{droidReadLine, droidCreateLine, droidRefusedToolLine, droidExecuteLine, droidCachedLine},
			text:  "ok", calls: []string{"read", "write", "Execute"}, kind: ir.AgentKindOK,
			usage: &ir.ModelUsage{Calls: 2, InputTokens: 806, CachedInputTokens: 80, CacheWriteTokens: 60, OutputTokens: 22},
		},
		"rejected key": {
			lines: []string{droidUserLine, droidLoopErrorLine, droidRejectedLine}, exitCode: 1,
			kind: ir.AgentKindAuthRequired, reason: "auth_required", usage: &ir.ModelUsage{},
		},
		"rate limit": {
			lines: []string{droidThrottledLine}, exitCode: 1,
			kind: ir.AgentKindRateLimited, reason: "rate_limited", usage: &ir.ModelUsage{},
		},
		"refused request": {
			lines: []string{droidSearchLine, droidRefusedLine}, exitCode: 1, kind: ir.AgentKindError, reason: "invalid_request",
			usage: &ir.ModelUsage{Calls: 1, InputTokens: 111, OutputTokens: 7},
		},
		// droid refuses to start when it cannot list the tools of a server
		// of --only-tools.
		"failed start": {
			lines: []string{"Unknown tool identifier(s)"}, exitCode: 1, kind: ir.AgentKindError, reason: "exit",
		},
		// The answer is only in the event completion.
		"lost answer": {
			lines: []string{droidAnswerLine, droidCompletionLine[:60]}, kind: ir.AgentKindError, reason: "no_result",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			transcript, err := parseDroidStream(strings.NewReader(strings.Join(tc.lines, "\n")+"\n"), tc.exitCode)
			require.NoError(t, err)
			assert.Equal(t, tc.text, transcript.Text)
			assert.Equal(t, tc.calls, transcript.Calls)
			assert.Equal(t, tc.kind, transcript.Outcome.Kind)
			assert.Equal(t, tc.reason, transcript.Outcome.Reason)
			assert.Equal(t, tc.usage, transcript.Usage)
		})
	}
}
