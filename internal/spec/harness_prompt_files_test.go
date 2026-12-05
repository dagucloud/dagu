// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestHarnessPromptFilesLoad(t *testing.T) {
	t.Parallel()
	dag, err := LoadYAML(context.Background(), []byte(`
harness:
  provider: codex
steps:
  - id: plan
    action: harness.run
    with:
      prompt_files: [prompts/common.md, ./prompts/plan.md]
`))
	require.NoError(t, err)
	require.Len(t, dag.Steps, 1)
	step := dag.Steps[0]
	require.Equal(t, []string{"prompts/common.md", "prompts/plan.md"}, step.HarnessPromptFiles)
	require.Empty(t, step.Commands)
	require.Equal(t, "codex", step.ExecutorConfig.Config["provider"])
	require.NotContains(t, step.ExecutorConfig.Config, "prompt_files")
	require.NotContains(t, step.ExecutorConfig.Config, "prompt-files")
}

func TestHarnessPromptFilesValidation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, input string
	}{
		{"both", "prompt: hello\n      prompt_files: [a.md]"},
		{"empty", "prompt_files: []"},
		{"null", "prompt_files: null"},
		{"scalar", "prompt_files: a.md"},
		{"non-string", "prompt_files: [42]"},
		{"blank", "prompt_files: [' ']"},
		{"traversal", "prompt_files: [../a.md]"},
		{"absolute", "prompt_files: [/a.md]"},
		{"glob", "prompt_files: ['*.md']"},
		{"variable", "prompt_files: ['${FILE}']"},
		{"cleaned tilde", "prompt_files: ['./~task.md']"},
		{"cleaned space", "prompt_files: ['./ task.md']"},
		{"git component", "prompt_files: ['.git/config']"},
		{"git trailing dot", "prompt_files: ['.git./config']"},
		{"git trailing space", "prompt_files: ['prompts/.GIT /config']"},
		{"git trailing dots and spaces", "prompt_files: ['prompts/.GiT.. /config']"},
		{"parent trailing space", "prompt_files: ['.. /task.md']"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := LoadYAML(context.Background(), []byte("steps:\n  - action: harness.run\n    with:\n      provider: codex\n      "+tc.input+"\n"))
			require.Error(t, err)
			require.Contains(t, err.Error(), "prompt_files")
		})
	}
}

func TestHarnessPromptSourceRequired(t *testing.T) {
	t.Parallel()
	_, err := LoadYAML(context.Background(), []byte(`
steps:
  - action: harness.run
    with:
      provider: codex
`))
	require.ErrorContains(t, err, "with.prompt is required when with.prompt_files is not supplied")
}
