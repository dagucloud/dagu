// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/require"
)

func TestPublishSkill(t *testing.T) {
	t.Parallel()
	source, workDir := t.TempDir(), t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(source, "SKILL.md"), []byte("skill"), 0o600))
	require.NoError(t, os.Mkdir(filepath.Join(source, "references"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(source, "references", "guide.md"), []byte("guide"), 0o600))

	require.NoError(t, publishSkill(context.Background(), workDir, source, ".agents", "implement"))
	dest := filepath.Join(workDir, ".agents", "skills", "implement")
	data, err := fileutil.ReadFile(filepath.Join(dest, "references", "guide.md"))
	require.NoError(t, err)
	require.Equal(t, "guide", string(data))

	require.NoError(t, publishSkill(context.Background(), workDir, source, ".agents", "implement"))
	require.NoError(t, os.WriteFile(filepath.Join(source, "SKILL.md"), []byte("different"), 0o600))
	require.ErrorContains(t, publishSkill(context.Background(), workDir, source, ".agents", "implement"), "refusing to overwrite")
	data, err = fileutil.ReadFile(filepath.Join(dest, "SKILL.md"))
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

func TestSkillProviderMapping(t *testing.T) {
	t.Parallel()
	for provider, agent := range map[string]string{
		"amp": "amp", "claude": "claude-code", "cline": "cline",
		"codex": "codex", "copilot": "github-copilot", "cursor": "cursor",
		"droid": "droid", "gemini": "gemini-cli", "goose": "goose",
		"kilo": "kilo", "kiro": "kiro-cli", "opencode": "opencode",
		"pi": "pi", "qwen": "qwen-code",
	} {
		t.Run(provider, func(t *testing.T) {
			cfg := providerConfig{name: provider}
			require.NoError(t, configureSkillProvider(&cfg))
			require.Equal(t, agent, cfg.skillAgent)
		})
	}
	require.Error(t, configureSkillProvider(&providerConfig{name: "aider"}))
	require.Error(t, configureSkillProvider(&providerConfig{name: "deepseek"}))
	require.Error(t, configureSkillProvider(&providerConfig{name: "claude", definition: &ir.HarnessDefinition{}}))
	require.Error(t, configureSkillProvider(&providerConfig{name: "opencode", required: true}))
}

func TestStagedSkillRoots(t *testing.T) {
	t.Parallel()
	staging, workDir := t.TempDir(), t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(staging, "skills-lock.json"), []byte("{}"), 0o600))
	for _, root := range []string{".agents", ".claude", ".factory"} {
		source := filepath.Join(staging, root, "skills", "implement")
		require.NoError(t, os.MkdirAll(source, 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(source, "SKILL.md"), []byte("skill"), 0o600))
	}
	roots, err := stagedSkillRoots(staging, "implement")
	require.NoError(t, err)
	require.Equal(t, []string{".agents", ".claude", ".factory"}, roots)
	for _, root := range roots {
		require.NoError(t, publishSkill(context.Background(), workDir, filepath.Join(staging, root, "skills", "implement"), root, "implement"))
		require.FileExists(t, filepath.Join(workDir, root, "skills", "implement", "SKILL.md"))
	}
	require.NoFileExists(t, filepath.Join(workDir, "skills-lock.json"))
	_, err = stagedSkillRoots(staging, "missing")
	require.Error(t, err)
}

func TestPublishSkillLockRecovery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	source, workDir := t.TempDir(), t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(source, "SKILL.md"), []byte("skill"), 0o600))
	root := filepath.Join(workDir, ".agents")
	require.NoError(t, os.Mkdir(root, 0o750))
	lock, err := fileutil.TryLockFile(ctx, filepath.Join(root, ".dagu-skill-install.lock"), 0o600)
	require.NoError(t, err)
	require.ErrorIs(t, publishSkill(ctx, workDir, source, ".agents", "implement"), fileutil.ErrLocked)
	require.NoFileExists(t, filepath.Join(root, "skills", "implement", "SKILL.md"))
	require.NoError(t, lock.Unlock())
	require.NoError(t, publishSkill(ctx, workDir, source, ".agents", "implement"))
	require.NoError(t, publishSkill(ctx, workDir, source, ".agents", "implement"))
}

func TestPublishSkillRejectsPartialSource(t *testing.T) {
	t.Parallel()
	source, workDir := t.TempDir(), t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(source, "SKILL.md"), []byte("skill"), 0o600))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.ErrorIs(t, publishSkill(ctx, workDir, source, ".agents", "implement"), context.Canceled)
	require.NoFileExists(t, filepath.Join(workDir, ".agents", "skills", "implement", "SKILL.md"))
}
