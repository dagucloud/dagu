// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package agenttools

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/ir"
	llmpkg "github.com/dagucloud/dagu/v2/internal/llm"
)

// LoadSkillToolName is the name of the tool that returns the instructions of
// a skill. A tool of the map cannot have this name.
const LoadSkillToolName = "load_skill"

// skillToolSource is the source of the tool load_skill in the catalog record.
const skillToolSource = "skills"

// SkillSet is the list of skills of a chat.completion step, in order. The
// tool load_skill serves each of them.
type SkillSet struct {
	skills []ir.SkillEntry
}

// skillBinding is the data of the tool load_skill.
type skillBinding struct {
	skills map[string]ir.SkillEntry
	names  []string
}

// addSkills puts the tool load_skill into the catalog when the step has a
// skill.
func (b *catalogBuilder) addSkills(skills []ir.SkillEntry) error {
	if len(skills) == 0 {
		return nil
	}
	b.registry.skills = &SkillSet{skills: skills}

	binding := &skillBinding{skills: make(map[string]ir.SkillEntry, len(skills))}
	choices := make([]any, 0, len(skills))
	for _, entry := range skills {
		binding.skills[entry.Name] = entry
		binding.names = append(binding.names, entry.Name)
		choices = append(choices, entry.Name)
	}
	return b.register(&toolInfo{
		Name:        LoadSkillToolName,
		Description: "Return the instructions of one skill. Use it when a skill of the Skills section fits the task.",
		Params: []toolParam{{
			Name:        "name",
			Type:        "string",
			Description: "Name of the skill to load.",
			Required:    true,
			Enum:        choices,
		}},
		Source: skillToolSource,
		Skills: binding,
	})
}

// systemText returns the section Skills of the system message: the list of the
// skills and the tool that loads them. It is empty when the step has no skill.
func (s *SkillSet) systemText() string {
	if s == nil || len(s.skills) == 0 {
		return ""
	}
	var list strings.Builder
	fmt.Fprintf(&list, "## Skills\n\nThese skills hold instructions. Call the tool `%s` with a skill name to read the instructions of that skill.\n\n", LoadSkillToolName)
	for i, entry := range s.skills {
		if i > 0 {
			list.WriteString("\n")
		}
		fmt.Fprintf(&list, "- %s: %s", entry.Name, entry.Description)
	}
	return list.String()
}

// Apply adds the section Skills to the first system message of msgs, or puts a
// system message first when there is none. mask hides the secret values of the
// run in the section, as in the rest of msgs. The caller owns msgs.
func (s *SkillSet) Apply(msgs []llmpkg.Message, mask func(string) string) []llmpkg.Message {
	text := s.systemText()
	if text == "" {
		return msgs
	}
	text = mask(text)
	for i, msg := range msgs {
		if msg.Role == llmpkg.RoleSystem {
			msgs[i].Content = strings.TrimRight(msg.Content, "\n") + "\n\n" + text
			return msgs
		}
	}
	return append([]llmpkg.Message{{Role: llmpkg.RoleSystem, Content: text}}, msgs...)
}

// Definitions returns the record of the skills of the step, for the run. mask
// hides the secret values of the run in each description, as Apply does in
// the system message. It is nil when the step has no skill.
func (s *SkillSet) Definitions(mask func(string) string) []ir.SkillDefinition {
	if s == nil || len(s.skills) == 0 {
		return nil
	}
	definitions := make([]ir.SkillDefinition, 0, len(s.skills))
	for _, entry := range s.skills {
		definitions = append(definitions, ir.SkillDefinition{Name: entry.Name, Description: mask(entry.Description), Hash: entry.Hash})
	}
	return definitions
}

// executeSkillToolCall runs load_skill.
func executeSkillToolCall(tc llmpkg.ToolCall, info *toolInfo) ir.ToolResult {
	result := ir.ToolResult{ToolCallID: tc.ID, Name: info.Name}
	var args struct {
		Name string `json:"name"`
	}
	if tc.Function.Arguments != "" {
		if err := json.Unmarshal([]byte(tc.Function.Arguments), &args); err != nil {
			result.Error = fmt.Sprintf("failed to parse arguments: %v", err)
			return result
		}
	}
	binding := info.Skills
	entry, ok := binding.skills[args.Name]
	if !ok {
		result.Error = fmt.Sprintf("skill %q is not available; available skills: %s",
			args.Name, strings.Join(binding.names, ", "))
		return result
	}
	result.Content = skillContent(entry)
	return result
}

// skillContent returns the body of a skill in the tags of the Agent Skills
// client guide.
func skillContent(entry ir.SkillEntry) string {
	var out strings.Builder
	fmt.Fprintf(&out, "<skill_content name=%q>\n%s", entry.Name, strings.TrimRight(entry.Body, "\n"))
	out.WriteString("\n</skill_content>")
	return out.String()
}
