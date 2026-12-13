// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/skill"
)

// SkillsDirName is the name of the directory, at the root of a DAG
// directory, that holds the skill folders. DAG discovery does not enter it.
const SkillsDirName = "skills"

// skillLoads keeps the skills that the build of one file reads. Each
// document of the file shares it, so a skill that several steps list is read
// once and its warnings join the DAG once.
type skillLoads struct {
	entries  map[string]ir.SkillEntry
	warnings []string
}

// lookup returns a skill that the build has read. A nil set holds none.
func (l *skillLoads) lookup(name string) (ir.SkillEntry, bool) {
	if l == nil {
		return ir.SkillEntry{}, false
	}
	entry, ok := l.entries[name]
	return entry, ok
}

// add keeps a skill and its warnings. A nil set keeps nothing.
func (l *skillLoads) add(entry ir.SkillEntry, warnings []skill.Issue) {
	if l == nil {
		return
	}
	if l.entries == nil {
		l.entries = make(map[string]ir.SkillEntry)
	}
	l.entries[entry.Name] = entry
	for _, issue := range warnings {
		l.warnings = append(l.warnings, fmt.Sprintf("skill %q: %s", entry.Name, issue.String()))
	}
}

// warningList returns the warnings of the skills read so far.
func (l *skillLoads) warningList() []string {
	if l == nil {
		return nil
	}
	return slices.Clone(l.warnings)
}

// parseSkillEntries reads the value of a key skills and loads each skill from
// the skills directory of the DAGs directory (Spec 090, "Skill files"). An item
// MUST be a skill name. A name that occurs more than once is listed once: the
// first entry wins. The names are counted before any folder is read.
func parseSkillEntries(ctx buildContext, raw any, path string) ([]ir.SkillEntry, error) {
	if raw == nil {
		return nil, nil
	}
	items, ok := raw.([]any)
	if !ok {
		return nil, ir.NewValidationError(path, nil,
			fmt.Errorf("skills must be a list of skill names, got %s", describeYAMLKind(raw)))
	}
	var names, paths []string
	seen := make(map[string]bool, len(items))
	for i, item := range items {
		itemPath := fmt.Sprintf("%s[%d]", path, i)
		name, err := parseSkillName(item, itemPath)
		if err != nil {
			return nil, err
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		names = append(names, name)
		paths = append(paths, itemPath)
	}
	if len(names) > skill.MaxSkillsPerStep {
		return nil, ir.NewValidationError(path, nil,
			fmt.Errorf("a step can use %d skills at most, but the list names %d skills", skill.MaxSkillsPerStep, len(names)))
	}
	if len(names) == 0 {
		return nil, nil
	}
	if ctx.opts.Has(buildFlagSkipSkillRead) {
		entries := make([]ir.SkillEntry, len(names))
		for i, name := range names {
			entries[i] = ir.SkillEntry{Name: name}
		}
		return entries, nil
	}
	if ctx.opts.Has(buildFlagGivenSkills) {
		return givenSkills(ctx, names, paths)
	}
	if ctx.opts.DAGsDir == "" {
		return nil, ir.NewValidationError(path, nil,
			errors.New("this load of the DAG has no DAGs directory, so Dagu cannot read the skills directory"))
	}
	store := skill.NewStore(filepath.Join(ctx.opts.DAGsDir, SkillsDirName))
	entries := make([]ir.SkillEntry, 0, len(names))
	textBytes := 0
	for i, name := range names {
		entry, err := loadSkill(ctx, store, name)
		if err != nil {
			return nil, ir.NewValidationError(paths[i], nil, err)
		}
		entries = append(entries, entry)
		// The check stops the load at the skill that passes the limit, so the
		// load holds little more than the limit in memory.
		if textBytes += skillTextBytes(entry); textBytes > skill.MaxStepTextBytes {
			return nil, ir.NewValidationError(path, nil,
				fmt.Errorf("the skills of the step up to %q hold %d bytes of text, above the limit of %d bytes",
					name, textBytes, skill.MaxStepTextBytes))
		}
	}
	if tokens := catalogTokens(entries); tokens > skill.CatalogTokenBudget {
		return nil, ir.NewValidationError(path, nil,
			fmt.Errorf("the catalog of the skills is about %d tokens, above the budget of %d tokens; shorten the descriptions or use fewer skills",
				tokens, skill.CatalogTokenBudget))
	}
	return entries, nil
}

// givenSkills takes each named skill from the skills that the run received.
// A DAG can replace the skills of its base config, so the build of a base
// config keeps the name of a skill that the run did not receive, and
// checkGivenSkills refuses the DAG if the skill remains in it.
func givenSkills(ctx buildContext, names, paths []string) ([]ir.SkillEntry, error) {
	entries := make([]ir.SkillEntry, 0, len(names))
	for i, name := range names {
		at := slices.IndexFunc(ctx.opts.Skills, func(e ir.SkillEntry) bool { return e.Name == name })
		switch {
		case at >= 0:
			entries = append(entries, ctx.opts.Skills[at])
		case ctx.opts.Has(buildFlagBaseDefinition):
			entries = append(entries, ir.SkillEntry{Name: name})
		default:
			return nil, ir.NewValidationError(paths[i], nil, notReceivedError(name))
		}
	}
	return entries, nil
}

// checkGivenSkills refuses a DAG whose steps kept a skill of the base config
// that the run did not receive.
func checkGivenSkills(dag *ir.DAG, given []ir.SkillEntry) error {
	for _, entry := range ir.SkillEntries(dag) {
		if !slices.ContainsFunc(given, func(e ir.SkillEntry) bool { return e.Name == entry.Name }) {
			return notReceivedError(entry.Name)
		}
	}
	return nil
}

func notReceivedError(name string) error {
	return fmt.Errorf("skill %q is not among the skills that the run received", name)
}

// loadSkill reads the folder skills/<name> of the store and returns the entry
// that the run keeps. A skill that is not in the format of Spec 096 is
// refused: the error names the skill, each file and each rule.
func loadSkill(ctx buildContext, store *skill.Store, name string) (ir.SkillEntry, error) {
	if entry, ok := ctx.skillLoads.lookup(name); ok {
		return entry, nil
	}
	sk, err := store.Read(name)
	if errors.Is(err, skill.ErrNotFound) {
		return ir.SkillEntry{}, fmt.Errorf("skill %q does not exist: the skills directory has no folder %s/%s",
			name, SkillsDirName, name)
	}
	if err != nil {
		return ir.SkillEntry{}, skillReadError(name, err)
	}
	if err := sk.Err(); err != nil {
		return ir.SkillEntry{}, err
	}
	data, err := sk.Text(skill.FileName)
	if err != nil {
		return ir.SkillEntry{}, skillReadError(name, err)
	}
	_, body, _ := skill.CheckSkillFile(sk.Name, data)
	entry := ir.SkillEntry{
		Name:        sk.Name,
		Description: sk.Meta.Description,
		Body:        body,
		Hash:        sk.Hash,
	}
	// A skill above the limit of a step is refused before its files are read.
	if size := len(body) + readableBytes(sk); size > skill.MaxStepTextBytes {
		return ir.SkillEntry{}, fmt.Errorf("skill %q holds %d bytes of text, above the limit of %d bytes for the skills of a step",
			name, size, skill.MaxStepTextBytes)
	}
	// The run keeps the files that read_skill_file serves. The tool refuses a
	// file above its limit, so such a file keeps no text.
	for _, f := range sk.Files {
		if !skill.IsReadable(f.Path) {
			continue
		}
		file := ir.SkillFile{Path: f.Path, Size: f.Size, SHA256: f.SHA256}
		if f.Size <= skill.MaxReadFileBytes {
			data, err := sk.Text(f.Path)
			if err != nil {
				return ir.SkillEntry{}, skillReadError(name, err)
			}
			text := string(data)
			file.Text = &text
		}
		entry.Files = append(entry.Files, file)
	}
	ctx.skillLoads.add(entry, sk.Warnings())
	return entry, nil
}

// readableBytes returns the size of the files of a skill whose text the run
// keeps.
func readableBytes(sk *skill.Skill) int {
	n := 0
	for _, f := range sk.Files {
		if skill.IsReadable(f.Path) && f.Size <= skill.MaxReadFileBytes {
			n += int(f.Size)
		}
	}
	return n
}

// skillTextBytes returns the size of the text that the run keeps of a skill:
// the body and the text of its files.
func skillTextBytes(entry ir.SkillEntry) int {
	n := len(entry.Body)
	for _, f := range entry.Files {
		if f.Text != nil {
			n += len(*f.Text)
		}
	}
	return n
}

// skillReadError reports a failed read of a skill. The error of the file
// system names a path of the server, so only its cause is kept.
func skillReadError(name string, err error) error {
	if pathErr, ok := errors.AsType[*fs.PathError](err); ok {
		return fmt.Errorf("skill %q: Dagu cannot read the folder %s/%s: %w", name, SkillsDirName, name, pathErr.Err)
	}
	return fmt.Errorf("skill %q: %w", name, err)
}

// parseSkillName reads one item of a skills list: a name that follows the
// name rule of Spec 096. It does not load the skill.
func parseSkillName(item any, path string) (string, error) {
	name, ok := item.(string)
	if !ok {
		return "", ir.NewValidationError(path, nil,
			fmt.Errorf("a skill item must be a skill name (a string), got %s", describeYAMLKind(item)))
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return "", ir.NewValidationError(path, nil, errors.New("a skill name must not be empty"))
	}
	if issues := skill.CheckName(name, ""); len(issues) > 0 {
		return "", ir.NewValidationError(path, nil,
			fmt.Errorf("%s; a skill name has %s", issues[0].Message, skill.NamePattern))
	}
	return name, nil
}

// catalogTokens estimates the tokens of the catalog lines of the skills.
func catalogTokens(entries []ir.SkillEntry) int {
	n := 0
	for _, e := range entries {
		n += len("- ") + len(e.Name) + len(": ") + len(e.Description) + 1
	}
	return skill.EstimateTokens(n)
}

// StepNamesSkill reports whether each step of dag named stepName, among its
// steps, foreach bodies and handlers, is an agent.run step that names the
// version hash of the skill name, and one such step exists. A request names
// a step by its name alone, so it cannot tell same-named steps apart. A
// step that names more skills than a step may names none.
func StepNamesSkill(dag *ir.DAG, stepName, name, hash string) bool {
	found, named := false, true
	walkSteps(dag, func(step ir.Step, _ string) {
		if step.Name != stepName {
			return
		}
		found = true
		var skills []ir.SkillEntry
		if step.AgentRun != nil && step.AgentRun.CLI != nil {
			skills = step.AgentRun.CLI.Skills
		}
		named = named && len(skills) <= skill.MaxSkillsPerStep && slices.ContainsFunc(skills, func(entry ir.SkillEntry) bool {
			return entry.Name == name && entry.Hash == hash
		})
	})
	return found && named
}

// StepExecutionLimit returns the most times that a step of dag named
// stepName can run in one attempt by its retry and repeat policies, or 0 when
// the definition sets no such limit: a repeat without a limit, a limit that
// the run resolves, or an action of an agent DAG, which its agent can run
// again.
func StepExecutionLimit(dag *ir.DAG, stepName string) int {
	if dag.IsAgent() {
		return 0
	}
	most, bounded := 0, true
	walkSteps(dag, func(step ir.Step, _ string) {
		if step.Name != stepName {
			return
		}
		retry, repeat := step.RetryPolicy, step.RepeatPolicy
		runs := 1 + retry.Limit
		if repeat.RepeatMode != "" {
			runs *= 1 + repeat.Limit
		}
		bounded = bounded && retry.LimitStr == "" && (repeat.RepeatMode == "" || repeat.Limit > 0 && repeat.LimitStr == "")
		most = max(most, runs)
	})
	if !bounded {
		return 0
	}
	return most
}
