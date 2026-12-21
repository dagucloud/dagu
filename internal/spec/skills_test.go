// Copyright The Dagu Authors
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
	assert.Len(t, cfg.Skills[0].Hash, 64)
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

	writeSkill(t, dagsDir, "tone", skillFile("tone", "Voice of the namespace", "Be brief.\n"))
	cfg, err := loadSkillDAG(t, "      skills: [tone]\n", spec.WithDAGsDir(dagsDir), spec.WithSourceFile(file))
	require.NoError(t, err)
	require.Len(t, cfg.Skills, 1)
	assert.Equal(t, "Voice of the namespace", cfg.Skills[0].Description)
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

// The DAG of the run names each skill by its name, its description and its
// hash, and holds no body and no file of the skill (Spec 090, "Skill list").
func TestSkillEntryHoldsNoContent(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeSkill(t, dir, "tone", skillFile("tone", "Rules of the voice", "Be kind.\n"))
	writeSkillFiles(t, dir, "tone", map[string]string{
		"references/words.md":  "Use the word thanks.\n",
		"scripts/check.sh":     "echo ok\n",
		"assets/template.docx": "binary bytes",
	})

	dag, err := spec.LoadYAML(t.Context(), []byte(skillChatHead+"      skills: [tone]\n"), spec.WithDAGsDir(dir))
	require.NoError(t, err)
	entry := dag.Steps[0].LLM.Skills[0]
	assert.Equal(t, "tone", entry.Name)
	assert.Equal(t, "Rules of the voice", entry.Description)
	assert.Len(t, entry.Hash, 64)

	data, err := json.Marshal(dag)
	require.NoError(t, err)
	for _, content := range []string{"Be kind.", "Use the word thanks.", "echo ok", "template.docx", "references/words.md"} {
		assert.NotContains(t, string(data), content)
	}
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
	assert.Equal(t, loaded.Steps[0].LLM.Skills, rebuilt.Steps[0].LLM.Skills)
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

// A dispatched run and an in-process child load their definition with the
// skills the run received. The load reads no skills directory, and a skill
// that the run did not receive is an error.
func TestLoadTakesTheSkillsOfTheRun(t *testing.T) {
	t.Parallel()

	received := []ir.SkillEntry{{Name: "tone", Description: "Voice", Hash: "h1"}}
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

// harnessSkillDAG is a harness.run step of a custom harness, followed by the
// skills key of the step.
const harnessSkillDAG = `
harnesses:
  mycli:
    binary: mycli
  remote:
    protocol: acp
    transport: websocket
    url: wss://agent.example/acp
    cwd: /remote/workspace
steps:
  - id: reply
    action: harness.run
    with:
      provider: mycli
      prompt: Draft the reply.
`

// A harness.run step names skills of the skills directory, beside skills from
// GitHub, for any provider that runs on this host (Spec 067 "Skills"). The run
// receives them as it receives the skills of other steps.
func TestHarnessStepSkills(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeSkill(t, dir, "refund-policy", skillFile("refund-policy", "Refund rules", "Refund in 30 days.\n"))

	dag, err := spec.LoadYAML(t.Context(), []byte(harnessSkillDAG+"      skills: [refund-policy]\n"), spec.WithDAGsDir(dir))
	require.NoError(t, err)
	skills := dag.Steps[0].HarnessSkills
	require.Len(t, skills, 1)
	assert.Equal(t, "Refund rules", skills[0].Description)
	assert.Len(t, skills[0].Hash, 64)
	assert.Equal(t, skills, ir.SkillEntries(dag))
	assert.True(t, spec.StepNamesSkill(dag, "reply", "refund-policy"))

	for name, tc := range map[string]struct{ yaml, want string }{
		"missing skill": {
			harnessSkillDAG + "      skills: [tone]\n",
			`skill "tone" does not exist`,
		},
		"name also from GitHub": {
			harnessSkillDAG + "      skills: [refund-policy, {source: owner/repo, name: refund-policy}]\n",
			`duplicates skill name "refund-policy"`,
		},
		"remote ACP agent": {
			strings.Replace(harnessSkillDAG, "provider: mycli", "provider: remote", 1) + "      skills: [refund-policy]\n",
			`remote ACP agent "remote"`,
		},
		"GitHub skill for a custom harness": {
			harnessSkillDAG + "      skills: [{source: owner/repo, name: implement}]\n",
			`harness skills from GitHub are not supported for provider "mycli"`,
		},
		"one source per name in the DAG": {
			harnessSkillDAG + `      skills: [refund-policy]
  - id: implement
    action: harness.run
    with:
      provider: claude
      prompt: Implement.
      skills: [{source: owner/repo, name: refund-policy}]
`,
			`declared from both the skills directory and "owner/repo"`,
		},
		// A text agent of agent.run gets its skills in the working directory
		// too (Spec 091 "Skills").
		"one source per name with a text agent": {
			`
steps:
  - id: summarize
    action: agent.run
    with:
      provider: kiro
      prompt: Summarize.
      skills: [refund-policy]
  - id: implement
    action: harness.run
    with:
      provider: claude
      prompt: Implement.
      skills: [{source: owner/repo, name: refund-policy}]
`,
			`declared from both the skills directory and "owner/repo"`,
		},
	} {
		_, err := spec.LoadYAML(t.Context(), []byte(tc.yaml), spec.WithDAGsDir(dir))
		require.ErrorContains(t, err, tc.want, name)
	}
}

// A handler that the DAG writes with its own skills list replaces the skills
// of the handler of the base config, skill names included.
func TestHarnessHandlerSkillsReplaceInherited(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeSkill(t, dir, "refund-policy", skillFile("refund-policy", "Refund rules", "Refund in 30 days.\n"))
	base := []byte(`
handler_on:
  success:
    action: harness.run
    with:
      provider: codex
      prompt: Reply
      skills: [refund-policy]
`)
	child := "steps:\n  - run: echo done\n"
	dag, err := spec.LoadYAML(t.Context(), []byte(child), spec.WithBaseConfigContent(base), spec.WithDAGsDir(dir))
	require.NoError(t, err)
	require.Len(t, dag.HandlerOn.Success.HarnessSkills, 1)

	override := "handler_on:\n  success:\n    action: harness.run\n    with:\n      provider: codex\n      prompt: Implement\n      skills: [{source: owner/repo, name: implement}]\n" + child
	dag, err = spec.LoadYAML(t.Context(), []byte(override), spec.WithBaseConfigContent(base), spec.WithDAGsDir(dir))
	require.NoError(t, err)
	require.Empty(t, dag.HandlerOn.Success.HarnessSkills)
	require.Empty(t, ir.SkillEntries(dag))

	// A handler of another action names its own skills only.
	writeSkill(t, dir, "tone", skillFile("tone", "How to talk", "Be kind.\n"))
	chat := "handler_on:\n  success:\n    action: chat.completion\n    with:\n      provider: openrouter\n      model: deepseek/deepseek-v4-flash\n      prompt: Reply\n      skills: [tone]\n" + child
	dag, err = spec.LoadYAML(t.Context(), []byte(chat), spec.WithBaseConfigContent(base), spec.WithDAGsDir(dir))
	require.NoError(t, err)
	require.Empty(t, dag.HandlerOn.Success.HarnessSkills)
	entries := ir.SkillEntries(dag)
	require.Len(t, entries, 1)
	require.Equal(t, "tone", entries[0].Name)
	require.True(t, spec.StepNamesSkill(dag, dag.HandlerOn.Success.Name, "tone"))

	// So does an agent.run handler, which compiles to harness.run.
	agent := agentRunLLM + "handler_on:\n  success:\n    action: agent.run\n    with:\n      provider: claude\n      prompt: Reply\n      skills: [tone]\n" + child
	dag, err = spec.LoadYAML(t.Context(), []byte(agent), spec.WithBaseConfigContent(base), spec.WithDAGsDir(dir), spec.WithAllowBuildErrors())
	require.NoError(t, err)
	require.NotNil(t, dag.HandlerOn.Success.AgentRun)
	require.Empty(t, dag.HandlerOn.Success.HarnessSkills)
	require.True(t, spec.StepNamesSkill(dag, dag.HandlerOn.Success.Name, "tone"))
}
