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

// Lines that goose 1.63.0 wrote with --output-format stream-json.
const (
	gooseBanner   = "    __( O)>  ● new session · openai stub-model"
	gooseWarning  = "  ⚠ Failed to start extension 'dagu' (failed to initialize MCP client), continuing without it"
	gooseBridge   = `{"type":"message","message":{"id":"chatcmpl-91365b49d2","role":"assistant","created":1797256143,"content":[{"type":"toolRequest","id":"call_f717636a","toolCall":{"status":"success","value":{"name":"dagu__echo","arguments":{"text":"hi"}}},"_meta":{"goose.toolCall.providerIndex":0,"goose_extension":"dagu"}}],"metadata":{"userVisible":true,"agentVisible":true,"inference":{"provider":"openai","requestedModel":"stub-model"}}}}`
	gooseBridgeOK = `{"type":"message","message":{"id":"msg_6c14785b-5f82-45ff-acd3-2d891686968e","role":"user","created":1797256143,"content":[{"type":"toolResponse","id":"call_f717636a","toolResult":{"status":"success","value":{"content":[{"type":"text","text":"echo: {\"text\": \"hi\"}"}],"isError":false}}}],"metadata":{"userVisible":true,"agentVisible":true}}}`
	gooseGateway  = `{"type":"message","message":{"id":"msg_15f4e39296","role":"assistant","created":1797267848,"content":[{"type":"toolRequest","id":"toolu_c8c35de5","toolCall":{"status":"success","value":{"name":"dagu_gateway__docs__search","arguments":{"text":"hi"}}},"_meta":{"goose.toolCall.providerIndex":0,"goose_extension":"dagu_gateway"}}],"metadata":{"userVisible":true,"agentVisible":true,"inference":{"provider":"anthropic","requestedModel":"claude-x-1"}}}}`
	gooseWrite    = `{"type":"message","message":{"id":"chatcmpl-1b2d3f4e5a","role":"assistant","created":1797267849,"content":[{"type":"toolRequest","id":"call_a4957f01","toolCall":{"status":"success","value":{"name":"write","arguments":{"path":"/work/CREATED.txt","content":"created"}}},"_meta":{"goose.toolCall.providerIndex":0,"goose_extension":"developer"}}],"metadata":{"userVisible":true,"agentVisible":true,"inference":{"provider":"openai","requestedModel":"stub-model"}}}}`
	gooseShell    = `{"type":"message","message":{"id":"chatcmpl-6576c0291a","role":"assistant","created":1797267849,"content":[{"type":"toolRequest","id":"call_ce066de2","toolCall":{"status":"success","value":{"name":"shell","arguments":{"command":"touch /work/SHELL-RAN"}}},"_meta":{"goose.toolCall.providerIndex":0}}],"metadata":{"userVisible":true,"agentVisible":true,"inference":{"provider":"openai","requestedModel":"stub-model"}}}}`
	gooseText1    = `{"type":"message","message":{"id":"chatcmpl-e829366bd1","role":"assistant","created":1797256143,"content":[{"type":"text","text":"MCP "}],"metadata":{"userVisible":true,"agentVisible":true,"inference":{"provider":"openai","requestedModel":"stub-model"}}}}`
	gooseText2    = `{"type":"message","message":{"id":"chatcmpl-e829366bd1","role":"assistant","created":1797256143,"content":[{"type":"text","text":"done."}],"metadata":{"userVisible":true,"agentVisible":true,"inference":{"provider":"openai","requestedModel":"stub-model"}}}}`
	gooseComplete = `{"type":"complete","total_tokens":336,"input_tokens":246,"output_tokens":90,"cache_read_input_tokens":14,"cache_write_input_tokens":0}`
	// A request of final_output that goose refused, and one that it took.
	gooseOutputBad   = `{"type":"message","message":{"id":"chatcmpl-ac43fbd4b5","role":"assistant","created":1797256420,"content":[{"type":"toolRequest","id":"call_86deaafc","toolCall":{"status":"success","value":{"name":"final_output","arguments":{"wrong":1}}},"_meta":{"goose.toolCall.providerIndex":0}}],"metadata":{"userVisible":true,"agentVisible":true,"inference":{"provider":"openai","requestedModel":"stub-model"}}}}`
	gooseRefused     = `{"type":"message","message":{"id":"msg_35b71b29-6b28-4277-92d8-a8ba0730c943","role":"user","created":1797256420,"content":[{"type":"toolResponse","id":"call_86deaafc","toolResult":{"status":"error","error":"-32602: Validation failed:\n- : \"answer\" is a required property"}}],"metadata":{"userVisible":true,"agentVisible":true}}}`
	gooseOutput      = `{"type":"message","message":{"id":"chatcmpl-10a908d4db","role":"assistant","created":1797256420,"content":[{"type":"toolRequest","id":"call_28f0447a","toolCall":{"status":"success","value":{"name":"final_output","arguments":{"answer":"fixed"}}},"_meta":{"goose.toolCall.providerIndex":0}}],"metadata":{"userVisible":true,"agentVisible":true,"inference":{"provider":"openai","requestedModel":"stub-model"}}}}`
	gooseAccepted    = `{"type":"message","message":{"id":"msg_19fcc8af-d5ac-4f5f-a914-45d5b900b6fc","role":"user","created":1797256420,"content":[{"type":"toolResponse","id":"call_28f0447a","toolResult":{"status":"success","value":{"resultType":"complete","content":[],"isError":false}}}],"metadata":{"userVisible":true,"agentVisible":true}}}`
	gooseOutputText  = `{"type":"message","message":{"id":"msg_81d3d89b-1938-4e55-a5f1-e369419e2caa","role":"assistant","created":1797256420,"content":[{"type":"text","text":"{\"answer\":\"fixed\"}"}],"metadata":{"userVisible":true,"agentVisible":true}}}`
	gooseAuth        = `{"type":"message","message":{"id":"msg_3c5203ec-3922-482a-8a91-bf5b52313e31","role":"assistant","created":1797256158,"content":[{"type":"error","kind":"authentication","message":"Ran into this error: Authentication error: Authentication failed. Status: 401 Unauthorized."}],"metadata":{"userVisible":true,"agentVisible":false}}}`
	gooseAuthEnd     = `{"type":"error","error":"Ran into this error: Authentication error: Authentication failed. Status: 401 Unauthorized."}`
	gooseMaxTurns    = `{"type":"message","message":{"id":"msg_ea06c1c0-64ea-483c-a8d1-3a4dd5ab0e8c","role":"assistant","created":1797256418,"content":[{"type":"error","kind":"resourceExhausted","message":"I've reached the maximum number of actions I can do without user input. Would you like me to continue?"}],"metadata":{"userVisible":true,"agentVisible":false}}}`
	gooseMaxTurnsEnd = `{"type":"error","error":"I've reached the maximum number of actions I can do without user input. Would you like me to continue?"}`
	gooseServer      = `{"type":"message","message":{"id":"msg_1a1b0023-68c7-4695-8df2-a69fb1c23401","role":"assistant","created":1797256169,"content":[{"type":"error","kind":"other","message":"Ran into this error: Server error (500 Internal Server Error)."}],"metadata":{"userVisible":true,"agentVisible":false}}}`
	gooseServerEnd   = `{"type":"error","error":"Ran into this error: Server error (500 Internal Server Error)."}`
)

// The stream of goose gives the text of the last message of the model, in
// its parts, each tool request under the name of tool_calls, the arguments
// of final_output that goose accepted, the token counts of the session, and
// the kind of the attempt. It passes over a line that is not JSON.
func TestGooseStream(t *testing.T) {
	t.Parallel()
	usage := &ir.ModelUsage{Calls: 2, InputTokens: 246, CachedInputTokens: 14, OutputTokens: 90}
	for name, tc := range map[string]struct {
		lines      []string
		exitCode   int
		text       string
		calls      []string
		structured string
		kind       ir.AgentFailureKind
		reason     string
		usage      *ir.ModelUsage
	}{
		"answer": {
			lines: []string{gooseBanner, gooseWarning, gooseBridge, gooseBridgeOK, gooseText1, gooseText2, gooseComplete},
			text:  "MCP done.", calls: []string{"echo"}, kind: ir.AgentKindOK, usage: usage,
		},
		"tools of the gateway and of goose": {
			lines: []string{gooseGateway, gooseWrite, gooseShell, gooseText1, gooseComplete},
			text:  "MCP ", calls: []string{"docs__search", "write", "shell"}, kind: ir.AgentKindOK,
			usage: &ir.ModelUsage{Calls: 4, InputTokens: 246, CachedInputTokens: 14, OutputTokens: 90},
		},
		"structured result": {
			lines: []string{gooseOutputBad, gooseRefused, gooseOutput, gooseAccepted, gooseOutputText, gooseComplete},
			text:  `{"answer":"fixed"}`, structured: `{"answer":"fixed"}`, kind: ir.AgentKindOK, usage: usage,
		},
		// A request of final_output that goose refused is no result.
		"refused structured result": {
			lines: []string{gooseOutputBad, gooseRefused, gooseMaxTurns, gooseMaxTurnsEnd}, exitCode: 1,
			kind: ir.AgentKindError, reason: "max_tool_iterations",
		},
		// A text before a later tool request is not the answer.
		"no final answer": {
			lines: []string{gooseText1, gooseBridge, gooseComplete},
			calls: []string{"echo"}, kind: ir.AgentKindError, reason: "no_result", usage: usage,
		},
		"authentication": {
			lines: []string{gooseBanner, gooseAuth, gooseAuthEnd}, exitCode: 1,
			kind: ir.AgentKindAuthRequired, reason: "auth_required",
		},
		"server error": {
			lines: []string{gooseServer, gooseServerEnd}, exitCode: 1, kind: ir.AgentKindError, reason: "turn_failed",
		},
		"no complete": {
			lines: []string{gooseText1}, text: "MCP ", kind: ir.AgentKindError, reason: "no_result",
		},
		"exit": {
			lines: []string{gooseBanner}, exitCode: 2, kind: ir.AgentKindError, reason: "exit",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			transcript, err := parseGooseStream(strings.NewReader(strings.Join(tc.lines, "\n")+"\n"), tc.exitCode)
			require.NoError(t, err)
			assert.Equal(t, tc.text, transcript.Text)
			assert.Equal(t, tc.calls, registry["goose"].Agent.ToolCalls(transcript, nil))
			assert.Equal(t, tc.structured, string(transcript.Structured))
			assert.Equal(t, tc.kind, transcript.Outcome.Kind)
			assert.Equal(t, tc.reason, transcript.Outcome.Reason)
			assert.Equal(t, tc.usage, transcript.Usage)
		})
	}
}
