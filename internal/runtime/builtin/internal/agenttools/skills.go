// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agenttools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/ir"
	llmpkg "github.com/dagucloud/dagu/v2/internal/llm"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/skill"
)

// LoadSkillToolName is the name of the tool that returns the instructions of
// a skill. A tool of the map cannot have this name.
const LoadSkillToolName = ir.LoadSkillToolName

// ReadSkillFileToolName is the name of the tool that returns a file of the
// folders references/ or scripts/ of a skill (Spec 090). A tool of the map
// cannot have this name.
const ReadSkillFileToolName = ir.ReadSkillFileToolName

// maxListedSkillFiles bounds the list of files that load_skill returns.
const maxListedSkillFiles = 100

// skillToolSource is the source of the skill tools in the catalog record.
const skillToolSource = "skills"

// SkillSet is the list of skills of a step whose tools serve them, in order.
// The tool load_skill serves each of them.
type SkillSet struct {
	skills []stepSkill
}

// stepSkill is a skill as the step read it when it started.
type stepSkill struct {
	name        string
	description string
	hash        string
	// body is the Markdown of SKILL.md after the front matter.
	body string
	// files are the files that read_skill_file serves, sorted by path: the
	// files of references/ and scripts/.
	files []skillFile
}

// skillFile is one file that read_skill_file serves.
type skillFile struct {
	// path is relative to the skill folder, with / separators.
	path string
	size int64
	// text is nil for a file above the size that read_skill_file returns.
	text *string
}

// SkillsError is the error of a catalog whose skills the step could not
// read: a skill that is gone or refused, or skills above the limits of a
// step.
type SkillsError struct{ Err error }

func (e *SkillsError) Error() string { return e.Err.Error() }

func (e *SkillsError) Unwrap() error { return e.Err }

// skillBinding is the data of the tools load_skill and read_skill_file.
type skillBinding struct {
	skills map[string]stepSkill
	names  []string
}

// addSkills reads the skills of the step and puts the tool load_skill into
// the catalog when the step has a skill. It adds the tool read_skill_file
// when a skill has a file of references/ or scripts/.
func (b *catalogBuilder) addSkills(entries []ir.SkillEntry) error {
	if len(entries) == 0 {
		return nil
	}
	skills, err := readStepSkills(b.ctx, entries)
	if err != nil {
		return &SkillsError{Err: err}
	}
	b.registry.skills = &SkillSet{skills: skills}

	binding := &skillBinding{skills: make(map[string]stepSkill, len(skills))}
	choices := make([]any, 0, len(skills))
	hasFiles := false
	for _, sk := range skills {
		binding.skills[sk.name] = sk
		binding.names = append(binding.names, sk.name)
		choices = append(choices, sk.name)
		if len(sk.files) > 0 {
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

// readStepSkills reads each skill of entries as the step finds it now, with
// the body and the files that the tools return.
func readStepSkills(ctx context.Context, entries []ir.SkillEntry) ([]stepSkill, error) {
	read, err := runtime.ReadStepSkills(ctx, runtime.GetEnv(ctx).Step.Name, entries)
	if err != nil {
		return nil, err
	}
	skills := make([]stepSkill, 0, len(read))
	for _, sk := range read {
		data, err := sk.Text(skill.FileName)
		if err != nil {
			return nil, skillTextError(sk.Name, err)
		}
		_, body, _ := skill.CheckSkillFile(sk.Name, data)
		loaded := stepSkill{name: sk.Name, description: sk.Meta.Description, hash: sk.Hash, body: body}
		// The tool refuses a file above its limit, so such a file keeps no
		// text.
		for _, f := range sk.Files {
			if !skill.IsReadable(f.Path) {
				continue
			}
			file := skillFile{path: f.Path, size: f.Size}
			if f.Size <= skill.MaxReadFileBytes {
				data, err := sk.Text(f.Path)
				if err != nil {
					return nil, skillTextError(sk.Name, err)
				}
				text := string(data)
				file.text = &text
			}
			loaded.files = append(loaded.files, file)
		}
		skills = append(skills, loaded)
	}
	return skills, nil
}

// skillTextError reports a failed read of a file of the skill name. The
// error of the file system names a path of the host, so only its cause is
// kept.
func skillTextError(name string, err error) error {
	if pathErr, ok := errors.AsType[*fs.PathError](err); ok {
		err = pathErr.Err
	}
	return fmt.Errorf("skill %q: %w", name, err)
}

// readableFiles returns the files of a skill that read_skill_file returns:
// those within its size limit, sorted by path.
func readableFiles(sk stepSkill) []skillFile {
	var files []skillFile
	for _, f := range sk.files {
		if f.text != nil {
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
	for i, sk := range s.skills {
		if i > 0 {
			list.WriteString("\n")
		}
		fmt.Fprintf(&list, "- %s: %s", sk.name, sk.description)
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

// AppendSection returns system, the system text of a step, with the section
// Skills after it, or the section alone when system is empty. mask hides the
// secret values of the run in the section, as Apply does.
func (s *SkillSet) AppendSection(system string, mask func(string) string) string {
	text := s.systemText()
	if text == "" {
		return system
	}
	text = mask(text)
	if system == "" {
		return text
	}
	return strings.TrimRight(system, "\n") + "\n\n" + text
}

// Definitions returns the record of the skills of the step, for the run. mask
// hides the secret values of the run in each description, as Apply does in
// the system message. It is nil when the step has no skill.
func (s *SkillSet) Definitions(mask func(string) string) []ir.SkillDefinition {
	if s == nil || len(s.skills) == 0 {
		return nil
	}
	definitions := make([]ir.SkillDefinition, 0, len(s.skills))
	for _, sk := range s.skills {
		definitions = append(definitions, ir.SkillDefinition{Name: sk.name, Description: mask(sk.description), Hash: sk.hash})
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
	sk, ok := binding.skills[args.Name]
	if !ok {
		result.Error = fmt.Sprintf("skill %q is not available; available skills: %s",
			args.Name, strings.Join(binding.names, ", "))
		return result
	}
	if info.Name == ReadSkillFileToolName {
		result.Content, result.Error = readSkillFile(sk, args.Path)
		return result
	}
	result.Content = skillContent(sk)
	return result
}

// skillContent returns the body of a skill in the tags of the Agent Skills
// client guide, then the list of the files that read_skill_file serves.
func skillContent(sk stepSkill) string {
	var out strings.Builder
	fmt.Fprintf(&out, "<skill_content name=%q>\n%s", sk.name, strings.TrimRight(sk.body, "\n"))
	files := readableFiles(sk)
	if len(files) > 0 {
		out.WriteString("\n\nRelative paths in this skill are relative to the folder of the skill. ")
		fmt.Fprintf(&out, "Read a file with the tool `%s`.\n<skill_resources>", ReadSkillFileToolName)
		for i, f := range files {
			if i == maxListedSkillFiles {
				fmt.Fprintf(&out, "\n  <!-- %d more files not listed -->", len(files)-i)
				break
			}
			fmt.Fprintf(&out, "\n  <file>%s</file>", f.path)
		}
		out.WriteString("\n</skill_resources>")
	}
	out.WriteString("\n</skill_content>")
	return out.String()
}

// readSkillFile returns the text of a file of references/ or scripts/ as the
// step read it when it started. It returns an error text for any other path,
// and for a file above the size limit. It never reads the disk.
func readSkillFile(sk stepSkill, rel string) (content, errText string) {
	for _, f := range sk.files {
		if f.path != rel {
			continue
		}
		if f.text == nil {
			return "", fmt.Sprintf("the file %q of the skill %q is %d bytes; the limit of read_skill_file is %d bytes",
				rel, sk.name, f.size, skill.MaxReadFileBytes)
		}
		return *f.text, ""
	}
	files := readableFiles(sk)
	listed := files[:min(len(files), maxListedSkillFiles)]
	paths := make([]string, 0, len(listed))
	for _, f := range listed {
		paths = append(paths, f.path)
	}
	list := strings.Join(paths, ", ")
	if list == "" {
		list = "none"
	}
	if more := len(files) - len(listed); more > 0 {
		list += fmt.Sprintf(" and %d more", more)
	}
	return "", fmt.Sprintf("the skill %q has no file %q that read_skill_file returns; the files that you can read: %s",
		sk.name, rel, list)
}
