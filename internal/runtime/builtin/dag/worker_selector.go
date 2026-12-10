// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package dag

import (
	"context"
	"fmt"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/dagucloud/dagu/v2/internal/spec"
)

func resolveChildRunParams(
	ctx context.Context,
	childDAG *ir.DAG,
	runParams executor.RunParams,
) (executor.RunParams, error) {
	if len(runParams.WorkerSelector) > 0 {
		return runParams, nil
	}
	if len(childDAG.WorkerSelector) == 0 {
		return runParams, nil
	}

	resolved, err := spec.ResolveRuntimeParams(ctx, childDAG, runParams.Params, spec.ResolveRuntimeParamsOptions{
		BaseConfig: config.GetConfig(ctx).Paths.BaseConfig,
		Skills:     childSkills(ctx, childDAG),
	})
	if err != nil {
		return executor.RunParams{}, fmt.Errorf("resolve sub-DAG routing parameters: %w", err)
	}
	runParams.WorkerSelector = resolved.WorkerSelector
	runParams.Params = strings.Join(spec.QuoteRuntimeParams(resolved.Params, resolved.ParamDefs), " ")
	return runParams, nil
}

// childSkills returns the skills that a reload of the child takes. The file
// of a local DAG also holds its sibling DAGs, so the parent's skills join the
// child's.
func childSkills(ctx context.Context, child *ir.DAG) []ir.SkillEntry {
	parent := runtime.GetDAGContext(ctx).DAG
	if parent != nil && parent.LocalDAGs[child.Name] != nil {
		return ir.SkillEntries(child, parent)
	}
	return ir.SkillEntries(child)
}
