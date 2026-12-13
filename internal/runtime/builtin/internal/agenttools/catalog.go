// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agenttools

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
)

// BuildToolRegistry builds the effective catalog of a chat step. It adds the
// tool load_skill when the step has a skill. It returns nil when the step
// offers no tool and no skill.
func BuildToolRegistry(ctx context.Context, cfg *ir.LLMConfig) (*ToolRegistry, error) {
	return buildToolRegistry(ctx, cfg, EntryPath, false)
}

// BuildAgentToolRegistry builds the effective catalog of the tool bridge of an
// agent.run step from the entries of its key dags, with the tools load_skill
// and read_skill_file for skills, the skills that the bridge serves. The
// limits come from the configuration. Each tool DAG also gets the checks of a
// tool DAG of agent.run. It returns nil when the step has no entry and no
// such skill.
func BuildAgentToolRegistry(ctx context.Context, entries []ir.ToolEntry, skills []ir.SkillEntry) (*ToolRegistry, error) {
	return buildToolRegistry(ctx, &ir.LLMConfig{ToolEntries: entries, Skills: skills}, func(_ ir.ToolEntry, index int) string {
		return fmt.Sprintf("with.dags[%d]", index)
	}, true)
}

// buildToolRegistry builds a catalog whose errors name each entry by path.
func buildToolRegistry(ctx context.Context, cfg *ir.LLMConfig, path func(ir.ToolEntry, int) string, agent bool) (*ToolRegistry, error) {
	if cfg == nil || (!cfg.HasTools() && !cfg.HasSkills()) {
		return nil, nil
	}
	b := &catalogBuilder{
		ctx:   ctx,
		agent: agent,
		registry: &ToolRegistry{
			tools:    make(map[string]*toolInfo),
			dagNames: make(map[string]string),
		},
	}
	for i, entry := range cfg.ToolEntries {
		if err := b.add(entry, path(entry, i)); err != nil {
			return nil, err
		}
	}
	// The tool load_skill takes a slot of the catalog, so it joins before the
	// check of the size.
	if err := b.addSkills(cfg.Skills); err != nil {
		return nil, err
	}
	if count, limit := len(b.registry.tools), MaxTools(ctx, cfg); count > limit {
		return nil, fmt.Errorf("the effective tool catalog has %d tools, above max_tools %d", count, limit)
	}
	return b.registry, nil
}

// EntryPath returns the path of the tool entry at index in the step, for an
// error: llm.dags[index], or llm.tools[index] for an entry of the list form of
// tools.
func EntryPath(entry ir.ToolEntry, index int) string {
	if entry.NameFromDAG {
		return fmt.Sprintf("llm.tools[%d]", index)
	}
	return fmt.Sprintf("llm.dags[%d]", index)
}

type catalogBuilder struct {
	ctx context.Context
	// agent is set for the catalog of an agent.run step.
	agent    bool
	registry *ToolRegistry
}

// add expands one entry.
func (b *catalogBuilder) add(entry ir.ToolEntry, path string) error {
	switch entry.Kind {
	case ir.ToolEntryDAG:
		return b.addDAG(entry, path)
	default:
		return fmt.Errorf("%s: unknown tool entry kind %q", path, entry.Kind)
	}
}

func (b *catalogBuilder) addDAG(entry ir.ToolEntry, path string) error {
	dag, local, err := loadToolDAG(b.ctx, entry.DAG)
	if err != nil {
		return err
	}
	if b.agent {
		if err := checkAgentToolFile(b.ctx, dag, local); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	}
	name := entry.ToolName()
	if entry.NameFromDAG && dag.Name != "" {
		// The tool name of the list form of tools is the name of the loaded DAG.
		name = dag.Name
	}
	if len(name) > ir.MaxToolNameLen {
		return fmt.Errorf("%s: the tool name %q has %d characters, above the limit of %d", path, name, len(name), ir.MaxToolNameLen)
	}
	declared, err := toolParamsForDAG(dag, entry.DAG)
	if err != nil {
		return err
	}
	fixed, visible, err := b.applyParams(entry, declared, path)
	if err != nil {
		return err
	}
	if err := checkModelInputs(b.ctx, dag, visible); err != nil {
		return err
	}
	if b.agent {
		if err := checkAgentToolDAG(b.ctx, dag, visible); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	}

	description := dag.Description
	if strings.TrimSpace(description) == "" {
		description = "Run the DAG " + firstNonEmpty(entry.Name, entry.DAG) + "."
	}
	info := &toolInfo{
		Name:        name,
		Description: description,
		DAG:         dag,
		Params:      visible,
		Source:      "dag:" + firstNonEmpty(entry.Name, entry.DAG),
		Fixed:       fixed,
	}
	if err := b.register(info); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	b.registry.dagNames[name] = entry.DAG
	return nil
}

// applyParams resolves the fixed inputs of an entry and returns the inputs the
// model still sees.
func (b *catalogBuilder) applyParams(entry ir.ToolEntry, declared []toolParam, path string) (map[string]string, []toolParam, error) {
	if len(entry.Params) == 0 {
		return nil, declared, nil
	}
	known := make(map[string]struct{}, len(declared))
	for _, param := range declared {
		known[param.Name] = struct{}{}
	}

	fixed := make(map[string]string)
	descriptions := make(map[string]string)
	for _, name := range slices.Sorted(maps.Keys(entry.Params)) {
		param := entry.Params[name]
		if _, ok := known[name]; !ok {
			return nil, nil, fmt.Errorf("%s.params.%s: DAG %q declares no such input", path, name, entry.DAG)
		}
		if param.FromAI {
			if param.Description != "" {
				descriptions[name] = param.Description
			}
			continue
		}
		// Each text is resolved before an object or list becomes JSON, so a
		// resolved value stays escaped and a key stays literal.
		value := param.Value
		if value != nil {
			resolved, err := runtime.ValueResolver(b.ctx).Object(b.ctx, value, cmnvalue.WorkflowObjectField(path+".params."+name))
			if err != nil {
				return nil, nil, err
			}
			value = resolved
		}
		fixed[name] = formatArgValue(value)
	}

	visible := make([]toolParam, 0, len(declared))
	for _, param := range declared {
		if _, isFixed := fixed[param.Name]; isFixed {
			continue
		}
		if description, ok := descriptions[param.Name]; ok {
			param.Description = description
		}
		visible = append(visible, param)
	}
	return fixed, visible, nil
}

// register adds a tool to the catalog. A tool name that another tool of the
// catalog has is an error that names both sources.
func (b *catalogBuilder) register(info *toolInfo) error {
	if other, taken := b.registry.tools[info.Name]; taken {
		return fmt.Errorf("tool name %q of %s is also the tool name of %s", info.Name, info.Source, other.Source)
	}
	b.registry.tools[info.Name] = info
	b.registry.order = append(b.registry.order, info.Name)
	return nil
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}
