// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/require"
)

func TestPublishSkill(t *testing.T) {
	t.Parallel()
	source, workDir := t.TempDir(), t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(source, "SKILL.md"), []byte("skill"), 0o600))
	require.NoError(t, os.Mkdir(filepath.Join(source, "references"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(source, "references", "guide.md"), []byte("guide"), 0o600))

	require.NoError(t, publishSkill(workDir, source, "implement"))
	dest := filepath.Join(workDir, ".agents", "skills", "implement")
	data, err := os.ReadFile(filepath.Join(dest, "references", "guide.md"))
	require.NoError(t, err)
	require.Equal(t, "guide", string(data))

	require.NoError(t, publishSkill(workDir, source, "implement"))
	require.NoError(t, os.WriteFile(filepath.Join(source, "SKILL.md"), []byte("different"), 0o600))
	require.ErrorContains(t, publishSkill(workDir, source, "implement"), "refusing to overwrite")
	data, err = os.ReadFile(filepath.Join(dest, "SKILL.md"))
	require.NoError(t, err)
	require.Equal(t, "skill", string(data))
}

func TestSkillPrompt(t *testing.T) {
	t.Parallel()
	prompt := skillPrompt("Implement", []ir.HarnessSkill{{Name: "test-driven-development"}})
	require.Contains(t, prompt, "Implement")
	require.Contains(t, prompt, "test-driven-development")
	require.Empty(t, configToFlags(map[string]any{"skills": []any{"ignored"}}, nil))
}
