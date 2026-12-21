// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"fmt"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/skill"
)

// ReadStepSkills reads each skill of entries, for the step stepName, from the
// skills directory of the run's namespace as it is now (Spec 090, "Skill
// list"). A run on a worker reads them from its source of skill files. A
// skill that is gone or refused, and skills above the limits of a step, are
// an error that names the skill.
func ReadStepSkills(ctx context.Context, stepName string, entries []ir.SkillEntry) ([]*skill.Skill, error) {
	if len(entries) == 0 {
		return nil, nil
	}
	rCtx, _ := LookupDAGContext(ctx)
	var dagName string
	if rCtx.DAG != nil {
		dagName = rCtx.DAG.Name
	}
	skills := make([]*skill.Skill, 0, len(entries))
	textBytes, catalogBytes := 0, 0
	for _, entry := range entries {
		var dir string
		switch {
		case rCtx.SkillFiles != nil:
			var err error
			if dir, err = rCtx.SkillFiles.SkillsDir(ctx, dagName, stepName, entry.Name); err != nil {
				return nil, err
			}
		case rCtx.SkillsDir != "":
			dir = rCtx.SkillsDir
		default:
			return nil, fmt.Errorf("skill %q: this run has no skills directory to read the skill from", entry.Name)
		}
		sk, err := skill.NewStore(dir).ReadValid(ctx, entry.Name)
		if err != nil {
			return nil, err
		}
		if textBytes += sk.StepTextBytes(); textBytes > skill.MaxStepTextBytes {
			return nil, fmt.Errorf("the skills of the step up to %q hold %d bytes of text, above the limit of %d bytes",
				sk.Name, textBytes, skill.MaxStepTextBytes)
		}
		catalogBytes += skill.CatalogLineBytes(sk.Name, sk.Meta.Description)
		skills = append(skills, sk)
	}
	if tokens := skill.EstimateTokens(catalogBytes); tokens > skill.CatalogTokenBudget {
		return nil, fmt.Errorf("the catalog of the skills is about %d tokens, above the budget of %d tokens",
			tokens, skill.CatalogTokenBudget)
	}
	return skills, nil
}
