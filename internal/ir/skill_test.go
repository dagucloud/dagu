// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ir

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// The skills of a run are those of the llm block, of every step, of a step in
// a foreach, of the handlers and of the local DAGs, each name once.
func TestSkillEntries(t *testing.T) {
	t.Parallel()

	skills := func(names ...string) *LLMConfig {
		cfg := &LLMConfig{}
		for _, name := range names {
			cfg.Skills = append(cfg.Skills, SkillEntry{Name: name, Description: name + " description"})
		}
		return cfg
	}
	local := &DAG{Steps: []Step{{LLM: skills("local")}}}
	dag := &DAG{
		LLM: skills("dag"),
		Steps: []Step{
			{LLM: skills("tone", "step")},
			{Foreach: &ForeachConfig{Steps: []Step{{LLM: skills("foreach", "tone")}}}},
		},
		HandlerOn: HandlerOn{Failure: &Step{LLM: skills("handler")}},
		LocalDAGs: map[string]*DAG{"helper": local},
	}
	other := &DAG{Steps: []Step{{LLM: skills("other")}}}

	var names []string
	for _, entry := range SkillEntries(dag, other) {
		names = append(names, entry.Name)
		assert.Equal(t, entry.Name+" description", entry.Description)
	}
	assert.Equal(t, []string{"dag", "foreach", "handler", "local", "other", "step", "tone"}, names)
	assert.Nil(t, SkillEntries(&DAG{Steps: []Step{{}}}, nil))
}

// The skills of an agent.run step travel with the run as those of a chat step.
func TestSkillEntriesOfAnAgentStep(t *testing.T) {
	t.Parallel()

	agent := &AgentRun{CLI: &AgentCLIConfig{Skills: []SkillEntry{{Name: "review"}, {Name: "tone"}}}}
	dag := &DAG{Steps: []Step{
		{AgentRun: agent},
		{LLM: &LLMConfig{Skills: []SkillEntry{{Name: "tone"}}}},
	}}

	var names []string
	for _, entry := range SkillEntries(dag) {
		names = append(names, entry.Name)
	}
	assert.Equal(t, []string{"review", "tone"}, names)
}

func TestParseHarnessSkillsJSON(t *testing.T) {
	t.Parallel()
	skills, err := ParseHarnessSkills(`[{"source":"owner/repo","name":"tdd"}]`)
	assert.NoError(t, err)
	assert.Equal(t, []HarnessSkill{{Source: "owner/repo", Name: "tdd"}}, skills)

	skills, err = ParseHarnessSkills(`[]`)
	assert.NoError(t, err)
	assert.Empty(t, skills)

	for _, bad := range []string{`nope`, `null`, `["local"]`, `{"a":1}`, `[{"source":"x","name":"tdd"}]`, `["a","a"]`} {
		_, err = ParseHarnessSkills(bad)
		assert.Error(t, err, bad)
	}
	assert.True(t, IsHarnessSkillsRef("${params.skills}"))
	assert.False(t, IsHarnessSkillsRef("[]"))
}
