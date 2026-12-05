// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"context"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/require"
)

func TestHarnessSkillsInferNode(t *testing.T) {
	t.Parallel()
	dag, err := LoadYAML(context.Background(), []byte(`
tools:
  - cli/cli@v2.80.0
steps:
  - id: implement
    action: harness.run
    with:
      provider: opencode
      skills:
        - source: owner/repo@0123456789abcdef0123456789abcdef01234567
          name: test-driven-development
      prompt: Implement
`))
	require.NoError(t, err)
	require.NotNil(t, dag.Tools)
	require.Len(t, dag.Tools.Packages, 2)
	require.Equal(t, "cli/cli", dag.Tools.Packages[0].Package)
	require.Equal(t, "nodejs/node", dag.Tools.Packages[1].Package)
	require.Equal(t, ir.HarnessSkillNodeVersion, dag.Tools.Packages[1].Version)
	require.Equal(t, []string{"node", "npm", "npx"}, dag.Tools.Packages[1].Commands)
}

func TestHarnessSkillsOptional(t *testing.T) {
	t.Parallel()
	dag, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: implement
    action: harness.run
    with:
      provider: opencode
      prompt: Implement
`))
	require.NoError(t, err)
	require.Nil(t, dag.Tools)
}

func TestHarnessSkillsInvalid(t *testing.T) {
	t.Parallel()
	for _, declaration := range []string{
		"skills: nope",
		"skills: [{source: owner/repo, name: '../skill'}]",
		"skills: [{source: '--global', name: skill}]",
		"skills: [{source: owner/repo, name: skill, unexpected: true}]",
		"skills: [{source: owner/repo, name: skill}, {source: other/repo, name: skill}]",
	} {
		t.Run(declaration, func(t *testing.T) {
			_, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: implement
    action: harness.run
    with:
      provider: opencode
      prompt: Implement
      `+declaration))
			require.Error(t, err)
		})
	}
}

func TestHarnessSkillsUnsupportedProvider(t *testing.T) {
	t.Parallel()
	_, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: implement
    action: harness.run
    with:
      provider: aider
      skills:
        - source: owner/repo
          name: implement
      prompt: Implement
`))
	require.ErrorContains(t, err, "not supported for provider")
}

func TestHarnessSkillsProviders(t *testing.T) {
	t.Parallel()
	for _, provider := range []string{"amp", "claude", "cline", "codex", "copilot", "cursor", "droid", "gemini", "goose", "kilo", "kiro", "opencode", "pi", "qwen"} {
		t.Run(provider, func(t *testing.T) {
			_, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: implement
    action: harness.run
    with:
      provider: `+provider+`
      skills:
        - source: owner/repo
          name: implement
      fallback:
        - provider: claude
        - provider: codex
      prompt: Implement
`))
			require.NoError(t, err)
		})
	}
}

func TestHarnessSkillsUnsupportedFallback(t *testing.T) {
	t.Parallel()
	_, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: implement
    action: harness.run
    with:
      provider: claude
      skills:
        - source: owner/repo
          name: implement
      fallback:
        - provider: deepseek
      prompt: Implement
`))
	require.ErrorContains(t, err, "not supported for provider")
}

func TestHarnessSkillsInferNodeInForeach(t *testing.T) {
	t.Parallel()
	dag, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: loop
    foreach:
      items: [one]
      steps:
        - id: implement
          action: harness.run
          with:
            provider: codex
            skills:
              - source: owner/repo
                name: implement
            prompt: Implement
`))
	require.NoError(t, err)
	require.NotNil(t, dag.Tools)
	require.Len(t, dag.Tools.Packages, 1)
	require.Equal(t, "nodejs/node", dag.Tools.Packages[0].Package)
}

func TestHarnessSkillsCustomRegistry(t *testing.T) {
	t.Parallel()
	registry := &ir.ToolRegistry{Type: "local", Path: "/tmp/registry.yaml"}
	dag := &ir.DAG{Tools: &ir.ToolConfig{
		Registry: registry,
		Packages: []ir.ToolPackage{{Package: "example/tool", Version: "v1.0.0"}},
	}}
	require.NoError(t, addHarnessSkillNode(dag))
	require.Equal(t, registry, dag.Tools.Registry)
	require.Empty(t, dag.Tools.Packages[0].Registry)
	require.Equal(t, ir.HarnessSkillRegistry(registry), dag.Tools.Packages[1].Registry)
}

func TestHarnessSkillsInferNodeWithUnrelatedContainer(t *testing.T) {
	t.Parallel()
	dag, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: implement
    action: harness.run
    with:
      provider: codex
      skills:
        - source: owner/repo
          name: implement
      prompt: Implement
  - id: unrelated
    run: echo hello
    container:
      image: alpine:3.20
`))
	require.NoError(t, err)
	require.NotNil(t, dag.Tools)
	require.Len(t, dag.Tools.Packages, 1)
	require.True(t, dag.Tools.Packages[0].InferredForHarnessSkills)
	require.NotNil(t, dag.Steps[1].Container)
}
