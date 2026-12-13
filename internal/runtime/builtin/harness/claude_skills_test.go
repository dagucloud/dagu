// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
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

	_, remove, err := mountSkills(ctx, nil, readerOf(dirSkillFiles{store: skill.NewStore(skillsDir)}, "", ""), []ir.SkillEntry{guide})
	require.ErrorIs(t, err, context.Canceled)
	require.NoError(t, remove())
	entries, err := os.ReadDir(tmp)
	require.NoError(t, err)
	assert.Empty(t, entries)
}

// sourceFile is a file that a fake source of skill files gives: its path,
// the size that the source announces, and its content.
type sourceFile struct {
	path    string
	size    int64
	content string
}

// fakeSource gives the files of each skill from memory, as a coordinator
// can, and records the DAG, the step and the skill of each read.
type fakeSource struct {
	files map[string][]sourceFile

	mu    sync.Mutex
	reads []string
}

func (s *fakeSource) ReadSkill(_ context.Context, dagName, stepName string, entry ir.SkillEntry, file func(rel string, size int64, content io.Reader) error) error {
	s.mu.Lock()
	s.reads = append(s.reads, dagName+" "+stepName+" "+entry.Name)
	s.mu.Unlock()
	for _, f := range s.files[entry.Name] {
		if err := file(f.path, f.size, strings.NewReader(f.content)); err != nil {
			return err
		}
	}
	return nil
}

// sourceFiles returns files as a source gives them, sorted by path.
func sourceFiles(files map[string]string) []sourceFile {
	var out []sourceFile
	for _, rel := range slices.Sorted(maps.Keys(files)) {
		out = append(out, sourceFile{path: rel, size: int64(len(files[rel])), content: files[rel]})
	}
	return out
}

// An attempt mounts the files of each skill from the source of the run, as
// a worker gets them from the coordinator. The version that a skills
// directory gives a skill is the version of its files.
func TestMountSkillsFromSource(t *testing.T) {
	t.Parallel()
	guide := writeSkillFolder(t, t.TempDir(), "guide", guideFiles)
	source := &fakeSource{files: map[string][]sourceFile{"guide": sourceFiles(guideFiles)}}

	agentDir, remove, err := mountSkills(context.Background(), nil, readerOf(source, "release", "review"), []ir.SkillEntry{guide})
	require.NoError(t, err)
	defer func() { require.NoError(t, remove()) }()
	for rel, content := range guideFiles {
		data, err := os.ReadFile(filepath.Join(agentDir, ".claude", "skills", "guide", filepath.FromSlash(rel)))
		require.NoError(t, err, rel)
		assert.Equal(t, content, string(data), rel)
	}
	assert.Equal(t, []string{"release review guide"}, source.reads)
}

// A source on another host is not trusted: the mount takes from it only the
// files of the version that the run names, at paths of the layout of a
// skill and within its limits, each of the size that the source announces.
// Otherwise the mount fails and its removal leaves no file behind.
func TestMountSkillsFromSourceRefused(t *testing.T) {
	guide := writeSkillFolder(t, t.TempDir(), "guide", guideFiles)
	with := func(extra ...sourceFile) []sourceFile { return append(sourceFiles(guideFiles), extra...) }
	changed := maps.Clone(guideFiles)
	changed["assets/logo.bin"] = "\x00\x01\x02\xfe"
	missing := maps.Clone(guideFiles)
	delete(missing, "scripts/run.sh")
	many := make([]sourceFile, skill.MaxFiles+1)
	for i := range many {
		many[i] = sourceFile{path: fmt.Sprintf("references/f%03d.md", i)}
	}
	for name, tc := range map[string]struct {
		files []sourceFile
		want  string
	}{
		"other content":      {files: sourceFiles(changed), want: `skill "guide": the files that Dagu received are not the version ` + guide.Hash},
		"missing file":       {files: sourceFiles(missing), want: "are not the version"},
		"extra file":         {files: with(sourceFile{path: "references/extra.md", size: 1, content: "x"}), want: "are not the version"},
		"absolute path":      {files: with(sourceFile{path: "/etc/passwd", size: 1, content: "x"}), want: `the path "/etc/passwd" is not a path of a skill file`},
		"parent path":        {files: with(sourceFile{path: "references/../../escape.md", size: 1, content: "x"}), want: "is not a path of a skill file"},
		"backslash":          {files: with(sourceFile{path: `references\..\..\escape.md`, size: 1, content: "x"}), want: "is not a path of a skill file"},
		"outside the layout": {files: with(sourceFile{path: "notes.md", size: 1, content: "x"}), want: "is not a path of a skill file"},
		"hidden file":        {files: with(sourceFile{path: "references/.env", size: 1, content: "x"}), want: "is not a path of a skill file"},
		"same path twice":    {files: with(sourceFile{path: "scripts/run.sh", size: 1, content: "x"}), want: `skill "guide": file scripts/run.sh: `},
		"short file":         {files: with(sourceFile{path: "references/b.md", size: 10, content: "short"}), want: "the source gave 5 of the 10 bytes of the file"},
		"long file":          {files: with(sourceFile{path: "references/b.md", size: 2, content: "longer"}), want: "the source gave more than the 2 bytes of the file"},
		"file above the limit": {
			files: with(sourceFile{path: "assets/big.bin", size: skill.MaxFileBytes + 1}),
			want:  "the file assets/big.bin is 4194305 bytes; the limit is 4194304 bytes",
		},
		"too many files": {files: many, want: "the skill has more than 256 files"},
	} {
		t.Run(name, func(t *testing.T) {
			tmp := t.TempDir()
			for _, name := range []string{"TMPDIR", "TMP", "TEMP"} {
				t.Setenv(name, tmp)
			}
			source := &fakeSource{files: map[string][]sourceFile{"guide": tc.files}}
			_, remove, err := mountSkills(context.Background(), nil, readerOf(source, "release", "review"), []ir.SkillEntry{guide})
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
			require.NoError(t, remove())
			entries, err := os.ReadDir(tmp)
			require.NoError(t, err)
			assert.Empty(t, entries, "no partial mount is left")
		})
	}
}

// The files of a skill stay within its limit, and those of an attempt
// within what the skills of a step can hold, whatever the size of each file.
func TestSkillMountLimits(t *testing.T) {
	t.Parallel()
	full := &skillMount{name: "guide", budget: maxMountBytes}
	for i := range skill.MaxTotalBytes / skill.MaxFileBytes {
		require.NoError(t, full.admit(fmt.Sprintf("assets/%d.bin", i), skill.MaxFileBytes))
	}
	assert.EqualError(t, full.admit("assets/more.bin", 1), "the files of the skill are above the limit of 16777216 bytes")

	last := &skillMount{name: "tone", budget: skill.MaxFileBytes}
	require.NoError(t, last.admit("assets/a.bin", skill.MaxFileBytes))
	assert.EqualError(t, last.admit("assets/b.bin", 1), "the skills of the step are above the limit of 335544320 bytes")
}

// A run with a source of skill files mounts the skills of a step from it, in
// place of its skills directory, and names the DAG and the step that ask. A
// failure of the source fails the attempt with skills_mount before the CLI
// starts.
func TestAgentRunClaudeSkillsFromSource(t *testing.T) {
	t.Parallel()
	if goruntime.GOOS == "windows" {
		t.Skip("the fake CLI is a shell script")
	}
	skillsDir := t.TempDir()
	guide := writeSkillFolder(t, skillsDir, "guide", guideFiles)
	changed := maps.Clone(guideFiles)
	changed["scripts/run.sh"] = "echo bye\n"
	source := &fakeSource{files: map[string][]sourceFile{"guide": sourceFiles(changed)}}
	run := newAgentRun(t, skillsStep(guide), nil, runtime.WithSkillsDir(skillsDir), runtime.WithSkillFiles(source))

	err := run.exec.Run(run.ctx)
	agentErr, ok := executor.AsAgentError(err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, reasonSkillsMount, agentErr.Reason)
	assert.ErrorContains(t, err, "are not the version")
	assert.Equal(t, []string{"release review guide"}, source.reads)
	assert.NoFileExists(t, filepath.Join(run.out, "args"), "the CLI did not start")
}

// logFactory is the log writer factory of a run on a worker.
type logFactory struct{}

func (logFactory) NewStepWriter(context.Context, string, int) io.WriteCloser { return nil }

// A step of a child DAG that runs in the process of a worker gets no source
// of skill files: the coordinator serves the steps of the dispatched
// attempt alone. Its mount fails with a reason that says so.
func TestMountSkillsChildOnWorker(t *testing.T) {
	t.Parallel()
	guide := writeSkillFolder(t, t.TempDir(), "guide", guideFiles)
	ctx := runtime.NewContext(context.Background(), &ir.DAG{Name: "child"}, "run-1", "", runtime.WithLogWriterFactory(logFactory{}))

	_, remove, err := mountSkills(ctx, nil, skillSource(ctx, "review"), []ir.SkillEntry{guide})
	require.ErrorIs(t, err, errChildSkillsOnWorker)
	require.NoError(t, remove())
}

// skillEntry returns the entry of the version of a skill with files.
func skillEntry(name string, files map[string]string) ir.SkillEntry {
	var hashed []skill.File
	for rel, content := range files {
		sum := sha256.Sum256([]byte(content))
		hashed = append(hashed, skill.File{Path: rel, SHA256: hex.EncodeToString(sum[:])})
	}
	return ir.SkillEntry{Name: name, Hash: skill.HashFiles(hashed)}
}

// ignoresCase reports whether the file system of the temporary folders
// tells names that differ only by case apart.
func ignoresCase(t *testing.T) bool {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a"), nil, 0o600))
	_, err := os.Stat(filepath.Join(dir, "A"))
	return err == nil
}

// Two folders whose names differ only by case stay apart where the file
// system tells them apart, as in the folder of the skill. Where it would
// merge them, the mount fails rather than mount another set of files than
// the version.
func TestMountSkillsCaseAliases(t *testing.T) {
	t.Parallel()
	files := map[string]string{
		"SKILL.md":            guideFiles["SKILL.md"],
		"references/API/a.md": "# A\n",
		"references/api/b.md": "# B\n",
	}
	source := &fakeSource{files: map[string][]sourceFile{"guide": sourceFiles(files)}}
	agentDir, remove, err := mountSkills(context.Background(), nil, readerOf(source, "release", "review"), []ir.SkillEntry{skillEntry("guide", files)})
	defer func() { require.NoError(t, remove()) }()
	if ignoresCase(t) {
		assert.ErrorContains(t, err, "names a file or folder that the mount wrote under another spelling")
		return
	}
	require.NoError(t, err)
	for rel, content := range files {
		data, err := os.ReadFile(filepath.Join(agentDir, ".claude", "skills", "guide", filepath.FromSlash(rel)))
		require.NoError(t, err, rel)
		assert.Equal(t, content, string(data), rel)
	}
}
