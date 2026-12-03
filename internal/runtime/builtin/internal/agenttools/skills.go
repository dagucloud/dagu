// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package agenttools

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/ir"
	llmpkg "github.com/dagucloud/dagu/v2/internal/llm"
	"github.com/dagucloud/dagu/v2/internal/skill"
)

// LoadSkillToolName is the name of the tool that returns the instructions of
// a skill. A tool of the map cannot have this name.
const LoadSkillToolName = "load_skill"

// ReadSkillFileToolName is the name of the tool that returns a file of the
// folders references/ or scripts/ of a skill (Spec 090). A tool of the map
// cannot have this name.
const ReadSkillFileToolName = "read_skill_file"

// maxListedSkillFiles bounds the list of files that load_skill returns.
const maxListedSkillFiles = 100

// skillToolSource is the source of the skill tools in the catalog record.
const skillToolSource = "skills"

// SkillSet is the list of skills of a step, in order. The tool load_skill
// serves each of them to a chat.completion step, and Dagu mounts each as a
// file for an agent.run step.
type SkillSet struct {
	skills []ir.SkillEntry
}

// skillBinding is the data of the tools load_skill and read_skill_file.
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

// Loadable returns the skills, in order. The tool load_skill serves them; a
// CLI agent finds them as files.
func (s *SkillSet) Loadable() []ir.SkillEntry {
	if s == nil {
		return nil
	}
	return s.skills
}

// addSkills puts the tool load_skill into the catalog when the step has a
// skill. It adds the tool read_skill_file when a skill has a file of
// references/ or scripts/.
func (b *catalogBuilder) addSkills(skills []ir.SkillEntry) error {
	set := NewSkillSet(skills)
	if set == nil {
		return nil
	}
	b.registry.skills = set

	binding := &skillBinding{skills: make(map[string]ir.SkillEntry, len(skills))}
	choices := make([]any, 0, len(skills))
	hasFiles := false
	for _, entry := range skills {
		binding.skills[entry.Name] = entry
		binding.names = append(binding.names, entry.Name)
		choices = append(choices, entry.Name)
		if len(entry.Files) > 0 {
			hasFiles = true
		}
	}
	if err := b.register(&toolInfo{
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
	}); err != nil {
		return err
	}
	if !hasFiles {
		return nil
	}
	return b.register(&toolInfo{
		Name:        ReadSkillFileToolName,
		Description: "Return one text file of the folder references/ or scripts/ of a skill. The skill lists its files when you load it.",
		Params: []toolParam{
			{Name: "name", Type: "string", Description: "Name of the skill.", Required: true, Enum: choices},
			{Name: "path", Type: "string", Description: "Path of the file, relative to the folder of the skill, for example references/guide.md.", Required: true},
		},
		Source: skillToolSource,
		Skills: binding,
	})
}

// readableFiles returns the files of a skill that read_skill_file returns:
// those within its size limit, sorted by path.
func readableFiles(entry ir.SkillEntry) []ir.SkillFile {
	var files []ir.SkillFile
	for _, f := range entry.Files {
		if f.Text != nil {
			files = append(files, f)
		}
	}
	return files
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

// executeSkillToolCall runs load_skill or read_skill_file.
func executeSkillToolCall(tc llmpkg.ToolCall, info *toolInfo) ir.ToolResult {
	result := ir.ToolResult{ToolCallID: tc.ID, Name: info.Name}
	var args struct {
		Name string `json:"name"`
		Path string `json:"path"`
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
	if info.Name == ReadSkillFileToolName {
		result.Content, result.Error = readSkillFile(entry, args.Path)
		return result
	}
	result.Content = skillContent(entry)
	return result
}

// skillContent returns the body of a skill in the tags of the Agent Skills
// client guide, then the list of the files that read_skill_file serves.
func skillContent(entry ir.SkillEntry) string {
	var out strings.Builder
	fmt.Fprintf(&out, "<skill_content name=%q>\n%s", entry.Name, strings.TrimRight(entry.Body, "\n"))
	files := readableFiles(entry)
	if len(files) > 0 {
		out.WriteString("\n\nRelative paths in this skill are relative to the folder of the skill. ")
		fmt.Fprintf(&out, "Read a file with the tool `%s`.\n<skill_resources>", ReadSkillFileToolName)
		for i, f := range files {
			if i == maxListedSkillFiles {
				fmt.Fprintf(&out, "\n  <!-- %d more files not listed -->", len(files)-i)
				break
			}
			fmt.Fprintf(&out, "\n  <file>%s</file>", f.Path)
		}
		out.WriteString("\n</skill_resources>")
	}
	out.WriteString("\n</skill_content>")
	return out.String()
}

// readSkillFile returns the text of a file of references/ or scripts/ from the
// snapshot of the run. It returns an error text for any other path, and for a
// file above the size limit. It never reads the disk.
func readSkillFile(entry ir.SkillEntry, rel string) (content, errText string) {
	for _, f := range entry.Files {
		if f.Path != rel {
			continue
		}
		if f.Text == nil {
			return "", fmt.Sprintf("the file %q of the skill %q is %d bytes; the limit of read_skill_file is %d bytes",
				rel, entry.Name, f.Size, skill.MaxReadFileBytes)
		}
		return *f.Text, ""
	}
	files := readableFiles(entry)
	listed := files[:min(len(files), maxListedSkillFiles)]
	paths := make([]string, 0, len(listed))
	for _, f := range listed {
		paths = append(paths, f.Path)
	}
	list := strings.Join(paths, ", ")
	if list == "" {
		list = "none"
	}
	if more := len(files) - len(listed); more > 0 {
		list += fmt.Sprintf(" and %d more", more)
	}
	return "", fmt.Sprintf("the skill %q has no file %q that read_skill_file returns; the files that you can read: %s",
		entry.Name, rel, list)
}
