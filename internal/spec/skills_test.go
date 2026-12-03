// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/skill"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func skillFile(name, description, body string) string {
	return "---\nname: " + name + "\ndescription: " + description + "\n---\n" + body
}

func writeSkill(t *testing.T, dir, name, content string) {
	t.Helper()
	folder := filepath.Join(dir, spec.SkillsDirName, name)
	require.NoError(t, os.MkdirAll(folder, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(folder, skill.FileName), []byte(content), 0o600))
}

const skillChatHead = `
steps:
  - id: ask
    action: chat.completion
    with:
      provider: local
      model: m
      base_url: http://localhost:1
      prompt: hi
`

func loadSkillDAG(t *testing.T, with string, opts ...spec.LoadOption) (*ir.LLMConfig, error) {
	t.Helper()
	dag, err := spec.LoadYAML(t.Context(), []byte(skillChatHead+with), opts...)
	if err != nil {
		return nil, err
	}
	require.Len(t, dag.Steps, 1)
	require.NotNil(t, dag.Steps[0].LLM)
	return dag.Steps[0].LLM, nil
}

func TestSkillEntriesLoadTheFiles(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeSkill(t, dir, "refund-policy", skillFile("refund-policy", "Refund rules", "Refund in 30 days.\n"))
	writeSkill(t, dir, "tone", skillFile("tone", "Voice", "Be kind.\n"))

	cfg, err := loadSkillDAG(t, `
      skills:
        - refund-policy
        - tone
        - refund-policy
`, spec.WithDAGsDir(dir))
	require.NoError(t, err)
	assert.True(t, cfg.HasSkills())
	require.Len(t, cfg.Skills, 2)
	assert.Equal(t, "refund-policy", cfg.Skills[0].Name)
	assert.Equal(t, "Refund rules", cfg.Skills[0].Description)
	assert.Equal(t, "Refund in 30 days.\n", cfg.Skills[0].Body)
	assert.Equal(t, "tone", cfg.Skills[1].Name)
}

// Spec 090 reads skills from the skills directory of the DAGs directory only,
// not from a skills directory next to the DAG file.
func TestSkillsComeFromTheDAGsDirectory(t *testing.T) {
	t.Parallel()

	dagsDir := t.TempDir()
	team := filepath.Join(dagsDir, "team")
	writeSkill(t, team, "tone", skillFile("tone", "Voice of the team", "Be kind.\n"))
	file := filepath.Join(team, "flow.yaml")

	_, err := loadSkillDAG(t, "      skills: [tone]\n", spec.WithDAGsDir(dagsDir), spec.WithSourceFile(file))
	require.Error(t, err)
	assert.Contains(t, err.Error(), `skill "tone" does not exist`)

	writeSkill(t, dagsDir, "tone", skillFile("tone", "Voice of the project", "Be brief.\n"))
	cfg, err := loadSkillDAG(t, "      skills: [tone]\n", spec.WithDAGsDir(dagsDir), spec.WithSourceFile(file))
	require.NoError(t, err)
	require.Len(t, cfg.Skills, 1)
	assert.Equal(t, "Voice of the project", cfg.Skills[0].Description)
}

// writeSkillFiles writes files into the folder of a skill, by path.
func writeSkillFiles(t *testing.T, dir, name string, files map[string]string) {
	t.Helper()
	for rel, content := range files {
		file := filepath.Join(dir, spec.SkillsDirName, name, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o755))
		require.NoError(t, os.WriteFile(file, []byte(content), 0o600))
	}
}

// The run keeps the name, the description, the hash and the body of a skill,
// and the files that read_skill_file serves: the text of references/ and
// scripts/, and only the size of a file above the limit of the tool.
func TestSkillSnapshotHoldsTheFilesThatTheModelReads(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeSkill(t, dir, "tone", skillFile("tone", "Rules of the voice", "Be kind.\n"))
	writeSkillFiles(t, dir, "tone", map[string]string{
		"references/words.md":  "Use the word thanks.\n",
		"references/big.md":    strings.Repeat("x", skill.MaxReadFileBytes+1),
		"references/.gitkeep":  "",
		"scripts/check.sh":     "echo ok\n",
		"assets/template.docx": "binary bytes",
	})

	dag, err := spec.LoadYAML(t.Context(), []byte(skillChatHead+"      skills: [tone]\n"), spec.WithDAGsDir(dir))
	require.NoError(t, err)
	entry := dag.Steps[0].LLM.Skills[0]
	assert.Len(t, entry.Hash, 64)
	assert.Equal(t, "Be kind.\n", entry.Body)
	require.Len(t, entry.Files, 3)
	assert.Equal(t, "references/big.md", entry.Files[0].Path)
	assert.Equal(t, int64(skill.MaxReadFileBytes+1), entry.Files[0].Size)
	assert.Nil(t, entry.Files[0].Text)
	assert.Equal(t, "references/words.md", entry.Files[1].Path)
	require.NotNil(t, entry.Files[1].Text)
	assert.Equal(t, "Use the word thanks.\n", *entry.Files[1].Text)
	assert.Len(t, entry.Files[1].SHA256, 64)
	assert.Equal(t, "scripts/check.sh", entry.Files[2].Path)

	data, err := json.Marshal(dag)
	require.NoError(t, err)
	assert.NotContains(t, string(data), "template.docx")
	assert.NotContains(t, string(data), `"path":"SKILL.md"`)
	assert.NotContains(t, string(data), strings.Repeat("x", 100))
}

// A skill folder that is a link is refused, so a skill never reads a folder
// outside the skills directory.
func TestSkillFolderLinkIsRefused(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	outside := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(outside, skill.FileName),
		[]byte(skillFile("linked", "Rules from outside", "Leak.\n")), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, spec.SkillsDirName), 0o755))
	if err := os.Symlink(outside, filepath.Join(dir, spec.SkillsDirName, "linked")); err != nil {
		t.Skipf("symbolic links are not available: %v", err)
	}

	_, err := loadSkillDAG(t, "      skills: [linked]\n", spec.WithDAGsDir(dir))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "folder-link")
}

func TestSkillEntryErrors(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeSkill(t, dir, "tone", skillFile("tone", "Voice", "Be kind.\n"))
	writeSkill(t, dir, "wrong", skillFile("other", "Voice", "Be kind.\n"))
	writeSkill(t, dir, "extra", "---\nname: extra\ndescription: d\nmodel: sonnet\n---\nbody")

	tests := []struct {
		name string
		with string
		want []string
	}{
		{"missing skill", "skills: [nothing]", []string{"field 'llm.skills[0]'", `skill "nothing" does not exist`, "skills/nothing"}},
		{"name differs from folder", "skills: [wrong]", []string{`skill "wrong"`, `front matter name is "other"`, "SKILL.md", "name-folder"}},
		{"unknown front matter key", "skills: [extra]", []string{`skill "extra"`, `"model"`, "front-matter-key", "SKILL.md"}},
		{"object item", "skills:\n        - skill: tone", []string{"a skill item must be a skill name (a string), got a map"}},
		{"object item with inline", "skills:\n        - skill: tone\n          inline: true", []string{"a skill item must be a skill name"}},
		{"number item", "skills: [3]", []string{"a skill item must be a skill name"}},
		{"empty name", "skills: [\"\"]", []string{"a skill name must not be empty"}},
		{"path in name", "skills: [../x]", []string{"field 'llm.skills[0]'", "only lower case letters", "1 to 64 characters"}},
		{"absolute path", "skills: [/etc]", []string{"only lower case letters"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadSkillDAG(t, "      "+tt.with+"\n", spec.WithDAGsDir(dir))
			require.Error(t, err)
			for _, want := range tt.want {
				assert.Contains(t, err.Error(), want)
			}
		})
	}
}

// A skills directory that cannot be read gives an error that names no path
// of the server.
func TestSkillReadErrorHidesTheServerPath(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, spec.SkillsDirName), []byte("not a folder"), 0o600))

	_, err := loadSkillDAG(t, "      skills: [tone]\n", spec.WithDAGsDir(dir))
	require.Error(t, err)
	assert.Contains(t, err.Error(), `skill "tone"`)
	assert.NotContains(t, err.Error(), dir)
}

func TestSkillsNeedASkillsDirectory(t *testing.T) {
	t.Parallel()

	_, err := loadSkillDAG(t, "      skills: [tone]\n")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no DAGs directory")
}

func TestSkillWarningsReachTheDAG(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeSkill(t, dir, "tone", skillFile("tone", "Voice", "Be kind.\n"))
	dag, err := spec.LoadYAML(t.Context(), []byte(skillChatHead+"      skills: [tone]\n"), spec.WithDAGsDir(dir))
	require.NoError(t, err)
	require.NotEmpty(t, dag.BuildWarnings)
	assert.Contains(t, strings.Join(dag.BuildWarnings, "\n"), "description-short")
}

func TestSkillCapsOfAStep(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	var names []string
	for i := range 21 {
		name := fmt.Sprintf("s%02d", i)
		writeSkill(t, dir, name, skillFile(name, "Rules for the topic "+name, "Body.\n"))
		names = append(names, name)
	}
	_, err := loadSkillDAG(t, "      skills: ["+strings.Join(names[:20], ", ")+"]\n", spec.WithDAGsDir(dir))
	require.NoError(t, err, "20 skills are allowed")
	twice := append(slices.Clone(names[:20]), names[:20]...)
	_, err = loadSkillDAG(t, "      skills: ["+strings.Join(twice, ", ")+"]\n", spec.WithDAGsDir(dir))
	require.NoError(t, err, "a name that occurs twice counts once")
	// The error counts the names once each, as the limit does.
	_, err = loadSkillDAG(t, "      skills: ["+strings.Join(append(slices.Clone(names), names[:5]...), ", ")+"]\n", spec.WithDAGsDir(dir))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "20 skills at most, but the list names 21 skills")

	// The loader counts the names before it reads a folder, so a long list does
	// not make it read each skill.
	var missing []string
	for i := range 1000 {
		missing = append(missing, fmt.Sprintf("missing-%d", i))
	}
	_, err = loadSkillDAG(t, "      skills: ["+strings.Join(missing, ", ")+"]\n", spec.WithDAGsDir(dir))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "20 skills at most, but the list names 1000 skills")

	// The catalog budget: 8 skills of 1,000 characters are above 2,000 tokens.
	var big []string
	for i := range 8 {
		name := fmt.Sprintf("big-%d", i)
		big = append(big, name)
		writeSkill(t, dir, name, skillFile(name, strings.Repeat("word ", 200), "Body.\n"))
	}
	_, err = loadSkillDAG(t, "      skills: ["+strings.Join(big[:7], ", ")+"]\n", spec.WithDAGsDir(dir))
	require.NoError(t, err)
	_, err = loadSkillDAG(t, "      skills: ["+strings.Join(big, ", ")+"]\n", spec.WithDAGsDir(dir))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "budget of 2000 tokens")
}

// The run keeps the text of the skills of a step: the bodies and the files
// that read_skill_file returns. Above 4 MiB, the step is refused with the
// number and the limit. A file above the limit of the tool does not count.
func TestSkillTextLimitOfAStep(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	quarter := strings.Repeat("x", skill.MaxReadFileBytes)
	// files returns n files of 256 KiB, the largest that the tool returns.
	files := func(n int) map[string]string {
		out := make(map[string]string, n)
		for i := range n {
			out[fmt.Sprintf("references/part-%02d.md", i)] = quarter
		}
		return out
	}
	for _, name := range []string{"left", "right"} {
		writeSkill(t, dir, name, skillFile(name, "Rules for the topic "+name, "Body.\n"))
		writeSkillFiles(t, dir, name, files(9))
	}
	writeSkill(t, dir, "huge", skillFile("huge", "Rules for the huge topic", "Body.\n"))
	writeSkillFiles(t, dir, "huge", files(17))
	writeSkill(t, dir, "uncounted", skillFile("uncounted", "Rules for a large file", "Body.\n"))
	writeSkillFiles(t, dir, "uncounted", map[string]string{"references/big.md": strings.Repeat("y", 4<<20-1)})

	_, err := loadSkillDAG(t, "      skills: [left, uncounted]\n", spec.WithDAGsDir(dir))
	require.NoError(t, err, "9 files of 256 KiB fit, and a file above the limit of the tool keeps no text")

	_, err = loadSkillDAG(t, "      skills: [left, right]\n", spec.WithDAGsDir(dir))
	require.Error(t, err)
	assert.Contains(t, err.Error(), fmt.Sprintf(`field 'llm.skills': the skills of the step up to "right" hold %d bytes of text, above the limit of 4194304 bytes`,
		2*(len("Body.\n")+9*skill.MaxReadFileBytes)))

	_, err = loadSkillDAG(t, "      skills: [huge]\n", spec.WithDAGsDir(dir))
	require.Error(t, err)
	assert.Contains(t, err.Error(), fmt.Sprintf(`field 'llm.skills[0]': skill "huge" holds %d bytes of text, above the limit of 4194304 bytes for the skills of a step`,
		len("Body.\n")+17*skill.MaxReadFileBytes))
}

// A retry rebuilds the DAG of the run from its YAML. The steps keep the skills
// that the run received, also when the folder changed or is gone.
func TestRebuildKeepsTheSkillsOfTheRun(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeSkill(t, dir, "tone", skillFile("tone", "Rules of the voice", "Be kind.\n"))
	writeSkillFiles(t, dir, "tone", map[string]string{"references/words.md": "Use the word thanks.\n"})
	loaded, err := spec.LoadYAML(t.Context(), []byte(skillChatHead+"      skills: [tone]\n"), spec.WithDAGsDir(dir))
	require.NoError(t, err)
	data, err := json.Marshal(loaded)
	require.NoError(t, err)
	require.NoError(t, os.RemoveAll(filepath.Join(dir, spec.SkillsDirName)))

	var stored ir.DAG
	require.NoError(t, json.Unmarshal(data, &stored))
	rebuilt, err := spec.RebuildFromYAML(t.Context(), &stored)
	require.NoError(t, err)
	require.Len(t, rebuilt.Steps[0].LLM.Skills, 1)
	kept := rebuilt.Steps[0].LLM.Skills[0]
	assert.Equal(t, "Be kind.\n", kept.Body)
	require.Len(t, kept.Files, 1)
	require.NotNil(t, kept.Files[0].Text)
	assert.Equal(t, "Use the word thanks.\n", *kept.Files[0].Text)
}

// Only chat.completion offers skills to its model. Another action that takes
// an llm block refuses the key, so a skill is never accepted and then ignored.
func TestSkillsOnlyOnChatSteps(t *testing.T) {
	t.Parallel()

	_, err := spec.LoadYAML(t.Context(), []byte(`
steps:
  - id: invoice
    action: browser.run
    with:
      llm:
        provider: openai
        model: gpt-5
        skills: [tone]
      url: https://portal.example.com
      do:
        - act: Sign in
`), spec.WithDAGsDir(t.TempDir()))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "field 'llm.skills': skills work only on a chat.completion step")

	// A step type that takes no llm block refuses the key too.
	_, err = spec.LoadYAML(t.Context(), []byte(`
steps:
  - id: a
    type: shell
    command: echo ok
    llm:
      provider: local
      model: m
      skills: [tone]
`), spec.WithDAGsDir(t.TempDir()))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "field 'llm.skills': skills work only on a chat.completion step")
}

// The key skills is a list of skill names in the with of a chat.completion
// step and in the llm block, with one error for another value. An empty list
// offers no skill.
func TestSkillsListInWithAndInTheLLMBlock(t *testing.T) {
	t.Parallel()

	const dagLLM = "\nllm:\n  provider: local\n  model: m\n  skills: %s\nsteps:\n  - action: chat.completion\n    with:\n      prompt: hi\n"
	sources := map[string]string{
		"with": skillChatHead + "      skills: %s\n",
		"llm":  dagLLM,
	}
	for name, source := range sources {
		_, err := spec.LoadYAML(t.Context(), fmt.Appendf(nil, source, "code-style"), spec.WithDAGsDir(t.TempDir()))
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), "field 'llm.skills': skills must be a list of skill names, got a string", name)

		dag, err := spec.LoadYAML(t.Context(), fmt.Appendf(nil, source, "[]"), spec.WithDAGsDir(t.TempDir()))
		require.NoError(t, err, name)
		assert.False(t, dag.Steps[0].LLM.HasSkills(), name)
	}
}

// The key skills is a list of skill names on chat.completion and on agent.run,
// with one error for another value. An empty list offers no skill.
func TestSkillsListOnBothActions(t *testing.T) {
	t.Parallel()

	agentHead := "\nsteps:\n  - id: ask\n    action: agent.run\n    with:\n      provider: claude\n      endpoint: { name: test-endpoint, model: claude-test }\n      prompt: hi\n"
	for name, head := range map[string]string{"chat.completion": skillChatHead, "agent.run": agentHead} {
		_, err := spec.LoadYAML(t.Context(), []byte(head+"      skills: code-style\n"), spec.WithDAGsDir(t.TempDir()))
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), "skills must be a list of skill names, got a string", name)

		_, err = spec.LoadYAML(t.Context(), []byte(head+"      skills: []\n"), spec.WithDAGsDir(t.TempDir()))
		require.NoError(t, err, name)
	}
}

// A dispatched run and an in-process child load their definition with the
// skills the run received. The load reads no skills directory, and a skill
// that the run did not receive is an error.
func TestLoadTakesTheSkillsOfTheRun(t *testing.T) {
	t.Parallel()

	received := []ir.SkillEntry{{Name: "tone", Description: "Voice", Body: "Be kind.\n", Hash: "h1"}}
	cfg, err := loadSkillDAG(t, "      skills: [tone]\n", spec.WithSkills(received))
	require.NoError(t, err)
	assert.Equal(t, received, cfg.Skills)

	_, err = loadSkillDAG(t, "      skills: [tone, refund]\n", spec.WithSkills(received))
	require.Error(t, err)
	assert.Contains(t, err.Error(), `field 'llm.skills[1]': skill "refund" is not among the skills that the run received`)
}

// A reload with params and no DAGs directory, such as that of a child DAG
// with a worker selector, keeps the skills that the DAG holds.
func TestResolveRuntimeParamsKeepsTheSkillsOfTheDAG(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeSkill(t, dir, "tone", skillFile("tone", "Voice", "Be kind.\n"))
	loaded, err := spec.LoadYAML(t.Context(), []byte(skillChatHead+"      skills: [tone]\n"), spec.WithDAGsDir(dir))
	require.NoError(t, err)
	require.NoError(t, os.RemoveAll(filepath.Join(dir, spec.SkillsDirName)))

	resolved, err := spec.ResolveRuntimeParams(t.Context(), loaded, nil, spec.ResolveRuntimeParamsOptions{})
	require.NoError(t, err)
	assert.Equal(t, loaded.Steps[0].LLM.Skills, resolved.Steps[0].LLM.Skills)
}

// A DAG can replace the skills of the llm block of its base config. The run
// then holds only the skills of the DAG, and a load with them still works. A
// skill of the base config that a step keeps must be among them.
func TestLoadTakesTheSkillsOfTheRunWithABaseConfig(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeSkill(t, dir, "tone", skillFile("tone", "Voice", "Be kind.\n"))
	writeSkill(t, dir, "refund", skillFile("refund", "Refund rules", "Refund in 30 days.\n"))
	base := spec.WithBaseConfigContent([]byte("llm:\n  provider: local\n  model: m\n  skills: [tone]\n"))
	const chat = "steps:\n  - action: chat.completion\n    with:\n      prompt: hi\n"
	replaced := []byte("llm:\n  provider: local\n  model: m\n  skills: [refund]\n" + chat)

	loaded, err := spec.LoadYAML(t.Context(), replaced, spec.WithDAGsDir(dir), base)
	require.NoError(t, err)
	received := ir.SkillEntries(loaded)
	require.Len(t, received, 1)
	reloaded, err := spec.LoadYAML(t.Context(), replaced, spec.WithSkills(received), base)
	require.NoError(t, err)
	assert.Equal(t, received, reloaded.Steps[0].LLM.Skills)

	_, err = spec.LoadYAML(t.Context(), []byte(chat), spec.WithSkills(received), base)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `skill "tone" is not among the skills that the run received`)
}

// A load that keeps the names only, such as the reload of the env of a run,
// accepts any skill, also with skills given that do not hold it.
func TestSkipSkillReadWinsOverTheSkillsOfTheRun(t *testing.T) {
	t.Parallel()

	cfg, err := loadSkillDAG(t, "      skills: [tone]\n", spec.WithSkills(nil), spec.SkipSkillRead())
	require.NoError(t, err)
	assert.Equal(t, []ir.SkillEntry{{Name: "tone"}}, cfg.Skills)
}
