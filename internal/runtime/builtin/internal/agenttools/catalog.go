// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package agenttools

import (
	"context"
	"fmt"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// BuildToolRegistry builds the effective catalog of a chat step. It returns nil
// when the step offers no tool.
func BuildToolRegistry(ctx context.Context, cfg *ir.LLMConfig) (*ToolRegistry, error) {
	if cfg == nil || !cfg.HasTools() {
		return nil, nil
	}
	b := &catalogBuilder{
		ctx: ctx,
		registry: &ToolRegistry{
			tools:    make(map[string]*toolInfo),
			dagNames: make(map[string]string),
		},
	}
	for i, entry := range cfg.ToolEntries {
		if err := b.add(entry, fmt.Sprintf("llm.tools[%d]", i)); err != nil {
			return nil, err
		}
	}
	return b.registry, nil
}

type catalogBuilder struct {
	ctx      context.Context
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
	name := entry.ToolName()
	if len(name) > ir.MaxToolNameLen {
		return fmt.Errorf("%s: the tool name %q has %d characters, above the limit of %d", path, name, len(name), ir.MaxToolNameLen)
	}
	dag, err := loadToolDAG(b.ctx, entry.DAG)
	if err != nil {
		return err
	}
	if entry.NameFromDAG && dag.Name != "" {
		// The tool name of the list form of tools is the name of the loaded DAG.
		name = dag.Name
	}
	params, err := toolParamsForDAG(dag, entry.DAG)
	if err != nil {
		return err
	}
	if err := checkModelInputs(b.ctx, dag, params); err != nil {
		return err
	}

	description := dag.Description
	if strings.TrimSpace(description) == "" {
		description = "Run the DAG " + firstNonEmpty(entry.Name, entry.DAG) + "."
	}
	info := &toolInfo{
		Name:        name,
		Description: description,
		DAG:         dag,
		Params:      params,
		Source:      "dag:" + firstNonEmpty(entry.Name, entry.DAG),
	}
	if err := b.register(info); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	b.registry.dagNames[name] = entry.DAG
	return nil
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
