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
      provider: codex
      skills:
        - source: owner/repo
          name: implement
      prompt: Implement
`))
	require.ErrorContains(t, err, "OpenCode")
}
