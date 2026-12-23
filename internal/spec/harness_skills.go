// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/agentcli"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// inferHarnessSkillTools runs after steps and inherited defaults are composed.
func inferHarnessSkillTools(dag *ir.DAG) error {
	var steps []ir.Step
	walkSteps(dag, func(step ir.Step, _ string) {
		steps = append(steps, step)
	})
	needed := false
	// Steps sharing a working directory share each skill directory, so a
	// second source would replace the copy another step is running with.
	sources := make(map[string]string)
	for _, step := range steps {
		if step.ExecutorConfig.Type != "harness" {
			continue
		}
		if run := step.AgentRun; run != nil {
			// A provider that agent.run does not drive gets the skills of
			// the step in the working directory too (Spec 091 "Skills").
			workDir := slices.ContainsFunc(run.Providers(), func(provider string) bool {
				_, ok := agentcli.Resolve(provider, dag.Harnesses).Skills().(agentcli.SkillWorkDir)
				return ok
			})
			if workDir && run.CLI != nil {
				declared := make([]ir.HarnessSkill, 0, len(run.CLI.Skills))
				for _, entry := range run.CLI.Skills {
					declared = append(declared, ir.HarnessSkill{Name: entry.Name})
				}
				if err := claimSkillSources(sources, step.Name, declared); err != nil {
					return err
				}
			}
			continue
		}
		cfg := step.ExecutorConfig.Config
		fallbacks, err := extractHarnessFallback(cloneMap(cfg))
		if err != nil {
			return err
		}
		for _, fallback := range fallbacks {
			if _, ok := fallback["skills"]; ok {
				return fmt.Errorf("step %q: declare skills on the step, not the fallback", step.Name)
			}
		}
		raw, ok := cfg["skills"]
		if !ok {
			continue
		}
		if ir.IsHarnessSkillsRef(raw) {
			// The value is known at execution, where it is validated and
			// its duplicates and sources are checked; assume GitHub skills.
			if dag.Container != nil || step.Container != nil || step.Nodes != nil {
				return fmt.Errorf("step %q: skills require host-local harness execution", step.Name)
			}
			if err := validateSkillProvider(dag.Harnesses, cfg, false); err != nil {
				return fmt.Errorf("step %q: %w", step.Name, err)
			}
			for _, fallback := range fallbacks {
				if err := validateSkillProvider(dag.Harnesses, fallback, false); err != nil {
					return fmt.Errorf("step %q fallback: %w", step.Name, err)
				}
			}
			needed = true
			continue
		}
		skills, err := ir.ParseHarnessSkills(raw)
		if err != nil {
			return fmt.Errorf("step %q with.skills: %w", step.Name, err)
		}
		if len(skills) == 0 && len(step.HarnessSkills) == 0 {
			continue
		}
		declared := slices.Clone(skills)
		for _, entry := range step.HarnessSkills {
			declared = append(declared, ir.HarnessSkill{Name: entry.Name})
		}
		if err := claimSkillSources(sources, step.Name, declared); err != nil {
			return err
		}
		if dag.Container != nil || step.Container != nil || step.Nodes != nil {
			return fmt.Errorf("step %q: skills require host-local harness execution", step.Name)
		}
		fromGitHub := len(skills) > 0
		if err := validateSkillProvider(dag.Harnesses, cfg, fromGitHub); err != nil {
			return fmt.Errorf("step %q: %w", step.Name, err)
		}
		for _, fallback := range fallbacks {
			if err := validateSkillProvider(dag.Harnesses, fallback, fromGitHub); err != nil {
				return fmt.Errorf("step %q fallback: %w", step.Name, err)
			}
		}
		needed = needed || fromGitHub
	}
	if !needed {
		return nil
	}
	return addHarnessSkillNode(dag)
}

// claimSkillSources records in sources, the source of each skill name of the
// DAG so far, the source of each skill that step declares. It fails for a
// name that sources holds with another source.
func claimSkillSources(sources map[string]string, step string, declared []ir.HarnessSkill) error {
	for _, skill := range declared {
		if prev, ok := sources[skill.Name]; ok && prev != skill.Source {
			return fmt.Errorf("step %q: skill %q is declared from both %s and %s; use one source per skill name in a DAG",
				step, skill.Name, skillSource(prev), skillSource(skill.Source))
		}
		sources[skill.Name] = skill.Source
	}
	return nil
}

// skillSource describes the source of a harness skill in an error. A skill of
// the skills directory has no source.
func skillSource(source string) string {
	if source == "" {
		return "the skills directory"
	}
	return strconv.Quote(source)
}

// validateSkillProvider checks that the provider of an attempt can take the
// skills of its step. Any provider that runs on this host takes skills of the
// skills directory; skills from GitHub also need a built-in CLI that the
// skills installer knows.
func validateSkillProvider(defs ir.HarnessDefinitions, cfg map[string]any, fromGitHub bool) error {
	provider, _ := cfg["provider"].(string)
	// Variable-selected providers are checked again after runtime resolution.
	if strings.Contains(provider, "${") {
		return nil
	}
	if def := defs[provider]; def != nil && def.IsRemote() {
		return fmt.Errorf("harness skills are not supported for remote ACP agent %q; use a provider that runs on this host", provider)
	}
	resolved := agentcli.Resolve(provider, defs)
	if fromGitHub && (resolved.CLI == nil || resolved.CLI.SkillAgent == nil) {
		return fmt.Errorf("harness skills from GitHub are not supported for provider %q; use a supported built-in host-local CLI provider, or a skill of the skills directory", provider)
	}
	if managed := resolved.Invocation().Managed; managed != nil {
		// The set-up of the step reports an error of its options.
		mode, _ := managed(cfg)
		if _, err := mode.WithSkills(); err != nil {
			return fmt.Errorf("harness %w", err)
		}
	}
	return nil
}

func addHarnessSkillNode(dag *ir.DAG) error {
	cfg := ir.ToolConfig{Provider: "aqua"}
	if dag.Tools != nil {
		cfg = *dag.Tools
		cfg.Packages = slices.Clone(cfg.Packages)
	}
	commands := []string{"node", "npm", "npx"}
	nodeIndex := -1
	for i, pkg := range cfg.Packages {
		if pkg.Package == "nodejs/node" {
			if nodeIndex != -1 {
				return fmt.Errorf("harness skills require a single nodejs/node package")
			}
			nodeIndex = i
			continue
		}
		for _, command := range pkg.Commands {
			if slices.Contains(commands, command) {
				return fmt.Errorf("harness skills require %q from nodejs/node", command)
			}
		}
	}
	if nodeIndex == -1 {
		cfg.Packages = append(cfg.Packages, ir.ToolPackage{
			Name: "node", Package: "nodejs/node", Version: ir.HarnessSkillNodeVersion, Commands: commands,
			Registry:                 ir.HarnessSkillRegistry(cfg.Registry),
			InferredForHarnessSkills: true,
		})
	} else {
		pkg := &cfg.Packages[nodeIndex]
		if !compatibleSkillNode(pkg.Version) {
			return fmt.Errorf("harness skills require Node.js >= 22.20.0, got %q", pkg.Version)
		}
		if len(pkg.Commands) > 0 {
			pkg.Commands = slices.Clone(pkg.Commands)
			for _, command := range commands {
				if !slices.Contains(pkg.Commands, command) {
					pkg.Commands = append(pkg.Commands, command)
				}
			}
		}
	}
	dag.Tools = &cfg
	return nil
}

func compatibleSkillNode(version string) bool {
	parts := strings.Split(strings.TrimPrefix(version, "v"), ".")
	if len(parts) != 3 {
		return false
	}
	major, e1 := strconv.Atoi(parts[0])
	minor, e2 := strconv.Atoi(parts[1])
	patch, e3 := strconv.Atoi(parts[2])
	return e1 == nil && e2 == nil && e3 == nil && minor >= 0 && patch >= 0 &&
		(major > 22 || major == 22 && minor >= 20)
}
