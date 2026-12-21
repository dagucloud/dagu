// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
)

// askUserRun prepares a turn of the ask_user step step of the fake claude
// in the run of store, answering message, or the step's prompt for nil.
func askUserRun(t *testing.T, store *memoryConversations, step ir.Step, message *ir.ChatMessage, opts ...runtime.ContextOption) *cliRun {
	t.Helper()
	step.AskUser = true
	run, err := setUpStep(t, "claude", step, nil, append(opts, runtime.WithConversations(nil, store))...)
	require.NoError(t, err)
	if message != nil {
		run.exec.(executor.ChatTurnAware).SetChatMessage(*message)
	}
	return run
}

// ask calls ask_user with question on the server dagu of the MCP config of
// the CLI of run, as the CLI would, and returns the text of the result.
func ask(t *testing.T, run *cliRun, question string) string {
	t.Helper()
	data, err := os.ReadFile(argAfter(argsOf(t, run), "--mcp-config"))
	require.NoError(t, err)
	var config struct {
		MCPServers map[string]struct {
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	require.NoError(t, json.Unmarshal(data, &config))
	server := config.MCPServers["dagu"]
	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "fake", Version: "v0"}, nil)
	session, err := client.Connect(t.Context(), &mcpsdk.StreamableClientTransport{
		Endpoint: server.URL, HTTPClient: &http.Client{Transport: bearerTransport{token: server.Headers["Authorization"][len("Bearer "):]}},
		DisableStandaloneSSE: true, MaxRetries: -1,
	}, nil)
	require.NoError(t, err)
	defer func() { _ = session.Close() }()
	result, err := session.CallTool(t.Context(), &mcpsdk.CallToolParams{Name: "ask_user", Arguments: map[string]any{"question": question}})
	require.NoError(t, err)
	require.False(t, result.IsError)
	return result.Content[0].(*mcpsdk.TextContent).Text
}

// claudeConnected is the first line of the stream of claude when it reached
// the tool bridge.
const claudeConnected = `{"type":"system","subtype":"init","mcp_servers":[{"name":"dagu","status":"connected"}]}` + "\n"

// The CLI of an agent.run step with ask_user, without dags, reaches ask_user
// through the tool bridge. A turn that asks keeps the question as its reply
// and reports it; the answer is the prompt of the next turn, which resumes
// the conversation, and a turn that asks nothing reports no question.
func TestAgentAskUser(t *testing.T) {
	t.Parallel()
	store := &memoryConversations{}

	first := askUserRun(t, store, planStep(), nil)
	env, done := first.start(t, first.ctx)
	args := argsOf(t, first)
	assert.Contains(t, args, "mcp__dagu__ask_user")
	id := argAfter(args, "--session-id")
	require.NotEmpty(t, id)
	assert.Contains(t, ask(t, first, "Which database?"), "End your turn now")
	require.NoError(t, os.WriteFile(filepath.Join(conversationDir(t, first, env), id+".jsonl"), []byte("turn 1\n"), 0o600))
	first.finish(t, claudeConnected+`{"type":"result","subtype":"success","is_error":false,"result":"I asked."}`, "0")
	require.NoError(t, <-done)
	assert.True(t, first.exec.(executor.QuestionAsker).AskedQuestion())

	second := askUserRun(t, store, planStep(), &ir.ChatMessage{Content: "- Postgres", By: "alice"})
	_, done = second.start(t, second.ctx)
	args = argsOf(t, second)
	assert.Equal(t, id, argAfter(args, "--resume"))
	assert.Equal(t, "- Postgres", second.file(t, "stdin"), "an answer is never an option")
	second.finish(t, claudeConnected+claudeResult, "0")
	require.NoError(t, <-done)
	assert.False(t, second.exec.(executor.QuestionAsker).AskedQuestion())

	turns := keptTurns(t, store)
	require.Len(t, turns, 2)
	assert.Equal(t, "Which database?", turns[0].Reply)
	assert.Equal(t, "- Postgres", turns[1].Prompt)
	assert.Equal(t, "Ship it.", turns[1].Reply)
}

// The CLI of a harness.run step with ask_user gets the tool bridge as its
// only MCP server, before its own arguments, with ask_user allowed. A turn
// that asks keeps the question as its reply, and its stdout stays the
// output of the step. A CLI that never reaches the bridge fails the step.
func TestHarnessAskUser(t *testing.T) {
	t.Parallel()
	store := &memoryConversations{}
	step := ir.Step{
		Name:           "review",
		Commands:       []ir.CommandEntry{{Command: "Review."}},
		ExecutorConfig: ir.ExecutorConfig{Type: "harness", Config: map[string]any{"provider": "claude"}},
	}
	opts := []runtime.ContextOption{runtime.WithEnvVars("CLAUDE_CONFIG_DIR=" + t.TempDir())}

	run := askUserRun(t, store, step, nil, opts...)
	env, done := run.start(t, run.ctx)
	args := argsOf(t, run)
	assert.Equal(t, []string{"--strict-mcp-config", "--mcp-config"}, args[:2])
	assert.Equal(t, "mcp__dagu__ask_user", argAfter(args, "--allowedTools"))
	id := argAfter(args, "--session-id")
	require.NotEmpty(t, id)
	ask(t, run, "Which files?")
	require.NoError(t, os.WriteFile(filepath.Join(conversationDir(t, run, env), id+".jsonl"), []byte("turn 1\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(run.out, "stream"), []byte("I asked.\n"), 0o600))
	run.exit(t, "0")
	require.NoError(t, <-done)
	assert.True(t, run.exec.(executor.QuestionAsker).AskedQuestion())
	assert.Equal(t, "I asked.\n", run.stdout.String())
	turns := keptTurns(t, store)
	require.Len(t, turns, 1)
	assert.Equal(t, "Which files?", turns[0].Reply)

	missed := askUserRun(t, store, step, &ir.ChatMessage{Content: "All of them."}, opts...)
	_, done = missed.start(t, missed.ctx)
	missed.exit(t, "0")
	require.ErrorContains(t, <-done, "the CLI exited without a request to the tool bridge")
}
