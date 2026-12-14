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
	skills   map[string]*skill.Skill
	warnings []string
}

// lookup returns a skill that the build has read. A nil set holds none.
func (l *skillLoads) lookup(name string) (*skill.Skill, bool) {
	if l == nil {
		return nil, false
	}
	sk, ok := l.skills[name]
	return sk, ok
}

// add keeps a skill and its warnings. A nil set keeps nothing.
func (l *skillLoads) add(sk *skill.Skill) {
	if l == nil {
		return
	}
	if l.skills == nil {
		l.skills = make(map[string]*skill.Skill)
	}
	l.skills[sk.Name] = sk
	for _, issue := range sk.Warnings() {
		l.warnings = append(l.warnings, fmt.Sprintf("skill %q: %s", sk.Name, issue.String()))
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
	return loadSkillEntries(ctx, names, paths, path)
}

// parseHarnessSkillEntries loads the items of the skills list of a
// harness.run step that are skill names (Spec 067 "Skills"). The other items,
// skills from GitHub, are left to ir.ParseHarnessSkills, which also refuses a
// name that the list repeats, and a list that is not one.
func parseHarnessSkillEntries(ctx buildContext, raw any, path string) ([]ir.SkillEntry, error) {
	items, _ := raw.([]any)
	var names, paths []string
	seen := make(map[string]bool, len(items))
	for i, item := range items {
		if _, ok := item.(string); !ok {
			continue
		}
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
	return loadSkillEntries(ctx, names, paths, path)
}

// loadSkillEntries loads each named skill from the skills directory of the
// DAGs directory. paths are the fields of the names, and path the field of
// the list. The names are counted before any folder is read.
func loadSkillEntries(ctx buildContext, names, paths []string, path string) ([]ir.SkillEntry, error) {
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
		sk, err := loadSkill(ctx, store, name)
		if err != nil {
			return nil, ir.NewValidationError(paths[i], nil, err)
		}
		entries = append(entries, ir.SkillEntry{Name: sk.Name, Description: sk.Meta.Description, Hash: sk.Hash})
		if textBytes += sk.StepTextBytes(); textBytes > skill.MaxStepTextBytes {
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

// loadSkill reads and checks the folder skills/<name> of the store. A skill
// that is not in the format of Spec 096 is refused: the error names the
// skill, each file and each rule.
func loadSkill(ctx buildContext, store *skill.Store, name string) (*skill.Skill, error) {
	if sk, ok := ctx.skillLoads.lookup(name); ok {
		return sk, nil
	}
	sk, err := store.Read(name)
	if errors.Is(err, skill.ErrNotFound) {
		return nil, fmt.Errorf("skill %q does not exist: the skills directory has no folder %s/%s",
			name, SkillsDirName, name)
	}
	if err != nil {
		return nil, skillReadError(name, err)
	}
	if err := sk.Err(); err != nil {
		return nil, err
	}
	if size := sk.StepTextBytes(); size > skill.MaxStepTextBytes {
		return nil, fmt.Errorf("skill %q holds %d bytes of text, above the limit of %d bytes for the skills of a step",
			name, size, skill.MaxStepTextBytes)
	}
	ctx.skillLoads.add(sk)
	return sk, nil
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
		n += skill.CatalogLineBytes(e.Name, e.Description)
	}
	return skill.EstimateTokens(n)
}

// StepNamesSkill reports whether each step of dag named stepName, among its
// steps, foreach bodies and handlers, is a chat, agent.run, or harness.run
// step that names the skill name, and one such step exists. A request names
// a step by its name alone, so it cannot tell same-named steps apart. A step
// that names more skills than a step may names none.
func StepNamesSkill(dag *ir.DAG, stepName, name string) bool {
	found, named := false, true
	walkSteps(dag, func(step ir.Step, _ string) {
		if step.Name != stepName {
			return
		}
		found = true
		var skills []ir.SkillEntry
		if step.LLM != nil {
			skills = step.LLM.Skills
		}
		if step.AgentRun != nil && step.AgentRun.CLI != nil {
			skills = step.AgentRun.CLI.Skills
		}
		if step.HarnessSkills != nil {
			skills = step.HarnessSkills
		}
		named = named && len(skills) <= skill.MaxSkillsPerStep && slices.ContainsFunc(skills, func(entry ir.SkillEntry) bool {
			return entry.Name == name
		})
	})
	return found && named
}
