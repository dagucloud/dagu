// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/dagucloud/dagu/v2/internal/skill"
)

// guideFiles is a skill folder with every kind of file: SKILL.md with keys
// that the snapshot of the run does not keep and CRLF line ends, a nested
// reference, a binary asset and a script.
var guideFiles = map[string]string{
	"SKILL.md":             "---\nname: guide\ndescription: Read the guide. Use when asked.\nlicense: MIT\nmetadata:\n  author: me\n---\n# Guide\r\n\r\nBody.\r\n",
	"references/deep/a.md": "# A\n",
	"assets/logo.bin":      "\x00\x01\x02\xff",
	"scripts/run.sh":       "echo hi\n",
	"references/.gitkeep":  "",
}

// writeSkillFolder writes the folder skills/<name> of files and returns the
// entry that a run of the skill keeps.
func writeSkillFolder(t *testing.T, skillsDir, name string, files map[string]string) ir.SkillEntry {
	t.Helper()
	folder := filepath.Join(skillsDir, name)
	for rel, content := range files {
		path := filepath.Join(folder, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}
	sk, err := skill.Read(folder)
	require.NoError(t, err)
	require.NoError(t, sk.Err())
	return ir.SkillEntry{Name: name, Description: sk.Meta.Description, Hash: sk.Hash}
}

// skillsStep is an agent.run step of claude with skills.
func skillsStep(skills ...ir.SkillEntry) ir.AgentRun {
	return ir.AgentRun{
		Connection: "anthropic-main", Model: "claude-sonnet-4-6", Prompt: "Review.",
		CLI: &ir.AgentCLIConfig{Builtin: &ir.BuiltinTools{Read: true}, Skills: skills},
	}
}

// An attempt mounts the whole folder of each skill, with its original bytes,
// in <agent directory>/.claude/skills/<name>/, which the CLI gets with
// --add-dir beside the tool Skill, and which it can read and not change. The
// directory ends with the attempt, and the step records the skills (Spec
// 091, "Skills").
func TestAgentRunClaudeSkills(t *testing.T) {
	t.Parallel()
	skillsDir := t.TempDir()
	guide := writeSkillFolder(t, skillsDir, "guide", guideFiles)
	tone := writeSkillFolder(t, skillsDir, "tone", map[string]string{
		"SKILL.md": "---\nname: tone\ndescription: How to talk.\n---\nBe kind.\n",
	})
	run := newAgentRun(t, skillsStep(guide, tone), nil, runtime.WithSkillsDir(skillsDir))
	_, done := run.start(t, run.ctx)

	args := strings.Split(strings.TrimSuffix(run.file(t, "args"), "\n"), "\n")
	tools := slices.Index(args, "--tools")
	require.GreaterOrEqual(t, tools, 0)
	assert.Equal(t, []string{"--tools", "Read,Skill", "--allowedTools", "Read", "Skill", "--strict-mcp-config", "--mcp-config"},
		args[tools:tools+7])
	require.Equal(t, "--add-dir", args[tools+8])
	agentDir := args[tools+9]
	assert.Equal(t, "--setting-sources", args[tools+10])

	root := filepath.Join(agentDir, ".claude", "skills")
	for rel, content := range guideFiles {
		data, err := os.ReadFile(filepath.Join(root, "guide", filepath.FromSlash(rel)))
		require.NoError(t, err, rel)
		assert.Equal(t, content, string(data), rel)
	}
	data, err := os.ReadFile(filepath.Join(root, "tone", "SKILL.md"))
	require.NoError(t, err)
	assert.Equal(t, "---\nname: tone\ndescription: How to talk.\n---\nBe kind.\n", string(data))
	require.NoError(t, filepath.WalkDir(agentDir, func(path string, entry fs.DirEntry, err error) error {
		require.NoError(t, err)
		info, err := entry.Info()
		require.NoError(t, err)
		want := fs.FileMode(0o400)
		if entry.IsDir() {
			want = 0o700
		}
		assert.Equal(t, want, info.Mode().Perm(), "%s: only the owner reads it, and no file runs", path)
		return nil
	}))

	// The CLI can move the agent directory; the folder of the attempt holds
	// it, and ends with the attempt all the same.
	require.NoError(t, os.Rename(agentDir, agentDir+"-moved"))
	run.finish(t, `{"type":"result","subtype":"success","is_error":false,"result":"ok"}`, "0")
	require.NoError(t, <-done)
	assert.NoDirExists(t, filepath.Dir(agentDir), "the agent directory ends with the attempt")
	assert.Equal(t, []ir.SkillDefinition{
		{Name: "guide", Description: "Read the guide. Use when asked.", Hash: guide.Hash},
		{Name: "tone", Description: "How to talk.", Hash: tone.Hash},
	}, run.exec.(executor.SkillDefinitionProvider).GetSkillDefinitions())
}

// A step with no skill gets no agent directory and no tool Skill.
func TestAgentRunClaudeNoSkills(t *testing.T) {
	t.Parallel()
	run := newAgentRun(t, skillsStep(), nil)
	_, done := run.start(t, run.ctx)
	args := run.file(t, "args")
	assert.NotContains(t, args, "--add-dir")
	assert.NotContains(t, args, "Skill")
	run.finish(t, `{"type":"result","subtype":"success","is_error":false,"result":"ok"}`, "0")
	require.NoError(t, <-done)
	assert.Empty(t, run.exec.(executor.SkillDefinitionProvider).GetSkillDefinitions())
}

// The mount copies only the version of a skill that the run names, from a
// folder that still follows Spec 096. Otherwise the attempt fails with the
// reason skills_mount before the CLI starts, and the error holds no secret of
// the run, also when the folder does.
func TestAgentRunClaudeSkillsMountFailure(t *testing.T) {
	t.Parallel()
	if goruntime.GOOS == "windows" {
		// The fake CLI is a shell script, and a link needs a privilege there.
		t.Skip("the fake CLI is a shell script")
	}
	for name, tc := range map[string]struct {
		// change alters the skills directory after the load of the run.
		change func(t *testing.T, folder string)
		noDir  bool
		want   string
	}{
		"changed": {
			change: func(t *testing.T, folder string) {
				require.NoError(t, os.WriteFile(filepath.Join(folder, "assets", "logo.bin"), []byte("new"), 0o600))
			},
			want: `skill "guide" changed after the run took version `,
		},
		"removed": {
			change: func(t *testing.T, folder string) { require.NoError(t, os.RemoveAll(folder)) },
			want:   `skill "guide" no longer exists in the skills directory`,
		},
		"linked": {
			change: func(t *testing.T, folder string) {
				outside := filepath.Join(t.TempDir(), "secret.txt")
				require.NoError(t, os.WriteFile(outside, []byte("secret"), 0o600))
				require.NoError(t, os.Symlink(outside, filepath.Join(folder, "references", "secret.md")))
			},
			want: `skill "guide" is refused`,
		},
		"renamed": {
			change: func(t *testing.T, folder string) {
				require.NoError(t, os.WriteFile(filepath.Join(folder, "SKILL.md"),
					[]byte("---\nname: guide-s3cr3t-value\ndescription: Read the guide.\n---\nBody.\n"), 0o600))
			},
			want: `skill "guide" is refused because it no longer follows the Agent Skills format: rules name-folder`,
		},
		"no skills directory": {noDir: true, want: "this run has no skills directory"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			skillsDir := t.TempDir()
			guide := writeSkillFolder(t, skillsDir, "guide", guideFiles)
			if tc.change != nil {
				tc.change(t, filepath.Join(skillsDir, "guide"))
			}
			opts := []runtime.ContextOption{runtime.WithSecrets([]string{"TOKEN=s3cr3t-value"})}
			if !tc.noDir {
				opts = append(opts, runtime.WithSkillsDir(skillsDir))
			}
			run := newAgentRun(t, skillsStep(guide), nil, opts...)
			err := run.exec.Run(run.ctx)
			agentErr, ok := executor.AsAgentError(err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, reasonSkillsMount, agentErr.Reason)
			assert.ErrorContains(t, err, tc.want)
			assert.NotContains(t, err.Error(), skillsDir, "the error names no folder of the server")
			assert.NotContains(t, err.Error(), "s3cr3t-value")
			assert.NoFileExists(t, filepath.Join(run.out, "args"), "the CLI did not start")
		})
	}
}

// A mount whose context ends stops, and its removal leaves no folder behind.
func TestMountSkillsCanceled(t *testing.T) {
	skillsDir := t.TempDir()
	guide := writeSkillFolder(t, skillsDir, "guide", guideFiles)
	tmp := t.TempDir()
	for _, name := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(name, tmp)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, remove, err := mountSkills(ctx, nil, skillsDir, []ir.SkillEntry{guide})
	require.ErrorIs(t, err, context.Canceled)
	require.NoError(t, remove())
	entries, err := os.ReadDir(tmp)
	require.NoError(t, err)
	assert.Empty(t, entries)
}
