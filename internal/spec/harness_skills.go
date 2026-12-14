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
		skills, err := ir.ParseHarnessSkills(raw)
		if err != nil {
			return fmt.Errorf("step %q with.skills: %w", step.Name, err)
		}
		if len(skills) == 0 {
			continue
		}
		for _, skill := range skills {
			if prev, ok := sources[skill.Name]; ok && prev != skill.Source {
				return fmt.Errorf("step %q: skill %q is declared from both %q and %q; use one source per skill name in a DAG", step.Name, skill.Name, prev, skill.Source)
			}
			sources[skill.Name] = skill.Source
		}
		if dag.Container != nil || step.Container != nil || step.Nodes != nil {
			return fmt.Errorf("step %q: skills require host-local harness execution", step.Name)
		}
		if err := validateSkillProvider(dag.Harnesses, cfg); err != nil {
			return fmt.Errorf("step %q: %w", step.Name, err)
		}
		for _, fallback := range fallbacks {
			if err := validateSkillProvider(dag.Harnesses, fallback); err != nil {
				return fmt.Errorf("step %q fallback: %w", step.Name, err)
			}
		}
		needed = true
	}
	if !needed {
		return nil
	}
	return addHarnessSkillNode(dag)
}

func validateSkillProvider(defs ir.HarnessDefinitions, cfg map[string]any) error {
	provider, _ := cfg["provider"].(string)
	// Variable-selected providers are checked again after runtime resolution.
	if strings.Contains(provider, "${") {
		return nil
	}
	cli := agentcli.Resolve(provider, defs).CLI
	if cli == nil || cli.SkillAgent == nil {
		return fmt.Errorf("harness skills are not supported for provider %q; use a supported built-in host-local CLI provider", provider)
	}
	if cli == agentcli.OpenCode && cfg["managed"] == true {
		return fmt.Errorf("harness skills do not support managed OpenCode; set managed: false")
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
