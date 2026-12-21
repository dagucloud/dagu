// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package chat

import (
	"bytes"
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/ir"
	llmpkg "github.com/dagucloud/dagu/v2/internal/llm"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
)

// askUserCall is a call of ask_user with the arguments args.
func askUserCall(id, args string) llmpkg.ToolCall {
	return llmpkg.ToolCall{ID: id, Type: "function", Function: llmpkg.ToolCallFunction{Name: "ask_user", Arguments: args}}
}

// The model of a step with ask_user gets the tool ask_user. The response
// that calls it ends the turn once its calls have results: the questions,
// in their order, are the reply of the turn, which the next user message
// answers. A response with no call ends the turn without a question.
func TestAskUser(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		response *llmpkg.ChatResponse
		asked    bool
		reply    string
		messages int
	}{
		{name: "asks", response: &llmpkg.ChatResponse{ToolCalls: []llmpkg.ToolCall{
			askUserCall("call-1", `{"question":"Which database?"}`),
			askUserCall("call-2", `{"question":"Which region?"}`),
		}}, asked: true, reply: "Which database?\n\nWhich region?", messages: 5},
		{name: "no question", response: &llmpkg.ChatResponse{Content: "Fixed."}, reply: "Fixed.", messages: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := &ir.LLMConfig{Provider: "openai", Model: "gpt-4o"}
			step := ir.Step{Name: "fix", AskUser: true, LLM: cfg, Messages: []ir.PromptMessage{{Role: ir.LLMRoleUser, Content: "Fix it."}}}
			ctx := chatRuntimeContext(t, nil)
			exec, err := newChatExecutor(ctx, step)
			require.NoError(t, err)
			e := exec.(*Executor)
			var requests []*llmpkg.ChatRequest
			e.newProvider = func(context.Context, *ir.LLMConfig) (llmpkg.Provider, error) {
				return &mockProvider{chatFunc: func(_ context.Context, req *llmpkg.ChatRequest) (*llmpkg.ChatResponse, error) {
					requests = append(requests, req)
					return tc.response, nil
				}}, nil
			}
			var stdout bytes.Buffer
			e.SetStdout(&stdout)

			require.NoError(t, e.Run(ctx))
			require.Len(t, requests, 1, "a question ends the turn with no further request")
			require.Len(t, requests[0].Tools, 1)
			tool := requests[0].Tools[0].Function
			assert.Equal(t, "ask_user", tool.Name)
			assert.Equal(t, []string{"question"}, tool.Parameters["required"])
			assert.Equal(t, tc.asked, exec.(executor.QuestionAsker).AskedQuestion())
			assert.Equal(t, tc.reply+"\n", stdout.String())
			messages := e.GetMessages()
			require.Len(t, messages, tc.messages)
			last := messages[len(messages)-1]
			assert.Equal(t, ir.LLMRoleAssistant, last.Role)
			assert.Equal(t, tc.reply, last.Content)
			if tc.asked {
				assert.Equal(t, ir.LLMRoleTool, messages[2].Role)
				assert.Contains(t, messages[2].Content, "End your turn now")
			}
		})
	}
}

// A tool of the step cannot take the name ask_user.
func TestAskUserReservedName(t *testing.T) {
	t.Parallel()
	step := ir.Step{AskUser: true, LLM: &ir.LLMConfig{ToolEntries: []ir.ToolEntry{{Kind: ir.ToolEntryDAG, Name: "ask_user", DAG: "question"}}}}
	require.ErrorContains(t, validateStep(step), `the tool name "ask_user" is reserved for the question of ask_user`)
}
