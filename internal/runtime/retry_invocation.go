// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"fmt"

	"github.com/dagucloud/dagu/v2/internal/cmn/buildenv"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/runenv"
	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtimeenv"
)

// PreviewRetryInvocation resolves the target's DAG name and the saved siblings
// that a targeted retry would reuse. The plan has reset the invocation node;
// saved still holds its original child IDs.
func (p *Plan) PreviewRetryInvocation(
	ctx context.Context, dag *ir.DAG, status *ir.DAGRunStatus, saved *ir.Node, targetID string, distributed bool,
) (string, []string, error) {
	node := p.GetNodeByName(saved.Step.Name)
	step := node.Step()
	if step.SubDAG == nil {
		return "", nil, fmt.Errorf("step %s has no child definition reference", step.Name)
	}
	name := step.SubDAG.Name
	dynamicName := cmnvalue.HasAnyReference(name)
	if step.Parallel != nil || dynamicName {
		var err error
		ctx, err = p.retryInvocationContext(ctx, dag, status, node, saved.WorkingDir, distributed)
		if err != nil {
			return "", nil, err
		}
	}

	reused := []string{}
	if step.Parallel == nil {
		// A step with nodes retries its recorded node list, not a parallel expression.
		for _, child := range saved.SubRuns {
			if child.DAGRunID != targetID {
				reused = append(reused, child.DAGRunID)
			}
		}
		var err error
		if dynamicName {
			name, err = resolveRuntimeString(ctx, name, cmnvalue.SubDAGNameField("sub_dag.name"))
		}
		return name, reused, err
	}

	// Use dispatch's item expansion, per-item name and params, duplicate
	// coalescing and run IDs. A new item has no saved sibling to reuse.
	runs, err := node.buildChildRunParams(ctx, step.SubDAG)
	if err != nil {
		return "", nil, err
	}
	previous := make(map[string]struct{}, len(saved.SubRuns))
	for _, child := range saved.SubRuns {
		previous[child.DAGRunID] = struct{}{}
	}
	name = ""
	for _, run := range runs {
		if run.RunID == targetID {
			name = run.DAGName
		} else if _, ok := previous[run.RunID]; ok {
			reused = append(reused, run.RunID)
		} else {
			return "", nil, fmt.Errorf("step %s cannot reuse unsaved child DAG run %s", step.Name, run.RunID)
		}
	}
	if name == "" {
		return "", nil, fmt.Errorf("target child DAG run %s is not present in step %s", targetID, step.Name)
	}
	return name, reused, nil
}

func (p *Plan) retryInvocationContext(
	ctx context.Context, dag *ir.DAG, status *ir.DAGRunStatus, node *Node, workingDir string, distributed bool,
) (context.Context, error) {
	// dag.json omits evaluated params and env. Restore the saved values on a
	// private view without reloading YAML or running dynamic parameter evals.
	snapshot := *dag
	if len(status.ParamsList) > 0 {
		snapshot.Params = status.ParamsList
	}
	if distributed {
		// Neither the server's host variables nor its dotenv files describe a worker.
		ctx = config.WithConfig(ctx, &config.Config{})
	} else if len(snapshot.Dotenv) > 0 {
		resolved, err := runtimeenv.Resolve(ctx, &snapshot)
		if err != nil {
			return nil, err
		}
		snapshot.Env = resolved.Env
	}
	if len(snapshot.PresolvedBuildEnv) > 0 {
		snapshot.Env = buildenv.AppendMissing(snapshot.Env, buildenv.FromMap(snapshot.PresolvedBuildEnv))
	}
	opts := []ContextOption{
		WithParams(snapshot.Params), WithRootDAGRun(status.Root), WithDates(status.Dates),
		WithScheduleTime(status.ScheduleTime), WithScheduleWindow(status.ScheduleWindow()),
		WithRuntimeProfile(status.ProfileName, status.ProfileResolvedAt, status.ProfileEntries),
	}
	if status.ParallelItem != "" {
		opts = append(opts, WithEnvVars(ir.ParallelItemVariable+"="+status.ParallelItem, runenv.EnvKeyParallelItem+"="+status.ParallelItem))
	}
	ctx = NewContext(cmnvalue.TrackMaskedReads(ctx), &snapshot, status.DAGRunID, status.Log, opts...)
	cmnvalue.RejectMaskedReads(ctx)
	predecessors := planPredecessorNodes(p, node)
	step := node.Step()
	env := newEnv(ctx, step, stepDAGContext(ctx, step), workingDir, planStepInfos(ctx, predecessors))
	env.setSubRunIteration(node)
	if err := addStepVariables(ctx, &env, predecessors); err != nil {
		return nil, err
	}
	return WithEnv(ctx, env), nil
}
