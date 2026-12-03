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

// SkillSet is the list of skills of a step. Each skill is loadable: the tool
// load_skill serves it to a chat.completion step.
type SkillSet struct {
	// toolName is the name of the load_skill tool in the catalog. It is empty
	// when the set belongs to no catalog.
	toolName string
	// skills holds the skills, in order.
	skills []ir.SkillEntry
}

// skillBinding is the data of the tool load_skill.
type skillBinding struct {
	skills map[string]ir.SkillEntry
	names  []string
}

// NewSkillSet returns the set of the skills of a step. It is nil when the step
// has no skill.
func NewSkillSet(skills []ir.SkillEntry) *SkillSet {
	if len(skills) == 0 {
		return nil
	}
	return &SkillSet{skills: skills}
}

// addSkills puts the tool load_skill into the catalog when the step has a
// skill.
func (b *catalogBuilder) addSkills(skills []ir.SkillEntry) error {
	set := NewSkillSet(skills)
	if set == nil {
		return nil
	}
	b.registry.skills = set

	binding := &skillBinding{skills: make(map[string]ir.SkillEntry, len(skills))}
	choices := make([]any, 0, len(skills))
	for _, entry := range skills {
		binding.skills[entry.Name] = entry
		binding.names = append(binding.names, entry.Name)
		choices = append(choices, entry.Name)
	}
	set.toolName = LoadSkillToolName
	return b.register(&toolInfo{
		Name:        set.toolName,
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

// SystemText returns the section Skills of the system message: the list of the
// skills and the tool that loads them. It is empty when the step has no skill.
func (s *SkillSet) SystemText() string {
	if s == nil || len(s.skills) == 0 {
		return ""
	}
	var list strings.Builder
	fmt.Fprintf(&list, "## Skills\n\nThese skills hold instructions. Call the tool `%s` with a skill name to read the instructions of that skill.\n\n", s.toolName)
	for i, entry := range s.skills {
		if i > 0 {
			list.WriteString("\n")
		}
		fmt.Fprintf(&list, "- %s: %s", entry.Name, entry.Description)
	}
	return list.String()
}

// Apply adds the skill sections to the first system message of msgs, or puts a
// system message first when there is none. The caller owns msgs.
func (s *SkillSet) Apply(msgs []llmpkg.Message) []llmpkg.Message {
	text := s.SystemText()
	if text == "" {
		return msgs
	}
	for i, msg := range msgs {
		if msg.Role == llmpkg.RoleSystem {
			msgs[i].Content = strings.TrimRight(msg.Content, "\n") + "\n\n" + text
			return msgs
		}
	}
	return append([]llmpkg.Message{{Role: llmpkg.RoleSystem, Content: text}}, msgs...)
}

// executeSkillToolCall runs load_skill.
func (e *ToolExecutor) executeSkillToolCall(tc llmpkg.ToolCall, info *toolInfo) ir.ToolResult {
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
	result.Content = e.loadSkill(entry)
	return result
}

// loadSkill returns the result of load_skill. A second call for the same skill
// in the conversation of the executor returns a short note: the body is
// already in the conversation.
func (e *ToolExecutor) loadSkill(entry ir.SkillEntry) string {
	e.skillsMu.Lock()
	defer e.skillsMu.Unlock()
	if e.loadedSkills[entry.Name] {
		return fmt.Sprintf("The skill %q is already loaded. Its instructions are earlier in this conversation.", entry.Name)
	}
	if e.loadedSkills == nil {
		e.loadedSkills = make(map[string]bool)
	}
	e.loadedSkills[entry.Name] = true
	return skillContent(entry)
}

// skillContent returns the body of a skill in the tags of the Agent Skills
// client guide.
func skillContent(entry ir.SkillEntry) string {
	var out strings.Builder
	fmt.Fprintf(&out, "<skill_content name=%q>\n%s", entry.Name, strings.TrimRight(entry.Body, "\n"))
	out.WriteString("\n</skill_content>")
	return out.String()
}
