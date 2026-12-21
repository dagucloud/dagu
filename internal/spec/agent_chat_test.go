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

// with.conversation names a conversation that agent.run and harness.run
// steps of one provider continue in turn, beside chat or alone. The key
// never reaches the CLI. Steps ordered through another step, or through a
// reference to the output of an earlier one, are in turn.
func TestConversationSteps(t *testing.T) {
	t.Parallel()
	dag, err := loadAgentRun(t, t.TempDir(), `
type: graph
steps:
  - id: plan
    action: agent.run
    with: { provider: claude, prompt: Plan., chat: true, conversation: main }
  - id: build
    depends: [plan]
    run: make
  - id: implement
    action: harness.run
    depends: [build]
    with: { provider: claude, prompt: Implement., conversation: main }
  - id: review
    action: agent.run
    output: REVIEW
    with: { provider: claude, prompt: "Review ${steps.implement.outputs.stdout}.", conversation: main }
`)
	require.NoError(t, err)
	assert.True(t, dag.Steps[0].Chat)
	for _, step := range []int{0, 2} {
		assert.Equal(t, "main", dag.Steps[step].Conversation)
		assert.NotContains(t, dag.Steps[step].ExecutorConfig.Config, "conversation")
	}
	assert.False(t, dag.Steps[2].Chat)
}

// A step that names a conversation is refused what a chat step is refused,
// and the steps of one conversation must share a provider and be ordered.
func TestConversationStepErrors(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		yaml string
		want string
	}{
		{"name", `
steps:
  - action: agent.run
    with: { provider: claude, prompt: Hi., conversation: "a/b" }
`, "conversation must be a name of 1 to 64 letters"},
		{"provider", `
steps:
  - action: harness.run
    with: { provider: codex, prompt: Hi., conversation: main }
`, `the provider "codex" cannot hold a conversation in harness.run; use "claude"`},
		{"session", `
steps:
  - action: harness.run
    with: { provider: claude, prompt: Hi., conversation: main, session: abc }
`, "session is not valid in a conversation step"},
		{"fallback", `
steps:
  - action: harness.run
    with: { provider: claude, prompt: Hi., conversation: main, fallback: [{ provider: gemini }] }
`, "fallback is not valid in a conversation step"},
		{"refused option", `
steps:
  - action: harness.run
    with: { provider: claude, prompt: Hi., conversation: main, args: ["--resume", "abc"] }
`, `option_conflict: option "--resume"`},
		{"env", `
steps:
  - action: agent.run
    env: [CLAUDE_CODE_RESUME_FROM_SESSION=abc]
    with: { provider: claude, prompt: Hi., conversation: main }
`, "the variable CLAUDE_CODE_RESUME_FROM_SESSION can make the CLI select"},
		{"DAG-level harness", `
harness: { provider: claude, conversation: main }
steps:
  - action: harness.run
    with: { prompt: Hi. }
`, "conversation is not valid in DAG-level harness defaults"},
		{"fallback entry", `
steps:
  - action: harness.run
    with: { provider: claude, prompt: Hi., fallback: [{ provider: claude, conversation: main }] }
`, "declare conversation on the step itself"},
		{"providers", `
steps:
  - id: plan
    action: agent.run
    with: { provider: claude, prompt: Hi., conversation: main }
  - id: implement
    action: agent.run
    depends: [plan]
    with: { provider: codex, prompt: Hi., conversation: main }
`, `steps "plan" and "implement" name the conversation "main" with the providers "claude" and "codex"`},
		{"unordered", `
steps:
  - id: plan
    action: agent.run
    with: { provider: claude, prompt: Hi., conversation: main }
  - id: build
    depends: [plan]
    run: make
  - id: review
    action: agent.run
    depends: [plan]
    with: { provider: claude, prompt: Hi., conversation: main }
  - id: implement
    action: harness.run
    depends: [build]
    with: { provider: claude, prompt: Hi., conversation: main }
`, `steps "review" and "implement" name the conversation "main" and could run at once`},
		{"handler", `
handler_on:
  exit:
    action: agent.run
    with: { provider: claude, prompt: Hi., conversation: main }
steps:
  - run: "true"
`, "conversation steps cannot be used in handler_on.exit"},
		{"handler foreach", `
handler_on:
  exit:
    foreach:
      items: [a, b]
      steps:
        - id: review
          action: harness.run
          with: { provider: claude, prompt: Hi., conversation: main }
steps:
  - run: "true"
`, "conversation steps cannot be used in handler_on.exit"},
		{"DAG-level fallback", `
harness: { provider: claude, fallback: [{ provider: claude, conversation: main }] }
steps:
  - run: "true"
`, "declare conversation on the step itself"},
		{"foreach", `
steps:
  - id: each
    foreach:
      items: [a, b]
      steps:
        - id: review
          action: agent.run
          with: { provider: claude, prompt: Hi., conversation: main }
`, "conversation steps cannot be used inside foreach.steps"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadAgentRun(t, t.TempDir(), tc.yaml)
			require.ErrorContains(t, err, tc.want)
		})
	}
}
