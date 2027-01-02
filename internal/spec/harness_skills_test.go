// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"context"
	"testing"

	"github.com/dagucloud/dagu/v3/internal/ir"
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

func TestHarnessSkillSourceRevisions(t *testing.T) {
	t.Parallel()
	for _, source := range []string{
		"owner/repo",
		"owner/repo@v1.2.3",
		"owner/repo@release/v1.2.3+build",
		"owner/repo@0123456789abcdef0123456789abcdef01234567",
	} {
		t.Run(source, func(t *testing.T) {
			dag, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: implement
    action: harness.run
    with:
      provider: opencode
      skills:
        - source: `+source+`
          name: implement
      prompt: Implement
`))
			require.NoError(t, err)
			require.NotNil(t, dag.Tools)
		})
	}
}

func TestHarnessSkillsInvalid(t *testing.T) {
	t.Parallel()
	for _, declaration := range []string{
		"skills: nope",
		"skills: [{source: owner/repo, name: '../skill'}]",
		"skills: [{source: '--global', name: skill}]",
		"skills: [{source: owner/repo@, name: skill}]",
		"skills: [{source: owner/.., name: skill}]",
		"skills: [{source: owner/., name: skill}]",
		"skills: [{source: owner/repo@abcdef1, name: skill}]",
		"skills: [{source: owner/repo@v1..2, name: skill}]",
		"skills: [{source: owner/repo@v1.lock, name: skill}]",
		"skills: [{source: owner/repo@v1/../v2, name: skill}]",
		"skills: [{source: 'owner/repo@v1:refs/heads/main', name: skill}]",
		"skills: [{source: 'owner/repo@v1^0', name: skill}]",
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

func TestHarnessSkillsOneSourcePerName(t *testing.T) {
	t.Parallel()
	_, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: plan
    action: harness.run
    with:
      provider: opencode
      skills: [{source: owner/repo, name: skill}]
      prompt: Plan
  - id: implement
    action: harness.run
    with:
      provider: opencode
      skills: [{source: owner/repo@v2, name: skill}]
      prompt: Implement
`))
	require.ErrorContains(t, err, "one source per skill name")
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
	for _, provider := range []string{"amp", "antigravity", "claude", "cline", "codex", "copilot", "cursor", "droid", "gemini", "goose", "grok", "kilo", "kiro", "opencode", "pi", "qwen"} {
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

func TestHarnessSkillsInferOnlyFromEffectiveHandlers(t *testing.T) {
	t.Parallel()
	base := []byte(`
handler_on:
  success:
    action: harness.run
    with:
      provider: codex
      skills:
        - source: owner/repo
          name: implement
      prompt: Implement
`)
	child := []byte("steps:\n  - run: echo done\n")
	dag, err := LoadYAML(context.Background(), child, WithBaseConfigContent(base))
	require.NoError(t, err)
	require.NotNil(t, dag.HandlerOn.Success)
	require.True(t, dag.Tools.HasOnlyInferredHarnessSkills())

	dag, err = LoadYAML(context.Background(), child, WithBaseConfigContent(base), WithSkipBaseHandlers())
	require.NoError(t, err)
	require.Nil(t, dag.HandlerOn.Success)
	require.Nil(t, dag.Tools)

	containerChild := append([]byte("container: {image: alpine}\n"), child...)
	dag, err = LoadYAML(context.Background(), containerChild, WithBaseConfigContent(base), WithSkipBaseHandlers())
	require.NoError(t, err)
	require.Nil(t, dag.Tools)
	require.NotNil(t, dag.Container)

	explicitBase := append([]byte("tools: [cli/cli@v2.80.0]\n"), base...)
	dag, err = LoadYAML(context.Background(), child, WithBaseConfigContent(explicitBase), WithSkipBaseHandlers())
	require.NoError(t, err)
	require.NotNil(t, dag.Tools)
	require.Len(t, dag.Tools.Packages, 1)
	require.Equal(t, "cli/cli", dag.Tools.Packages[0].Package)

	// Handler overrides are field-wise merges, not wholesale replacements.
	// Changing only the command retains the inherited harness and its skills.
	overrideChild := append([]byte("handler_on:\n  success:\n    run: echo replaced\n"), child...)
	dag, err = LoadYAML(context.Background(), overrideChild, WithBaseConfigContent(base))
	require.NoError(t, err)
	require.NotNil(t, dag.HandlerOn.Success)
	require.Equal(t, "harness", dag.HandlerOn.Success.ExecutorConfig.Type)
	require.Contains(t, dag.HandlerOn.Success.ExecutorConfig.Config, "skills")
	require.True(t, dag.Tools.HasOnlyInferredHarnessSkills())

	clearChild := append([]byte("handler_on:\n  success:\n    action: harness.run\n    with:\n      provider: codex\n      prompt: Continue without skills\n      skills: []\n"), child...)
	dag, err = LoadYAML(context.Background(), clearChild, WithBaseConfigContent(base))
	require.NoError(t, err)
	require.NotNil(t, dag.HandlerOn.Success)
	raw, ok := dag.HandlerOn.Success.ExecutorConfig.Config["skills"]
	require.True(t, ok)
	skills, err := ir.ParseHarnessSkills(raw)
	require.NoError(t, err)
	require.Empty(t, skills)
	require.Nil(t, dag.Tools)
}

func TestHarnessSkillsRejectFallbackOnlyDeclarations(t *testing.T) {
	t.Parallel()
	for _, primary := range []string{"", "      skills: []\n", "      skills: [{source: owner/repo, name: implement}]\n"} {
		_, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: implement
    action: harness.run
    with:
      provider: claude
      prompt: Implement
`+primary+`      fallback:
        - provider: codex
          skills:
            - source: owner/repo
              name: implement
`))
		require.ErrorContains(t, err, "declare skills on the step, not the fallback")
	}
}

func TestParseHarnessSkillsDotRepo(t *testing.T) {
	t.Parallel()
	skills, err := ir.ParseHarnessSkills([]any{map[string]any{"source": "owner/.github@v1.0.0", "name": "skill"}})
	require.NoError(t, err)
	require.Equal(t, "owner/.github@v1.0.0", skills[0].Source)
}

func TestHarnessSkillsParam(t *testing.T) {
	t.Parallel()
	dag, err := LoadYAML(context.Background(), []byte(`
params:
  - skills: '[]'
steps:
  - id: implement
    action: harness.run
    with:
      provider: opencode
      skills: ${skills}
      prompt: Implement
`))
	require.NoError(t, err)
	require.NotNil(t, dag.Tools)
	require.Equal(t, "nodejs/node", dag.Tools.Packages[0].Package)
}

func TestHarnessSkillsParamContainer(t *testing.T) {
	t.Parallel()
	_, err := LoadYAML(context.Background(), []byte(`
container:
  image: alpine
steps:
  - id: implement
    action: harness.run
    with:
      provider: opencode
      skills: ${skills}
      prompt: Implement
`))
	require.ErrorContains(t, err, "host-local")
}
