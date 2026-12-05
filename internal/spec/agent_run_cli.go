// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// skillItems reads the key skills: a list of skill names. The skills load when
// the step compiles.
func (a agentRunSource) skillItems() ([]any, error) {
	raw, present := a.raw["skills"]
	if !present {
		return nil, nil
	}
	items, ok := raw.([]any)
	if !ok {
		return nil, ir.NewValidationError(a.field("skills"), raw, skillsListError(raw))
	}
	return items, nil
}

// compileClaudeKeys reads the keys dags, tools and skills of a step with the
// provider claude and fills the compiled form.
func compileClaudeKeys(ctx stepBuildContext, src agentRunSource, run *ir.AgentRun) error {
	tools, err := parseAgentTools(src.raw, src.label)
	if err != nil {
		return err
	}
	if err := tools.check(); err != nil {
		return err
	}
	items, err := src.skillItems()
	if err != nil {
		return err
	}
	skills, err := parseSkillEntries(ctx.buildContext, items, "with.skills")
	if err != nil {
		return err
	}
	run.CLI = &ir.AgentCLIConfig{Tools: tools.irEntries(), Skills: skills}
	return nil
}
