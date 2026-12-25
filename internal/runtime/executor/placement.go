// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package executor

import (
	"context"
	"fmt"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runctx"
	"github.com/dagucloud/dagu/v2/internal/spec"
)

// ResolvePlacement returns runParams with the worker selector that the sub DAG
// has for them, unless they name one. The params then hold the values that the
// selector needed, so the child run keeps them.
func (e *SubDAGExecutor) ResolvePlacement(ctx context.Context, runParams RunParams) (RunParams, error) {
	if len(runParams.WorkerSelector) > 0 {
		return runParams, nil
	}
	if len(e.DAG.WorkerSelector) == 0 {
		return runParams, nil
	}

	resolved, err := spec.ResolveRuntimeParams(ctx, e.DAG, runParams.Params, spec.ResolveRuntimeParamsOptions{
		BaseConfig: config.GetConfig(ctx).Paths.BaseConfig,
		Skills:     ChildSkills(ctx, e.DAG),
	})
	if err != nil {
		return RunParams{}, fmt.Errorf("resolve sub-DAG routing parameters: %w", err)
	}
	runParams.WorkerSelector = resolved.WorkerSelector
	runParams.Params = spec.StartParams(resolved)
	return runParams, nil
}

// ChildSkills returns the skills that a reload of the child takes. The file
// of a local DAG also holds its sibling DAGs, so the parent's skills join the
// child's.
func ChildSkills(ctx context.Context, child *ir.DAG) []ir.SkillEntry {
	parent := runctx.GetContext(ctx).DAG
	if parent != nil && parent.LocalDAGs[child.Name] != nil {
		return ir.SkillEntries(child, parent)
	}
	return ir.SkillEntries(child)
}
