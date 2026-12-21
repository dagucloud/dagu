// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// with.chat makes an agent.run or harness.run step a chat step (RFC 040).
// The key never reaches the CLI.
func TestAgentChatStep(t *testing.T) {
	t.Parallel()
	dag, err := loadAgentRun(t, t.TempDir(), `
steps:
  - id: plan
    action: agent.run
    with:
      provider: claude
      prompt: Plan the release.
      chat: true
  - id: review
    action: harness.run
    with:
      provider: claude
      prompt: Review.
      chat: true
  # Each input format here passes the prompt as text.
  - id: text
    action: harness.run
    with: { provider: claude, prompt: Review., chat: true, input_format: text }
  - id: empty
    action: harness.run
    with: { provider: claude, prompt: Review., chat: true, input_format: "" }
  - id: list
    action: harness.run
    with: { provider: claude, prompt: Review., chat: true, input_format: [stream-json, text] }
`)
	require.NoError(t, err)
	for _, step := range dag.Steps {
		assert.True(t, step.Chat, step.Name)
		assert.NotContains(t, step.ExecutorConfig.Config, "chat", step.Name)
	}
}

// A chat step is refused what keeps Dagu from holding its one conversation:
// a provider with no conversation adapter, a session, a fallback, and an
// option or variable that makes the CLI select, fork, or move a session.
func TestAgentChatStepErrors(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		yaml string
		want string
	}{
		{"provider", `
steps:
  - action: agent.run
    with: { provider: gemini, prompt: Hi., chat: true }
`, `the provider "gemini" cannot hold a conversation in agent.run; use "claude" or "codex"`},
		{"codex harness.run", `
steps:
  - action: harness.run
    with: { provider: codex, prompt: Hi., chat: true }
`, `the provider "codex" cannot hold a conversation in harness.run; use "claude"`},
		{"DAG-level harness", `
harness: { provider: claude, chat: true }
steps:
  - action: harness.run
    with: { prompt: Hi. }
`, "chat is not valid in DAG-level harness defaults"},
		{"session", `
steps:
  - action: harness.run
    with: { provider: claude, prompt: Hi., chat: true, session: abc }
`, "session is not valid in a chat step"},
		{"fallback", `
steps:
  - action: harness.run
    with: { provider: claude, prompt: Hi., chat: true, fallback: [{ provider: gemini }] }
`, "fallback is not valid in a chat step"},
		{"stream-json input", `
steps:
  - action: harness.run
    with: { provider: claude, prompt: Hi., chat: true, input_format: stream-json }
`, `option_conflict: option "--input-format" makes the CLI read its stdin`},
		{"output_schema", `
steps:
  - action: agent.run
    with: { provider: claude, prompt: Hi., chat: true }
    output_schema: { type: object, additionalProperties: false, properties: { a: { type: string } } }
`, "output_schema is not valid in a chat step"},
		{"refused option", `
steps:
  - action: harness.run
    with: { provider: claude, prompt: Hi., chat: true, continue: true }
`, `option_conflict: option "continue"`},
		{"short option", `
steps:
  - action: harness.run
    with: { provider: claude, prompt: Hi., chat: true, args: ["-r", "abc"] }
`, `short option "-r"`},
		{"option value", `
steps:
  - action: harness.run
    with: { provider: claude, prompt: Hi., chat: true, model: "--resume" }
`, `a value of option "model" starts with "-"`},
		{"env", `
steps:
  - action: agent.run
    env: [CLAUDE_CODE_RESUME_FROM_SESSION=abc]
    with: { provider: claude, prompt: Hi., chat: true }
`, "the variable CLAUDE_CODE_RESUME_FROM_SESSION can make the CLI select"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadAgentRun(t, t.TempDir(), tc.yaml)
			require.ErrorContains(t, err, tc.want)
		})
	}
}

// with.ask_user gives the agent of a chat.completion, agent.run, or
// harness.run step the tool ask_user (RFC 040). The key never reaches the
// CLI.
func TestAskUserStep(t *testing.T) {
	t.Parallel()
	dag, err := loadAgentRun(t, t.TempDir(), `
steps:
  - id: delegate
    action: agent.run
    with:
      provider: claude
      prompt: Fix the issue.
      ask_user: true
  - id: review
    action: harness.run
    with:
      provider: claude
      prompt: Review.
      ask_user: true
  - id: draft
    action: chat.completion
    with:
      provider: openai
      model: gpt-4o
      prompt: Draft the notes.
      ask_user: true
`)
	require.NoError(t, err)
	for _, step := range dag.Steps {
		assert.True(t, step.AskUser, step.Name)
		assert.False(t, step.Chat, step.Name)
		assert.NotContains(t, step.ExecutorConfig.Config, "ask_user", step.Name)
	}
}

// An ask_user step is refused beside chat, and refused what a chat step is
// refused, since the answer continues its conversation.
func TestAskUserStepErrors(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		yaml string
		want string
	}{
		{"beside chat", `
steps:
  - action: agent.run
    with: { provider: claude, prompt: Hi., chat: true, ask_user: true }
`, "chat and ask_user cannot be set together"},
		{"beside chat in chat.completion", `
steps:
  - action: chat.completion
    with: { provider: openai, model: gpt-4o, prompt: Hi., chat: true, ask_user: true }
`, "chat and ask_user cannot be set together"},
		{"provider", `
steps:
  - action: agent.run
    with: { provider: gemini, prompt: Hi., ask_user: true }
`, `the provider "gemini" cannot hold a conversation in agent.run`},
		{"codex harness.run", `
steps:
  - action: harness.run
    with: { provider: codex, prompt: Hi., ask_user: true }
`, `the provider "codex" cannot hold a conversation in harness.run`},
		{"DAG-level harness", `
harness: { provider: claude, ask_user: true }
steps:
  - action: harness.run
    with: { prompt: Hi. }
`, "ask_user is not valid in DAG-level harness defaults"},
		{"DAG-level llm", `
llm: { provider: openai, model: gpt-4o, ask_user: true }
steps:
  - action: chat.completion
    with: { prompt: Hi. }
`, "ask_user is not valid in a DAG-level llm block"},
		{"session", `
steps:
  - action: harness.run
    with: { provider: claude, prompt: Hi., ask_user: true, session: abc }
`, "session is not valid in an ask_user step"},
		{"fallback", `
steps:
  - action: harness.run
    with: { provider: claude, prompt: Hi., ask_user: true, fallback: [{ provider: gemini }] }
`, "fallback is not valid in an ask_user step"},
		{"refused option", `
steps:
  - action: harness.run
    with: { provider: claude, prompt: Hi., ask_user: true, continue: true }
`, `option_conflict: option "continue"`},
		{"DAG named ask_user", `
steps:
  - action: agent.run
    with: { provider: claude, prompt: Hi., ask_user: true, dags: [{ name: ask_user }] }
`, `the tool name "ask_user" is reserved for the question of ask_user`},
		{"stream-json input", `
steps:
  - action: harness.run
    with: { provider: claude, prompt: Hi., ask_user: true, input_format: stream-json }
`, `option_conflict: option "--input-format" makes the CLI read its stdin as other than the text of the prompt`},
		{"stream-json input in args", `
steps:
  - action: harness.run
    with: { provider: claude, prompt: Hi., ask_user: true, args: ["--input-format", "stream-json"] }
`, `option_conflict: option "--input-format" makes the CLI read its stdin`},
		{"MCP option", `
steps:
  - action: harness.run
    with: { provider: claude, prompt: Hi., ask_user: true, args: ["--mcp-config", "x.json"] }
`, `option_conflict: option "--mcp-config"`},
		{"env", `
steps:
  - action: agent.run
    env: [CLAUDE_CODE_RESUME_FROM_SESSION=abc]
    with: { provider: claude, prompt: Hi., ask_user: true }
`, "the variable CLAUDE_CODE_RESUME_FROM_SESSION can make the CLI select"},
		{"output_schema", `
steps:
  - action: chat.completion
    with: { provider: openai, model: gpt-4o, prompt: Hi., ask_user: true }
    output_schema: { type: object, properties: { a: { type: string } } }
`, "output_schema is not valid in an ask_user step"},
		{"output_schema of a custom action", `
step_types:
  triage:
    type: chat
    input_schema: { type: object, additionalProperties: false }
    output_schema: { type: object, properties: { a: { type: string } } }
    template:
      llm: { provider: openai, model: gpt-4o, ask_user: true }
      messages: [{ role: user, content: Hi. }]
steps:
  - type: triage
`, "output_schema is not valid in an ask_user step"},
		{"worker_selector", `
worker_selector: { gpu: "true" }
steps:
  - action: chat.completion
    with: { provider: openai, model: gpt-4o, prompt: Hi., ask_user: true }
`, "DAG with chat steps cannot be dispatched to workers"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadAgentRun(t, t.TempDir(), tc.yaml)
			require.ErrorContains(t, err, tc.want)
		})
	}
}
