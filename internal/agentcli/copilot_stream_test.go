// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Lines of copilot 1.0.125, cut to the fields that matter.
const (
	copilotServersLoaded = `{"type":"session.mcp_servers_loaded","ephemeral":true,"data":{"servers":[` +
		`{"name":"github-mcp-server","status":"disabled"},` +
		`{"name":"dagu","status":"connected","serverMetadata":{"instructions":null}},` +
		`{"name":"dagu_gateway","status":"failed","error":"failed to initialize MCP client"}]}}`
	copilotResultOK     = `{"type":"result","exitCode":0,"usage":{"premiumRequests":0}}`
	copilotResultFailed = `{"type":"result","exitCode":1,"usage":{"premiumRequests":0}}`
)

func copilotMessage(content string) string {
	return `{"type":"assistant.message","data":{"model":"m","content":` + content + `,"toolRequests":[],"outputTokens":45}}`
}

func copilotToolStart(tool, mcp string) string {
	return `{"type":"tool.execution_start","data":{"toolCallId":"call_1","toolName":"` + tool + `",` +
		`"arguments":{}` + mcp + `}}`
}

// The stream of copilot gives the content of the last assistant message as
// the text, and the kind of a failure from the type of the event
// session.error that the CLI writes after its retries.
func TestCopilotStream(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		stream   []string
		exitCode int
		text     string
		kind     ir.AgentFailureKind
		reason   string
	}{
		"result": {
			stream: []string{"not json", copilotServersLoaded, copilotMessage(`""`), copilotMessage(`"done"`), copilotResultOK},
			text:   "done", kind: ir.AgentKindOK,
		},
		"authentication": {
			stream: []string{
				`{"type":"session.error","data":{"errorType":"authentication","providerErrorCode":"invalid_api_key",` +
					`"message":"Authentication failed with provider (HTTP 401).","statusCode":401,"turnId":"0"}}`,
				copilotResultFailed,
			},
			exitCode: 1, kind: ir.AgentKindAuthRequired, reason: "auth_required",
		},
		"rate limit": {
			stream: []string{
				`{"type":"session.error","data":{"errorType":"rate_limit","message":"429 rate limit","statusCode":429}}`,
				copilotResultFailed,
			},
			exitCode: 1, kind: ir.AgentKindRateLimited, reason: "rate_limited",
		},
		"refused turn": {
			stream: []string{
				copilotMessage(`""`),
				`{"type":"session.error","data":{"errorType":"query","providerErrorType":"dagu_relay_error",` +
					`"message":"400 max_tool_iterations","statusCode":400,"turnId":"1"}}`,
				copilotResultFailed,
			},
			exitCode: 1, kind: ir.AgentKindError, reason: "session_error",
		},
		"exit": {
			stream:   []string{copilotMessage(`"done"`)},
			exitCode: 2, text: "done", kind: ir.AgentKindError, reason: "exit",
		},
		"no result": {
			stream: []string{copilotMessage(`"done"`)},
			text:   "done", kind: ir.AgentKindError, reason: "no_result",
		},
		// A final message that does not decode loses the answer: no earlier
		// message stands in.
		"broken final message": {
			stream: []string{copilotMessage(`"first"`), `{"type":"assistant.message","data":{"content":"cut`, copilotResultOK},
			text:   "first", kind: ir.AgentKindError, reason: "no_result",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			transcript, err := parseCopilotStream(strings.NewReader(strings.Join(tc.stream, "\n")), tc.exitCode)
			require.NoError(t, err)
			assert.Equal(t, tc.text, transcript.Text)
			assert.Equal(t, tc.kind, transcript.Outcome.Kind)
			assert.Equal(t, tc.reason, transcript.Outcome.Reason)
		})
	}
}

// tool_calls names a tool of a loopback MCP server by the name that the
// server gives it, and a tool of the CLI by its built-in tool of Spec 090. A
// call that the CLI refused, such as one of a tool that the step left out,
// is in the list.
func TestCopilotStreamToolCalls(t *testing.T) {
	t.Parallel()
	stream := strings.Join([]string{
		copilotToolStart("dagu-echo", `,"mcpServerName":"dagu","mcpToolName":"echo"`),
		copilotToolStart("dagu_gateway-docs__search", `,"mcpServerName":"dagu_gateway","mcpToolName":"docs__search"`),
		copilotToolStart("view", ""),
		copilotToolStart("apply_patch", ""),
		copilotToolStart("rg", ""),
		copilotToolStart("bash", `,"shellToolInfo":{"possiblePaths":[]}`),
		copilotToolStart("report_intent", ""),
		copilotMessage(`"done"`),
		copilotResultOK,
	}, "\n")
	transcript, err := parseCopilotStream(strings.NewReader(stream), 0)
	require.NoError(t, err)
	assert.Equal(t, []string{"echo", "docs__search", "read", "edit", "search", "shell", "report_intent"},
		registry["copilot"].Agent.ToolCalls(transcript, nil))
}

// The CLI runs on when it cannot connect to an MCP server, so the check at
// start reads its report of the servers, and an attempt that never reached
// the bridge or the gateway misses it.
func TestCopilotServerReport(t *testing.T) {
	t.Parallel()
	connected, ok := copilotWatch([]byte(copilotServersLoaded))
	require.True(t, ok)
	assert.True(t, connected[BridgeServer])
	assert.False(t, connected[GatewayServer])

	transcript, err := parseCopilotStream(strings.NewReader(copilotServersLoaded+"\n"+copilotMessage(`"done"`)+"\n"+copilotResultOK), 0)
	require.NoError(t, err)
	assert.Empty(t, copilotBridgeMissed(transcript, true))
	assert.Equal(t, "the CLI did not report the MCP gateway as connected", copilotGatewayMissed(transcript, false))
}

// The usage file of copilot gives the counts of each model of the session,
// and the attempt records their sum. Its input tokens count the cache
// tokens. A file with no model reports no usage.
func TestCopilotUsage(t *testing.T) {
	t.Parallel()
	usage, err := copilotUsage([]byte(`{"totalPremiumRequestCost":0,"modelMetrics":{
		"gpt-5":{"requests":{"count":2,"cost":0},"usage":{"inputTokens":246,"outputTokens":90,"cacheReadTokens":14,"cacheWriteTokens":3,"reasoningTokens":20}},
		"gpt-5-mini":{"requests":{"count":1,"cost":0},"usage":{"inputTokens":10,"outputTokens":5,"cacheReadTokens":0,"cacheWriteTokens":0}}}}`))
	require.NoError(t, err)
	assert.Equal(t, &ir.ModelUsage{Calls: 3, InputTokens: 256, CachedInputTokens: 14, CacheWriteTokens: 3, OutputTokens: 95, ReasoningTokens: 20}, usage)

	usage, err = copilotUsage([]byte(`{"modelMetrics":{}}`))
	require.NoError(t, err)
	assert.Nil(t, usage)
}
