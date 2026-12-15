// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"context"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/agentcli"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/dagucloud/dagu/v2/internal/skill"
)

// guideFiles is a skill folder with every kind of file: SKILL.md with keys
// that the record of the run does not keep and CRLF line ends, a nested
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

// The mount copies each skill as the skills directory holds it when the
// attempt starts, also after an edit since the DAG loaded, and records the
// version that it mounted (Spec 091, "Skills").
func TestAgentRunClaudeSkillsEditedAfterLoad(t *testing.T) {
	t.Parallel()
	if goruntime.GOOS == "windows" {
		t.Skip("the fake CLI is a shell script")
	}
	skillsDir := t.TempDir()
	loaded := writeSkillFolder(t, skillsDir, "guide", guideFiles)
	edited := maps.Clone(guideFiles)
	edited["scripts/run.sh"] = "echo bye\n"
	now := writeSkillFolder(t, skillsDir, "guide", edited)
	require.NotEqual(t, loaded.Hash, now.Hash)
	run := newAgentRun(t, skillsStep(loaded), nil, runtime.WithSkillsDir(skillsDir))
	_, done := run.start(t, run.ctx)

	args := strings.Split(strings.TrimSuffix(run.file(t, "args"), "\n"), "\n")
	agentDir := args[slices.Index(args, "--add-dir")+1]
	data, err := os.ReadFile(filepath.Join(agentDir, ".claude", "skills", "guide", "scripts", "run.sh"))
	require.NoError(t, err)
	assert.Equal(t, "echo bye\n", string(data))
	run.finish(t, `{"type":"result","subtype":"success","is_error":false,"result":"ok"}`, "0")
	require.NoError(t, <-done)
	assert.Equal(t, []ir.SkillDefinition{{Name: "guide", Description: "Read the guide. Use when asked.", Hash: now.Hash}},
		run.exec.(executor.SkillDefinitionProvider).GetSkillDefinitions())
}

// A provider that agent.run does not drive gets the skills of the step as
// harness.run gives them: kiro finds each in its skills folder of the working
// directory where it runs, and its prompt names the SKILL.md. The step
// records the skills (Spec 091, "Skills").
func TestAgentRunTextAgentSkills(t *testing.T) {
	t.Parallel()
	if goruntime.GOOS == "windows" {
		t.Skip("the fake CLI is a shell script")
	}
	skillsDir, workDir := t.TempDir(), t.TempDir()
	guide := writeSkillFolder(t, skillsDir, "guide", guideFiles)
	// The fake kiro prints the SKILL.md that it finds, then its prompt.
	kiro := writeHarnessTestBinary(t, "kiro-cli",
		"#!/bin/sh\ncat .kiro/skills/guide/SKILL.md\nfor arg do prompt=$arg; done\nprintf '%s' \"$prompt\"\n")
	step := agentRunStepOf("kiro", ir.AgentRun{Prompt: "Review the notes.", CLI: &ir.AgentCLIConfig{Skills: []ir.SkillEntry{guide}}})
	ctx := runtime.NewContext(context.Background(), &ir.DAG{Name: "notes", WorkingDir: workDir}, "run-1", "",
		runtime.WithSkillsDir(skillsDir),
		runtime.WithEnvVars("PATH="+filepath.Dir(kiro)+string(os.PathListSeparator)+os.Getenv("PATH")))
	ctx = runtime.WithEnv(ctx, runtime.NewEnv(ctx, step))
	exec, err := newHarness(ctx, step)
	require.NoError(t, err)
	var stdout strings.Builder
	exec.SetStdout(&stdout)
	exec.SetStderr(io.Discard)
	require.NoError(t, exec.Run(ctx))

	assert.True(t, strings.HasPrefix(stdout.String(), guideFiles["SKILL.md"]+"Review the notes."), stdout.String())
	assert.Contains(t, stdout.String(), "guide at "+filepath.Join(workDir, ".kiro", "skills", "guide", "SKILL.md"))
	assert.Equal(t, []ir.SkillDefinition{{Name: "guide", Description: "Read the guide. Use when asked.", Hash: guide.Hash}},
		exec.(executor.SkillDefinitionProvider).GetSkillDefinitions())
}

// A skill that is gone or no longer follows Spec 096 fails the attempt with
// the reason skills_mount before the CLI starts, and the error holds no
// secret of the run, also when the folder does.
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

// claudeSkillFiles is how claude reads the skills of a step.
var claudeSkillFiles = agentcli.SkillFiles{Dir: ".claude/skills"}

// skillsContext returns the context of a run whose skills directory is dir.
func skillsContext(base context.Context, dir string, opts ...runtime.ContextOption) context.Context {
	return runtime.NewContext(base, &ir.DAG{Name: "release"}, "run-1", "", append(opts, runtime.WithSkillsDir(dir))...)
}

// claudeFiles returns the files of an attempt of claude.
func claudeFiles(t *testing.T) *attemptFiles {
	t.Helper()
	files := newAttemptFiles(cliConfig(t, "claude"))
	t.Cleanup(func() { files.close(io.Discard) })
	return files
}

// A mount whose context ends stops, and the end of the attempt leaves no
// folder behind.
func TestMountSkillsCanceled(t *testing.T) {
	skillsDir := t.TempDir()
	guide := writeSkillFolder(t, skillsDir, "guide", guideFiles)
	tmp := t.TempDir()
	for _, name := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(name, tmp)
	}
	ctx, cancel := context.WithCancel(skillsContext(context.Background(), skillsDir))
	cancel()

	files := newAttemptFiles(cliConfig(t, "claude"))
	_, err := mountSkills(ctx, "review", files, claudeSkillFiles, []ir.SkillEntry{guide})
	require.ErrorIs(t, err, context.Canceled)
	var log strings.Builder
	files.close(&log)
	require.Empty(t, log.String())
	entries, err := os.ReadDir(tmp)
	require.NoError(t, err)
	assert.Empty(t, entries)
}

// fakeSkillFiles gives the skills directory dir for every skill, as the
// source of a worker gives the folder where it keeps them, and records the
// DAG, the step and the skill of each call.
type fakeSkillFiles struct {
	dir string

	mu    sync.Mutex
	calls []string
}

func (f *fakeSkillFiles) SkillsDir(_ context.Context, dagName, stepName, name string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, dagName+" "+stepName+" "+name)
	return f.dir, nil
}

// A run with a source of skill files mounts the skills of a step from the
// folder that the source gives, in place of its skills directory. The source
// learns the DAG and the step that ask, also for a step of a child DAG.
func TestAgentRunClaudeSkillsFromSource(t *testing.T) {
	t.Parallel()
	if goruntime.GOOS == "windows" {
		t.Skip("the fake CLI is a shell script")
	}
	skillsDir, kept := t.TempDir(), t.TempDir()
	guide := writeSkillFolder(t, skillsDir, "guide", guideFiles)
	changed := maps.Clone(guideFiles)
	changed["scripts/run.sh"] = "echo bye\n"
	fetched := writeSkillFolder(t, kept, "guide", changed)
	source := &fakeSkillFiles{dir: kept}

	child := runtime.NewContext(context.Background(), &ir.DAG{Name: "child"}, "run-2", "", runtime.WithSkillFiles(source))
	mount, err := mountSkills(child, "review", claudeFiles(t), claudeSkillFiles, []ir.SkillEntry{guide})
	require.NoError(t, err)
	data, err := os.ReadFile(filepath.Join(mount.dir, ".claude", "skills", "guide", "scripts", "run.sh"))
	require.NoError(t, err)
	assert.Equal(t, "echo bye\n", string(data))
	require.Len(t, mount.skills, 1)
	assert.Equal(t, fetched.Hash, mount.skills[0].Hash)
	assert.Equal(t, []string{"child review guide"}, source.calls)
}

// A local mount copies two folders whose names differ only by case as the
// file system of the skills directory keeps them. A file system that
// ignores case cannot hold such a skill, so the case does not arise there.
func TestMountSkillsLocalCaseAliases(t *testing.T) {
	t.Parallel()
	skillsDir := t.TempDir()
	probe := filepath.Join(skillsDir, "probe")
	require.NoError(t, os.WriteFile(probe, nil, 0o600))
	if _, err := os.Stat(filepath.Join(skillsDir, "PROBE")); err == nil {
		t.Skip("the file system ignores case")
	}
	require.NoError(t, os.Remove(probe))
	files := map[string]string{
		"SKILL.md":            guideFiles["SKILL.md"],
		"references/API/a.md": "# A\n",
		"references/api/b.md": "# B\n",
	}
	guide := writeSkillFolder(t, skillsDir, "guide", files)

	mount, err := mountSkills(skillsContext(context.Background(), skillsDir), "review", claudeFiles(t), claudeSkillFiles, []ir.SkillEntry{guide})
	require.NoError(t, err)
	for rel, content := range files {
		data, err := os.ReadFile(filepath.Join(mount.dir, ".claude", "skills", "guide", filepath.FromSlash(rel)))
		require.NoError(t, err, rel)
		assert.Equal(t, content, string(data), rel)
	}
}
