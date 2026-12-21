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
