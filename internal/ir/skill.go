// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ir

import (
	"maps"
	"slices"
)

// The tools that serve the skills of a step (Spec 090 "Use at run time"). No
// other tool of a step that has them can take their names.
const (
	// LoadSkillToolName names the tool that returns the instructions of a
	// skill.
	LoadSkillToolName = "load_skill"
	// ReadSkillFileToolName names the tool that returns a file of the folder
	// references/ or scripts/ of a skill.
	ReadSkillFileToolName = "read_skill_file"
)

// SkillEntry is one skill of a chat, agent, or harness step, as the loader
// found it when it read and checked the folder (Spec 096). The run records
// the entry and no content of the skill: a step reads the skill from the
// skills directory of the run's namespace when it starts.
type SkillEntry struct {
	// Name is the name of the skill folder.
	Name string `json:"name"`
	// Description is the description of the front matter, on one line.
	Description string `json:"description"`
	// Hash identifies the version of the skill that the loader read. It is
	// the hash of Spec 096, "The hash".
	Hash string `json:"hash,omitempty"`
}

// SkillDefinition is a skill that the effective catalog of a step offered. It
// is the record of the skill for the run.
type SkillDefinition struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	// Hash is the hash of the version of the skill that the step read.
	Hash string `json:"hash,omitempty"`
}

// SkillEntries returns the skills that the llm block, the chat, agent, and
// harness steps and the handlers of the DAGs and of their local DAGs list, each name once, sorted by name. A load of a
// DAG with the entries of the DAG it was built from gives each step the skills
// that the run received.
func SkillEntries(dags ...*DAG) []SkillEntry {
	byName := make(map[string]SkillEntry)
	for _, dag := range dags {
		dag.collectSkills(byName)
	}
	if len(byName) == 0 {
		return nil
	}
	entries := make([]SkillEntry, 0, len(byName))
	for _, name := range slices.Sorted(maps.Keys(byName)) {
		entries = append(entries, byName[name])
	}
	return entries
}

func (d *DAG) collectSkills(byName map[string]SkillEntry) {
	if d == nil {
		return
	}
	add := func(entries []SkillEntry) {
		for _, entry := range entries {
			if _, ok := byName[entry.Name]; !ok {
				byName[entry.Name] = entry
			}
		}
	}
	addLLM := func(llm *LLMConfig) {
		if llm != nil {
			add(llm.Skills)
		}
	}
	var addStep func(*Step)
	addStep = func(step *Step) {
		if step == nil {
			return
		}
		addLLM(step.LLM)
		if step.AgentRun != nil && step.AgentRun.CLI != nil {
			add(step.AgentRun.CLI.Skills)
		}
		add(step.HarnessSkills)
		if step.Foreach != nil {
			for i := range step.Foreach.Steps {
				addStep(&step.Foreach.Steps[i])
			}
		}
	}
	addLLM(d.LLM)
	for i := range d.Steps {
		addStep(&d.Steps[i])
	}
	for _, handler := range []*Step{
		d.HandlerOn.Init, d.HandlerOn.Failure, d.HandlerOn.Success,
		d.HandlerOn.Abort, d.HandlerOn.Exit, d.HandlerOn.Wait,
	} {
		addStep(handler)
	}
	for _, local := range d.LocalDAGs {
		local.collectSkills(byName)
	}
}
