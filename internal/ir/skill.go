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

// SkillEntry is one skill of a chat step or of an agent step, after the loader
// has read and checked its folder (Spec 096). The entry is a snapshot of one
// version of the skill: the run keeps it, so an edit of the folder, or a
// failover to another instance, does not change what the run received.
type SkillEntry struct {
	// Name is the name of the skill folder.
	Name string `json:"name"`
	// Description is the description of the front matter, on one line.
	Description string `json:"description"`
	// Body is the Markdown of SKILL.md after the front matter.
	Body string `json:"body"`
	// Hash identifies the version of the skill. It is the hash of Spec 096,
	// "The hash".
	Hash string `json:"hash,omitempty"`
	// Files lists the files that read_skill_file serves, sorted by path: the
	// files of references/ and scripts/.
	Files []SkillFile `json:"files,omitempty"`
}

// SkillFile is one file of a skill.
type SkillFile struct {
	// Path is relative to the skill folder, with / separators.
	Path string `json:"path"`
	Size int64  `json:"size"`
	// SHA256 is the SHA-256 of the content, in lower case hexadecimal.
	SHA256 string `json:"sha256"`
	// Text is the content of the file. It is nil for a file above the size
	// that read_skill_file returns.
	Text *string `json:"text,omitempty"`
}

// SkillDefinition is a skill that the effective catalog of a step offered. It
// is the record of the skill for the run.
type SkillDefinition struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	// Hash is the hash of the version of the skill that the step received.
	Hash string `json:"hash,omitempty"`
}

// SkillEntries returns the skills that the llm block, the chat and agent steps
// and the handlers of the DAGs and of their local DAGs list, each name once, sorted by name. A load of a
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
