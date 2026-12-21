// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agenttools

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/dagucloud/dagu/v2/internal/ir"
	llmpkg "github.com/dagucloud/dagu/v2/internal/llm"
	"github.com/dagucloud/dagu/v2/internal/runtime/agentloop"
)

// The tool ask_user of a step with ask_user (RFC 040 "Agent-led
// conversations"): the agent puts a question to the person and ends its
// turn, and the step waits for the answer. It has the name and the input of
// the tool of agent DAGs (Spec 032).

const (
	// askUserDescription tells the agent that a question ends its turn.
	askUserDescription = "Ask the person a question when you cannot go on without their answer. " +
		"The question ends your turn: after the call, end your turn without further work. " +
		"The answer comes as the next message."
	// askUserResult is the result of a call that recorded its question.
	askUserResult = "The person will see your question. End your turn now; the answer comes as the next message."
	// questionInput is the one input of the tool.
	questionInput = "question"
)

// Questions records the questions that the agent asks through ask_user in
// one turn. It is safe for concurrent use.
type Questions struct {
	mu    sync.Mutex
	asked []string
}

// Asked reports whether the agent asked a question.
func (q *Questions) Asked() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.asked) > 0
}

// Text returns the questions in the order asked, each apart from the next
// by a blank line, or "" when the agent asked none.
func (q *Questions) Text() string {
	q.mu.Lock()
	defer q.mu.Unlock()
	return strings.Join(q.asked, "\n\n")
}

// Reset forgets the questions, for a new attempt of the turn.
func (q *Questions) Reset() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.asked = nil
}

func (q *Questions) add(question string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.asked = append(q.asked, question)
}

// WithAskUser returns a catalog that adds the tool ask_user to r, which may
// be nil. A call of the tool records its question in questions. It fails
// when a tool of r takes the name, or when the catalog would pass the
// max_tools of cfg, which may be nil for the limit of the configuration.
func (r *ToolRegistry) WithAskUser(ctx context.Context, cfg *ir.LLMConfig, questions *Questions) (*ToolRegistry, error) {
	out := &ToolRegistry{tools: make(map[string]*toolInfo), dagNames: make(map[string]string)}
	if r != nil {
		if other, taken := r.tools[agentloop.AskUserTool]; taken {
			return nil, fmt.Errorf("the tool name %q of %s is reserved for the question of ask_user", agentloop.AskUserTool, other.Source)
		}
		maps.Copy(out.tools, r.tools)
		maps.Copy(out.dagNames, r.dagNames)
		out.order = slices.Clone(r.names())
		out.skills = r.skills
	}
	out.tools[agentloop.AskUserTool] = &toolInfo{
		Name:        agentloop.AskUserTool,
		Description: askUserDescription,
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				questionInput: map[string]any{
					"type":        "string",
					"description": "What you need to know, with enough context for someone who has not followed your work.",
				},
			},
			"required": []string{questionInput},
		},
		Question: questions,
	}
	out.order = append(out.order, agentloop.AskUserTool)
	if count, limit := len(out.tools), MaxTools(ctx, cfg); count > limit {
		return nil, fmt.Errorf("the effective tool catalog has %d tools, above max_tools %d", count, limit)
	}
	return out, nil
}

// executeAskUser records the question of a call of ask_user. A call with
// no question gets an error result and records nothing.
func executeAskUser(tc llmpkg.ToolCall, questions *Questions) ir.ToolResult {
	result := ir.ToolResult{ToolCallID: tc.ID, Name: tc.Function.Name}
	var args struct {
		Question string `json:"question"`
	}
	if err := json.Unmarshal([]byte(tc.Function.Arguments), &args); err != nil || strings.TrimSpace(args.Question) == "" {
		result.Error = "the call needs a question"
		return result
	}
	questions.add(args.Question)
	result.Content = askUserResult
	return result
}
